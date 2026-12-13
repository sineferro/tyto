// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// redirected sends every connection of a resume to other, the target it names left as it was.
func redirected(other *bmc) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return other.dial(ctx, network, other.Addr())
	}
}

// rawCapture is capture.json of dir as JSON, read past the type this build gives it.
func rawCapture(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "capture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestResumeAnchors(t *testing.T) {
	t.Run("T-CAP-252", func(t *testing.T) {
		t.Run("(a) refused without --target, and with another one", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			killedChild(t, nil, "journal", 4, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
			n, before := len(b.Log()), treeOf(t, out)
			if got := command(t, "--resume", out); got.code != 2 || len(b.Log()) != n {
				t.Errorf("no --target: exited %d, sent %v; want 2, nothing", got.code, targets(after(b, n)))
			}
			if got := command(t, "--resume", out, "--target", "https://192.0.2.1"); got.code != 2 || len(b.Log()) != n {
				t.Errorf("another --target: exited %d, sent %v; want 2, nothing", got.code, targets(after(b, n)))
			}
			// The target, auth and pin are reported before the credentials are read.
			os.Unsetenv("TYTO_PASSWORD")
			got := command(t, "--resume", out, "--target", "https://"+b.Addr())
			if got.code != 2 || !reported(got.stderr, "https://"+b.Addr(), "session") {
				t.Errorf("no password: exited %d, stderr %q; want 2, the target and auth reported first", got.code,
					got.stderr)
			}
			os.Setenv("TYTO_PASSWORD", password)
			sameTree(t, out, before)
			got = command(t, "--resume", out, "--target", "https://"+b.Addr())
			if got.code != 0 {
				t.Fatalf("the recorded --target: exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			// The settings dumped are those in force: the first run's interval, not the default.
			if s := settings(t, got.stderr); s["interval"].Value != "0s" || s["target"].Value != "https://"+b.Addr() {
				t.Errorf("the resume dumped interval %+v, target %+v; want the first run's", s["interval"], s["target"])
			}
		})
		t.Run("(a) the run refuses a target other than the recorded one", inBubble(func(t *testing.T) {
			b := smallTree(t)
			dir := killRun(t, killable(t, b), "journal", 7)
			refusedResume(t, b, dir, func(r *capture.Run) { r.Target = &url.URL{Scheme: "https", Host: "192.0.2.1:443"} })
			clean(t, resumedSends(t, b, dir, nil))
		}))

		t.Run("(b) a raise is lost by a resume killed before its end, and kept by one that stops", inBubble(
			func(t *testing.T) {
				b := smallTree(t)
				dir := killRun(t, killable(t, b), "journal", 7)
				raising := resumeRun(t, b, dir)
				raising.Limits.MaxRequests = 5000
				dir = killRun(t, raising, "line", 9)
				if j := journalOf(t, dir); j.Settings["max-requests"] != "1000" {
					t.Errorf("the killed resume's journal holds max-requests %s, want 1000", j.Settings["max-requests"])
				}
				clean(t, resumedSends(t, b, dir, nil))
				if c := captured(t, dir); c.Limits.MaxRequests != 1000 {
					t.Errorf("capture.json maxRequests %d, want the old cap in force, 1000", c.Limits.MaxRequests)
				}

				r := killable(t, b)
				r.Limits.MaxRequests = 7
				ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
				ended(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Limits.MaxRequests = 12 }), r.Out.Path, 10,
					"max-requests")
				if j, c := journalOf(t, r.Out.Path), captured(t, r.Out.Path); j.Settings["max-requests"] != "12" ||
					c.Limits.MaxRequests != 12 {
					t.Errorf("after a raised resume stopped: journal max-requests %s, capture.json %d; want 12 in both",
						j.Settings["max-requests"], c.Limits.MaxRequests)
				}
				refusedResume(t, b, r.Out.Path, nil) // no request is left under the raise
			}))

		t.Run("(e) a live root naming another session collection is refused before login", inBubble(func(t *testing.T) {
			other := `{"@odata.id":"/redfish/v1/","Systems":` + odata(hosts) + `,"Links":{"Sessions":` +
				odata("/redfish/v1/Other/Sessions") + `}}`
			b := smallTree(t, jsonAnswer("GET", "/redfish/v1/", 2, other))
			dir := killRun(t, killable(t, b), "journal", 7)
			n, before := len(b.Log()), treeOf(t, dir)
			if res := resumeIn(t, b, dir, nil); res.sum.Exit != 2 {
				t.Errorf("the resume = %v, want refused, exit 2", res)
			}
			if got := targets(after(b, n)); !slices.Equal(got, []string{"/redfish/v1/"}) {
				t.Errorf("the resume sent %v, want its root GET alone", got)
			}
			sameTree(t, dir, before)
			clean(t, resumedSends(t, b, dir, nil)) // the stub's third root names the recorded collection again
		}))

		t.Run("(f) a session id the BMC reissues to the resume is not deleted as stale", inBubble(func(t *testing.T) {
			cert, _ := testCertificate(t)
			fresh := func() *bmc {
				return serveBare(t, func(sc *stubbmc.Script) {
					addRules(smallRules()...)(sc)
					withCertificate(cert)(sc)
				})
			}
			b := fresh()
			dir := killRun(t, killable(t, b), "journal", 7)
			again := fresh()
			res := resumeIn(t, again, dir, func(r *capture.Run) { r.Target, r.Dial = bmcURL(b), redirected(again) })
			clean(t, res)
			if n := countMethod(reqsOf(again.Log()), "DELETE"); n != 1 || !sent("DELETE", session1)(again.Log()) {
				t.Errorf("the resume sent %v; want one DELETE of %s, its own logout", targets(again.Log()), session1)
			}
			loggedOut(t, again, dir)
		}))

		t.Run("(g) a resume killed at its first line is resumed, every run listed", inBubble(func(t *testing.T) {
			b := smallTree(t)
			dir := killRun(t, killable(t, b), "line", 7) // the journal one line behind
			dir = killRun(t, resumeRun(t, b, dir), "line", 8)
			clean(t, resumedSends(t, b, dir, nil))
			stopsAre(t, captured(t, dir).Runs, "killed", "killed", "complete")
		}))

		t.Run("(h) a resume stopped before the probes keeps what the earlier run recorded", inBubble(func(t *testing.T) {
			b := smallTree(t)
			whole := killable(t, b)
			whole.Probes = true
			clean(t, driven(t, whole, b))
			want := captured(t, whole.Out.Path)
			dir := probedKill(t, b)
			probes := journalOf(t, dir).Probes
			if len(probes) != 3 {
				t.Fatalf("the journal lists %v, want three probes", probes)
			}
			res := resumeIn(t, b, dir, func(r *capture.Run) { r.Auth.Password = "wrong" })
			ended(t, res, dir, 11, "auth")
			got := readOut(t, atrest.Dir{Path: dir})
			for _, p := range probes {
				if !slices.ContainsFunc(got.Probes, func(q capdir.Probe) bool {
					return q.ID == p.ID && q.Outcome == "sent" && q.Seq != nil && *q.Seq == p.Seq
				}) {
					t.Errorf("probes.jsonl %v, want %s sent at %d", probeText(got.Probes), p.ID, p.Seq)
				}
			}
			if c := got.Capture; !reflect.DeepEqual(c.HostState.Start, want.HostState.Start) ||
				!reflect.DeepEqual(c.Sessions.Start, want.Sessions.Start) {
				t.Errorf("hostState.start %v, sessions.start %v; want the first run's %v, %v", c.HostState.Start,
					asText(c.Sessions.Start), want.HostState.Start, asText(want.Sessions.Start))
			}
		}))

		t.Run("(i) a first run's --tls-fingerprint holds before any handshake", inBubble(func(t *testing.T) {
			first, firstLeaf := testCertificate(t)
			second, _ := testCertificate(t)
			b := serve(t, withCertificate(first))
			r := killable(t, b)
			sum := sha256.Sum256(firstLeaf.Raw)
			r.Pin = sum[:]
			dir := killRun(t, r, "journal", 0)
			back := copyCapture(t, dir)
			other := serve(t, withCertificate(second))
			res := resumeIn(t, other, dir, func(r *capture.Run) { r.Target, r.Dial = bmcURL(b), redirected(other) })
			ended(t, res, dir, 3, "pin")
			clean(t, resumedSends(t, b, back, nil))
		}))

		t.Run("(j) a capture ended before its journal was removed is refused", inBubble(func(t *testing.T) {
			b := smallTree(t)
			r := killable(t, b)
			r.Auth.Password = "wrong"
			refusedResume(t, b, killRun(t, r, "close", 2), nil)
			stopped := killable(t, b)
			stopped.Limits.MaxRequests = 4
			dir := killRun(t, stopped, "close", 5) // max-requests, its logout the fifth
			resumedSends(t, b, dir, func(r *capture.Run) { r.Limits.MaxRequests = 1000 })
		}))

		t.Run("(l) a line that would take requests.jsonl past its bound stops the run max-log, for good",
			inBubble(func(t *testing.T) {
				b := smallTree(t)
				r := killable(t, b)
				dir, _ := fullAt(t, r, 5)
				if sum, err := r.Do(t.Context()); sum.Exit != 10 || sum.Stop != "max-log" {
					t.Errorf("the run = %v, want exit 10, stop max-log", result{sum, err})
				}
				if c := rawCapture(t, dir); c["stop"] != "max-log" || c["exit"] != float64(10) {
					t.Errorf("capture.json stop %v, exit %v; want max-log, 10", c["stop"], c["exit"])
				}
				if _, err := os.Lstat(filepath.Join(dir, "journal")); err == nil {
					t.Error("the capture keeps its journal, want it unresumable")
				}
			}))

		for _, trip := range promptless {
			t.Run(trip.name, trip.run)
		}
	})
}

