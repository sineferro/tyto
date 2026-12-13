// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

func TestResumeCommand(t *testing.T) {
	t.Run("T-CAP-240", func(t *testing.T) {
		withCredentials(t)
		dir := aRoost(t)
		writeFamily(t, dir, "extra", "seeds: [/redfish/v1/Extra]\n")
		t.Setenv("TYTO_ROOST", dir)
		cert, leaf := testCertificate(t)
		b := serveMockup(t, withCertificate(cert))
		out := filepath.Join(t.TempDir(), "out")
		// Every setting but the caps away from its default, so a resume that took a default would show.
		killedChild(t, []string{"TYTO_ROOST=" + dir}, "journal", 9, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out,
			"--auth", "basic", "--family", "extra", "--no-probes", "--pass2", "all", "--pass2-delay", "0s",
			"--timeout", "45s", "--max-requests", "100", "--controller", "satellite", "--note", "first run", "--max-body", "2MiB",
			"--relogin-window", "70s", "--health-fails", "4", "--probe-timeout", "80s", "--max-link-bytes", "32MiB",
			"--max-links", "90000", "--log-pages", "3", "--log-entries", "30", "--max-members", "7", "--error-run", "6",
			"--latency-factor", "0", "--max-unhealthy", "11m", "--pass2-changes", "900", "--backoff-base", "1s",
			"--backoff-cap", "2s", "--retries", "1", "--interval", "0s")...)
		first := captured(t, out)
		if first.Note != "first run" || first.Limits.MaxBody != 2<<20 || first.Limits.HealthFails != 4 ||
			journalOf(t, out).Settings["max-members"] != "7" {
			t.Fatalf("the first run's capture.json %s does not hold its settings", asText(first))
		}
		credentialFree := func(dir string) {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(dir, "journal"))
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{password, base64.StdEncoding.EncodeToString([]byte(user + ":" + password))} {
				if bytes.Contains(data, []byte(secret)) {
					t.Errorf("the journal of %s holds a credential", dir)
				}
			}
		}
		credentialFree(out)

		// The roost is read on each run, never recorded, so a capture that names a family is resumed with it, and
		// refused, with nothing sent, without it.
		os.Unsetenv("TYTO_ROOST")
		unrooted, sentBefore := treeOf(t, out), len(b.Log())
		refusedFor(t, command(t, "--resume", out, "--target", "https://"+b.Addr()), 2, "--roost is needed with --resume")
		if len(b.Log()) != sentBefore {
			t.Errorf("a resume without its roost sent %v", targets(after(b, sentBefore)))
		}
		sameTree(t, out, unrooted)
		os.Setenv("TYTO_ROOST", dir)

		// Settings the first run fixed, given again by flag, and caps lowered. Every resume names the recorded
		// target. A file or environment value is the journal's to override, and no refusal: TestResumeBySource.
		tgt := "https://" + b.Addr()
		refused := func(args ...string) { t.Helper(); commandRefused(t, b, out, args...) }
		refused("--out", filepath.Join(t.TempDir(), "x"))
		refused("--max-requests", "99")
		refused("--max-runtime", "1h")
		// Every other setting, by flag, with a value it could take.
		values := map[string]string{"platform": "plat", "note": "n", "family": "extra",
			"out": filepath.Join(t.TempDir(), "y")}
		for _, f := range capture.Flags {
			switch f.Name {
			case "resume", "config", "target", "max-requests", "max-runtime", "tls-fingerprint", "roost", "user", "password":
				continue
			}
			if f.Where != config.Anywhere {
				continue
			}
			v := cmp.Or(values[f.Name], f.Default)
			refused("--" + f.Name + "=" + v)
		}
		// --resume is read from the command line alone.
		n := len(b.Log())
		before := treeOf(t, out)
		if got := command(t, "--config", writeConfig(t, "resume: "+strconv.Quote(out)+"\n")); got.code != 2 ||
			len(b.Log()) != n {
			t.Errorf("resume in --config: exited %d, sent %v; want no resume, a usage error", got.code, targets(after(b, n)))
		}
		sameTree(t, out, before)

		// The settings the journal holds are the frozen ones, whatever the command names its flags.
		if keys := slices.Sorted(maps.Keys(journalOf(t, out).Settings)); !slices.Equal(keys, journalKeys) {
			t.Errorf("the journal records %v, want %v", keys, journalKeys)
		}

		// A cap equal to the one in force is taken; --tls-fingerprint is taken and used.
		if got := command(t, "--target", tgt, "--resume", copyCapture(t, out), "--max-requests", "100", "--max-runtime",
			"2h"); got.code != 10 {
			t.Errorf("caps equal to those in force: exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}
		other := sha256.Sum256([]byte("another certificate"))
		if got := command(t, "--target", tgt, "--resume", copyCapture(t, out), "--tls-fingerprint",
			hex.EncodeToString(other[:])); got.code != 3 {
			t.Errorf("another leaf named: exited %d, want 3, the pin used (stderr %q)", got.code, got.stderr)
		}
		own := sha256.Sum256(leaf.Raw)
		if got := command(t, "--target", tgt, "--resume", copyCapture(t, out), "--tls-fingerprint",
			hex.EncodeToString(own[:])); got.code != 10 {
			t.Errorf("the stub's own leaf named: exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}

		// The caps raised are used and recorded; the tree is larger than either cap.
		raised := copyCapture(t, out)
		if got := command(t, "--target", tgt, "--resume", raised, "--max-requests", "120"); got.code != 10 {
			t.Fatalf("raised to 120: exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}
		if c := captured(t, raised); c.Stop != "max-requests" || c.Limits.MaxRequests != 120 {
			t.Errorf("raised to 120: stop %q, maxRequests %d; want the run stopped at the raised cap, recorded",
				c.Stop, c.Limits.MaxRequests)
		}
		if j := journalOf(t, raised); j.Requests != 120 {
			t.Errorf("raised to 120: %d requests counted, want 120", j.Requests)
		}
		credentialFree(raised)
		// A refusal only the run can make is still exit 2 from the command: no request is left.
		if got := command(t, "--target", tgt, "--resume", raised); got.code != 2 {
			t.Errorf("no request left: exited %d, want 2 (stderr %q)", got.code, got.stderr)
		}
		longer := copyCapture(t, out)
		if got := command(t, "--target", tgt, "--resume", longer, "--max-runtime", "3h"); got.code != 10 {
			t.Fatalf("raised to 3h: exited %d, want 10 at the first run's request cap (stderr %q)", got.code, got.stderr)
		}
		if c := captured(t, longer); c.Limits.MaxRuntimeMS != int((3 * time.Hour).Milliseconds()) {
			t.Errorf("raised to 3h: maxRuntime_ms %d", c.Limits.MaxRuntimeMS)
		}

		// With nothing given, every setting is the first run's.
		same := copyCapture(t, out)
		n = len(b.Log())
		if got := command(t, "--target", tgt, "--resume", same); got.code != 10 {
			t.Fatalf("nothing given: exited %d, want 10 at the first run's request cap (stderr %q)", got.code, got.stderr)
		}
		c := captured(t, same)
		if !reflect.DeepEqual(c.Limits, first.Limits) || c.Limits.MaxMembers == nil || *c.Limits.MaxMembers != 7 ||
			c.Probes != first.Probes || c.Pass2 != "all" || c.Target != first.Target || c.PlatformID != first.PlatformID ||
			c.Role != first.Role || c.Note != first.Note {
			t.Errorf("nothing given: capture.json %s, want the first run's settings %s", asText(c), asText(first))
		}
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
		for _, e := range after(b, n) {
			if auth, _ := header(e, "Authorization"); e.Method != "GET" || e.Target != "/redfish/v1/" && auth != basic {
				t.Errorf("nothing given: %s %s with Authorization %q; want Basic auth on every GET, no session", e.Method,
					e.Target, auth)
			}
		}
		if !sent("GET", "/redfish/v1/Extra")(after(b, n)) || sent("GET", "/redfish/v1/TytoProbeAbsent")(b.Log()) {
			t.Errorf("nothing given: the resume sent %v; want the family's seed, no probe", targets(after(b, n)))
		}

		// Credentials are read afresh: unset, they are asked for on a terminal.
		os.Unsetenv("TYTO_PASSWORD")
		control, term := openPTY(t)
		prompted := copyCapture(t, out)
		done := make(chan error, 1)
		go func() { done <- invoked(t.Context(), term, term, "--resume", prompted, "--target", tgt) }()
		echoOff(t, term, done)
		if _, err := io.WriteString(control, password+"\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if code := exit.Code(err); code != 10 {
				t.Fatalf("asked for the password: exited %d, want 10 at the first run's request cap", code)
			}
		case <-time.After(wallLimit(t)):
			t.Fatal("the resume did not end")
		}

		// A session run's journal holds neither the password nor the session's token.
		token := serve(t, nil)
		tokenOut := filepath.Join(t.TempDir(), "token")
		killedChild(t, nil, "journal", 4, cliArgs(t, "https://"+token.Addr(), "plat", "--out", tokenOut)...)
		data, err := os.ReadFile(filepath.Join(tokenOut, "journal"))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("stub-session-token-1")) || bytes.Contains(data, []byte(password)) {
			t.Errorf("the journal of a session run holds the token or the password: %s", data)
		}
	})
}