// promptless are set where the system can make a terminal to prompt on.
var promptless []trip

// fullAt makes r's requests.jsonl, once its journal is written after line seq, as long as the bound allows
// but for a few bytes, so the next line passes it. It returns r's directory and puts the file back as it
// was once r has run.
func fullAt(t *testing.T, r *capture.Run, seq int) (dir string, restore func()) {
	t.Helper()
	dir = r.Out.Path
	p := filepath.Join(dir, "requests.jsonl")
	var size int64
	hooks.OnCaptureKill(func(event string, at int) {
		if event == "journal" && at == seq {
			info, err := os.Stat(p)
			if err != nil {
				t.Error(err)
				return
			}
			size = info.Size()
			if err := os.Truncate(p, capdir.MaxLines-8); err != nil {
				t.Error(err)
			}
		}
	})
	t.Cleanup(func() { hooks.OnCaptureKill(nil) })
	return dir, func() {
		if err := os.Truncate(p, size); err != nil {
			t.Fatal(err)
		}
	}
}

// reported holds when a line of stderr names target and auth.
func reported(stderr, target, auth string) bool {
	for line := range strings.Lines(stderr) {
		var l struct{ Target, Auth string }
		if json.Unmarshal([]byte(line), &l) == nil && l.Target == target && l.Auth == auth {
			return true
		}
	}
	return false
}

// reqsOf is the requests of log, by method and target.
func reqsOf(log []stubbmc.Entry) []stubbmc.Req {
	out := make([]stubbmc.Req, len(log))
	for i, e := range log {
		out[i] = stubbmc.Req{Method: e.Method, Target: e.Target}
	}
	return out
}
