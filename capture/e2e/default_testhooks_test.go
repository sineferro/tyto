// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// sanitizedInto runs tyto capture sanitize on dir with a fixed key and requires it to write an output that reads back
// with dir's lines, the input left as it was.
func sanitizedInto(t *testing.T, dir string) string {
	t.Helper()
	key := filepath.Join(t.TempDir(), "sanitize.key")
	if err := os.WriteFile(key, []byte("tyto-sanitize-test-key-32-bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "sanitized")
	before := treeOf(t, dir)
	var stderr bytes.Buffer
	code := exit.Code(sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: &stderr}, map[string]string{"in": dir,
		"out": out, "key": key, "config": writeConfig(t, "keep-logs: true\n")}))
	if code != 0 && code != 1 {
		t.Fatalf("tyto capture sanitize exited %d, want an output (stderr %q)", code, stderr.String())
	}
	if !maps.Equal(before, treeOf(t, dir)) {
		t.Error("tyto capture sanitize changed its input")
	}
	// An output with findings keeps its input's marker; a clean one loses it.
	if m, ok := treeOf(t, out)["UNSANITIZED"]; code == 1 && m != before["UNSANITIZED"] || code == 0 && ok {
		t.Errorf("exit %d: the output's marker is not as its findings leave it", code)
	}
	in, err := capdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	got, err := capdir.Open(out)
	if err != nil {
		t.Fatalf("the sanitized capture does not read back: %v", err)
	}
	defer got.Close()
	if len(got.Requests) != len(in.Requests) {
		t.Fatalf("the sanitized capture has %d lines, its input %d", len(got.Requests), len(in.Requests))
	}
	return out
}

// ownKey is what a run that draws a key of its own logs.
const ownKey = "sanitizing with a key of its own"

// keyForms are the notations of a key a file or a message could hold it in.
func keyForms(k []byte) []string {
	return []string{string(k), hex.EncodeToString(k), base64.StdEncoding.EncodeToString(k),
		base64.URLEncoding.EncodeToString(k), base64.RawStdEncoding.EncodeToString(k)}
}

// sweptOf is what a sanitized capture's sweep wrote: its request log and its bodies, by path.
func sweptOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for name, data := range treeOf(t, dir) {
		if strings.HasPrefix(name, "bodies") || name == "requests.jsonl" {
			m[name] = data
		}
	}
	return m
}

func noJournal(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, "journal")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s holds a journal (%v)", dir, err)
	}
}

func TestSanitizedCapture(t *testing.T) {
	t.Run("T-SAN-210", func(t *testing.T) {
		withCredentials(t)
		b := serveMockup(t, nil)
		tgt := "https://" + b.Addr()
		partial := filepath.Join(t.TempDir(), "partial")
		got := command(t, cliArgs(t, tgt, "plat", "--out", partial, "--max-requests", "40", "--pass2-delay", "0s")...)
		if got.code != 10 {
			t.Fatalf("the capture exited %d, want 10 at its request cap (stderr %q)", got.code, got.stderr)
		}
		j := journalOf(t, partial)
		leaf := j.LeafSHA256
		if leaf == "" {
			t.Fatal("the partial capture's journal pins no leaf")
		}
		// A session ID with fewer than four letters and digits is kept, as anywhere.
		var sessionIDs []string
		for _, s := range j.Sessions {
			id := s[strings.LastIndex(s, "/")+1:]
			if len(strings.Map(func(r rune) rune {
				if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
					return r
				}
				return -1
			}, id)) >= 4 {
				sessionIDs = append(sessionIDs, id)
			}
		}
		n := len(b.Log())
		if got := command(t, "--resume", copyCapture(t, partial), "--target", tgt, "--max-requests", "60"); got.code != 10 ||
			len(b.Log()) == n {
			t.Fatalf("the unsanitized partial capture did not resume: exited %d, sent %d (stderr %q)", got.code,
				len(b.Log())-n, got.stderr)
		}
		complete := filepath.Join(t.TempDir(), "complete")
		if got := command(t, cliArgs(t, tgt, "plat", "--out", complete, "--pass2-delay", "0s")...); got.code != 0 {
			t.Fatalf("the complete capture exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		noJournal(t, complete)

		out := sanitizedInto(t, partial)
		noJournal(t, out)
		if got, err := capdir.Open(out); err != nil {
			t.Fatal(err)
		} else {
			leafNew := got.Capture.TLS.LeafSHA256
			got.Close()
			if len(leafNew) != 64 || strings.Trim(leafNew, "0123456789abcdef") != "" || leafNew == leaf {
				t.Errorf("leafSha256 became %q; want 64 lower-case hex digits, not the original's", leafNew)
			}
		}
		bare := copyCapture(t, partial)
		if err := os.Remove(filepath.Join(bare, "journal")); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(treeOf(t, out), treeOf(t, sanitizedInto(t, bare))) {
			t.Error("the journal changed the output: sanitizing the capture without it gives another")
		}
		report, err := os.ReadFile(out + ".sanitize-report.json")
		if err != nil {
			t.Fatal(err)
		}
		all := treeOf(t, out)
		all["(report)"] = string(report)
		for name, data := range all {
			lower := strings.ToLower(data)
			for _, form := range append([]string{leaf, strings.ReplaceAll(strings.TrimSpace(pairs(leaf)), " ", ":")},
				sessionIDs...) {
				if strings.Contains(lower, strings.ToLower(form)) {
					t.Errorf("%s holds the capture's leaf fingerprint or a session ID its journal names", name)
				}
			}
		}

		commandRefused(t, b, out)
		whole := sanitizedInto(t, complete)
		noJournal(t, whole)
		commandRefused(t, b, whole)
	})
}

// pairs is a hex string in pairs separated by spaces.
func pairs(s string) string {
	var b strings.Builder
	for i := 0; i+1 < len(s); i += 2 {
		b.WriteString(s[i:i+2] + " ")
	}
	return b.String()
}

// denylisted is a denylist file of word, given to a run in its settings file.
func denylisted(t *testing.T, word string) []string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "denylist")
	if err := os.WriteFile(p, []byte(word+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"--denylist", p}
}

// phaseAt runs f as the sanitize phase begins, until the test ends.
func phaseAt(t *testing.T, f func()) {
	t.Helper()
	hooks.OnCapturePhase(f)
	t.Cleanup(func() { hooks.OnCapturePhase(nil) })
}

// stepAt runs f at each sanitize step, until the test ends.
func stepAt(t *testing.T, f func(step, path string)) {
	t.Helper()
	hooks.OnSanitizeStep(f)
	t.Cleanup(func() { hooks.OnSanitizeStep(nil) })
}

// loggedMsg holds when a log line's message holds msg.
func loggedMsg(t *testing.T, stderr, msg string) bool {
	t.Helper()
	return slices.ContainsFunc(logLines(t, stderr), func(l map[string]any) bool {
		m, _ := l["msg"].(string)
		return strings.Contains(m, msg)
	})
}

// described is a service root with a description the sweep leaves as it is, for a denylist to find.
func described(word string) func(*stubbmc.Script) {
	return addRules(jsonAnswer("GET", "/redfish/v1/", 0, `{"@odata.id":"/redfish/v1/","Description":"`+word+`"}`))
}

func TestDefaultCapture(t *testing.T) {
	t.Run("T-CAP-259", func(t *testing.T) {
		t.Run("a default run sanitizes", func(t *testing.T) {
			withCredentials(t)
			b := serveMockup(t, nil)
			r := gitRoost(t)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t))...)
			if got.code != 0 {
				t.Fatalf("exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			raw, _ := rawIn(t, r)
			d := rawKept(t, raw)
			if !holds(t, raw, planted) || logEntries(t, d) == 0 {
				t.Fatal("the raw output does not hold the planted value and a log entry")
			}
			out := filepath.Join(r, "captures", "sanitized", filepath.Base(raw))
			sanitizedOut(t, d, out)
			if !strings.Contains(got.stdout, "tyto capture sanitize: report "+out+".sanitize-report.json\n") {
				t.Errorf("stdout %q does not name the report beside %s as tyto capture sanitize", got.stdout, out)
			}
		})
		t.Run("residual findings exit 1, the output staged and marked", func(t *testing.T) {
			withCredentials(t)
			const word = "Zorblaxian"
			b := serve(t, described(word))
			r := gitRoost(t)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), append(denylisted(t, word), "--roost", r,
				"--key", keyFile(t))...)...)
			if got.code != 1 {
				t.Fatalf("exited %d, want 1 (stderr %q)", got.code, got.stderr)
			}
			raw, _ := rawIn(t, r)
			staged := raw + ".sanitized"
			marked(t, staged)
			gone(t, filepath.Join(r, "captures", "sanitized", filepath.Base(raw)))
			report, err := os.ReadFile(staged + ".sanitize-report.json")
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Findings []struct{ File, Pointer string }
			}
			if err := json.Unmarshal(report, &doc); err != nil || len(doc.Findings) == 0 ||
				doc.Findings[0].Pointer != "/Description" || bytes.Contains(report, []byte(word)) {
				t.Errorf("the report %s does not list the finding by place alone (%v)", report, err)
			}
		})
	})
	t.Run("T-CAP-260", func(t *testing.T) {
		t.Run("a roost whose captures/sanitized git does not ignore is refused", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			if err := os.WriteFile(filepath.Join(r, ".gitignore"), []byte("/captures/raw/\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := treeOf(t, r)
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t))...)
			if got.code != 2 {
				t.Fatalf("exited %d, want 2 (stderr %q)", got.code, got.stderr)
			}
			if !maps.Equal(before, treeOf(t, r)) {
				t.Error("the refused run changed the roost")
			}
			nothingReached(t, b, filepath.Join(r, "captures", "raw"))
		})
	})
	t.Run("T-CAP-261", func(t *testing.T) {
		t.Run("no key draws one fresh key, which the run uses and writes nowhere", func(t *testing.T) {
			withCredentials(t)
			var keys [][]byte
			hooks.OnSanitizeKey(func(k []byte) { keys = append(keys, bytes.Clone(k)) })
			t.Cleanup(func() { hooks.OnSanitizeKey(nil) })
			b := serve(t, nil)
			r := gitRoost(t)
			args := sanitizingArgs(t, "https://"+b.Addr(), "--roost", r)
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			got := asDefault(t, t.Context(), args...)
			if got.code != 0 || len(keys) != 1 || len(keys[0]) != 32 {
				t.Fatalf("exit %d (stderr %q), %d keys drawn; want 0 and one key of 32 bytes", got.code, got.stderr, len(keys))
			}
			if !loggedMsg(t, got.stderr, ownKey) {
				t.Errorf("stderr %q does not say the run sanitizes with a key of its own", got.stderr)
			}
			all := map[string]string{"(stdout)": got.stdout, "(stderr)": got.stderr}
			for name, data := range treeOf(t, r) {
				all[name], all["(name) "+name] = data, name
			}
			for name, data := range treeOf(t, tmp) {
				all["(temporary) "+name] = data
			}
			if len(treeOf(t, tmp)) > 1 {
				t.Errorf("the run left %d entries in the temporary directory", len(treeOf(t, tmp))-1)
			}
			for _, form := range keyForms(keys[0]) {
				for name, data := range all {
					if strings.Contains(strings.ToLower(data), strings.ToLower(form)) {
						t.Errorf("the drawn key is in %s", name)
					}
				}
			}
		})
		t.Run("a key, from the flag or the environment, lets the run go on", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			t.Setenv("TYTO_KEY", keyFile(t))
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", gitRoost(t))...)
			if got.code != 0 || loggedMsg(t, got.stderr, ownKey) {
				t.Errorf("exit %d (stderr %q), want 0 and no word of a key of its own", got.code, got.stderr)
			}
			if count(b.Log(), "POST", coll) != 1 {
				t.Errorf("the stub saw no login: %v", targets(b.Log()))
			}
		})
	})
	t.Run("T-CAP-262", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		r := gitRoost(t)
		dir := filepath.Join(t.TempDir(), "KEYPATHQ9")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		short, open := filepath.Join(dir, "short"), filepath.Join(dir, "open")
		if err := os.WriteFile(short, []byte("too short"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(open, []byte("tyto-sanitize-test-key-32-bytes!"), 0o644); err != nil {
			t.Fatal(err)
		}
		tree := filepath.Join(workTree(t), "ignored", "KEYPATHQ9")
		if err := os.WriteFile(tree, []byte("tyto-sanitize-test-key-32-bytes!"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{short, open, tree, filepath.Join(dir, "missing")} {
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", key)...)
			if got.code != 2 || strings.Contains(got.stderr, "KEYPATHQ9") {
				t.Errorf("key %s: exit %d, stderr %q; want 2, naming no path", filepath.Base(key), got.code, got.stderr)
			}
		}
		nothingReached(t, b, filepath.Join(r, "captures", "raw"))
		if err := os.Chmod(open, 0o600); err != nil {
			t.Fatal(err)
		}
		b2 := serve(t, nil)
		got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b2.Addr(), "--roost", r, "--key", open)...)
		if got.code != 0 || count(b2.Log(), "POST", coll) != 1 {
			t.Errorf("a good key: exit %d (stderr %q), want 0 and the login", got.code, got.stderr)
		}
	})
	t.Run("T-CAP-263", func(t *testing.T) {
		withCredentials(t)
		b := serveMockup(t, nil)
		r := gitRoost(t)
		key := keyFile(t)
		got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", key, "--max-requests",
			"40")...)
		if got.code != 10 {
			t.Fatalf("exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}
		raw, all := rawIn(t, r)
		marked(t, raw)
		if len(all) != 1 {
			t.Errorf("captures/raw holds %v, want the raw output alone", all)
		}
		gone(t, filepath.Join(r, "captures", "sanitized", filepath.Base(raw)))
		if !loggedMsg(t, got.stderr, "not sanitized: the capture is partial") {
			t.Errorf("stderr %q does not say the partial run is not sanitized", got.stderr)
		}
		t.Setenv("TYTO_PASSWORD", "not-the-password")
		refused := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", gitRoost(t), "--key", key)...)
		if refused.code != 11 || !loggedMsg(t, refused.stderr, "not sanitized: the capture ended unfinished") ||
			loggedMsg(t, refused.stderr, "partial") {
			t.Errorf("a refused login: exit %d, stderr %q; want 11, not sanitized and no resume", refused.code, refused.stderr)
		}
		t.Setenv("TYTO_PASSWORD", password)
		whole := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", gitRoost(t), "--key", key,
			"--max-requests", "50000")...)
		if whole.code != 0 || loggedMsg(t, whole.stderr, "not sanitized") {
			t.Errorf("a complete run exited %d, want 0 and sanitized (stderr %q)", whole.code, whole.stderr)
		}
	})
	t.Run("T-CAP-264", func(t *testing.T) {
		withCredentials(t)
		b := serveMockup(t, nil)
		tgt := "https://" + b.Addr()
		key := keyFile(t)
		// A partial run into a roost of its own, whose raw output may well be named for the same second as another's.
		partial := func(r string) string {
			t.Helper()
			got := asDefault(t, t.Context(), sanitizingArgs(t, tgt, "--roost", r, "--key", key, "--max-requests", "40")...)
			if got.code != 10 {
				t.Fatalf("exited %d, want 10 (stderr %q)", got.code, got.stderr)
			}
			raw, _ := rawIn(t, r)
			return raw
		}
		r := gitRoost(t)
		raw := partial(r)
		// An output a settings file names is not the resume's: the journal's settings are in force, and it named none.
		fileOut := filepath.Join(t.TempDir(), "from-the-file")
		got := asDefault(t, t.Context(), "--resume", raw, "--target", tgt, "--key", key, "--roost", r, "--max-requests", "50000",
			"--config", writeConfig(t, "out: "+fileOut+"\n"))
		if got.code != 0 {
			t.Fatalf("the resume exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		sanitizedOut(t, rawKept(t, raw), filepath.Join(r, "captures", "sanitized", filepath.Base(raw)))
		gone(t, fileOut)
		dumped(t, got.stderr, "out", "", "default")

		again, out := partial(gitRoost(t)), filepath.Join(t.TempDir(), "clean")
		n := len(b.Log())
		got = asDefault(t, t.Context(), "--resume", again, "--target", tgt, "--raw", "--out", out, "--max-requests", "50000")
		if got.code != 2 || len(b.Log()) != n || !strings.Contains(got.stderr, "--out cannot be given with --resume") {
			t.Errorf("--out with --resume --raw: exit %d, sent %d; want 2, nothing sent (stderr %q)", got.code,
				len(b.Log())-n, got.stderr)
		}
		got = asDefault(t, t.Context(), "--resume", again, "--target", tgt, "--key", key, "--out", out, "--max-requests", "50000")
		if got.code != 0 {
			t.Fatalf("the resume with --out exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		dumped(t, got.stderr, "out", out, "flag")
		sanitizedOut(t, rawKept(t, again), out)

		// A resume given no key draws one, once, and sanitizes the whole capture with it, whatever the first run had.
		keyless, fixed := partial(gitRoost(t)), filepath.Join(t.TempDir(), "keyless")
		pinned, err := os.ReadFile(key)
		if err != nil {
			t.Fatal(err)
		}
		drawn := 0
		hooks.OnSanitizeKey(func(k []byte) { drawn++; copy(k, pinned) })
		t.Cleanup(func() { hooks.OnSanitizeKey(nil) })
		got = asDefault(t, t.Context(), "--resume", keyless, "--target", tgt, "--out", fixed, "--max-requests", "50000")
		if got.code != 0 || drawn != 1 || !loggedMsg(t, got.stderr, ownKey) {
			t.Fatalf("a resume with no key: exit %d, %d keys drawn; want 0, one and the words (stderr %q)", got.code, drawn,
				got.stderr)
		}
		hooks.OnSanitizeKey(nil)
		sanitizedOut(t, rawKept(t, keyless), fixed)
		whole := filepath.Join(t.TempDir(), "whole")
		var stderr bytes.Buffer
		if code := exit.Code(sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: &stderr}, map[string]string{"in": keyless,
			"out": whole, "key": key})); code != 0 {
			t.Fatalf("tyto capture sanitize exited %d (stderr %q)", code, stderr.String())
		}
		if a, w := sweptOf(t, fixed), sweptOf(t, whole); len(a) == 0 || !maps.Equal(a, w) {
			t.Error("the resumed output is not the whole raw capture sanitized with the one key it drew")
		}
	})
	t.Run("T-CAP-265", func(t *testing.T) {
		for _, c := range []struct{ run, phase, want exit.Kind }{
			{12, 13, 12}, {12, 1, 12}, {0, 13, 13}, {0, 1, 1}, {13, 1, 13}, {5, 12, 5},
		} {
			if got := exit.Resolve(capture.ProcessOrder, c.run, c.phase); got != c.want {
				t.Errorf("%d and %d resolve to %d, want %d", c.run, c.phase, got, c.want)
			}
		}
		const word = "Zorblaxian"
		for _, c := range []struct {
			name    string
			deleted stubbmc.SessionDelete
			deny    bool
			want    int
		}{
			{"a failed DELETE", stubbmc.DeleteFail, false, 12},
			{"a failed DELETE and a finding", stubbmc.DeleteFail, true, 12},
			{"a DELETE", stubbmc.DeleteOK, false, 0},
			{"a DELETE and a finding", stubbmc.DeleteOK, true, 1},
		} {
			t.Run(c.name, func(t *testing.T) {
				withCredentials(t)
				b := serve(t, func(sc *stubbmc.Script) {
					sc.Sessions.Delete = c.deleted
					described(word)(sc)
				})
				var deleteFirst bool
				phaseAt(t, func() { deleteFirst = count(b.Log(), "DELETE", session1) == 1 })
				extra := []string{"--roost", gitRoost(t), "--key", keyFile(t)}
				if c.deny {
					extra = append(extra, denylisted(t, word)...)
				}
				got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), extra...)...)
				if got.code != c.want {
					t.Errorf("exited %d, want %d (stderr %q)", got.code, c.want, got.stderr)
				}
				if !deleteFirst {
					t.Error("the sanitize phase began before the session's DELETE, or never")
				}
				if c.want == 12 && !loggedMsg(t, got.stderr, "logout failed") ||
					c.deny != loggedMsg(t, got.stderr, "residual findings") {
					t.Errorf("stderr %q does not name each condition", got.stderr)
				}
			})
		}
	})
	t.Run("T-CAP-266", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		r, key := gitRoost(t), keyFile(t)
		entered, release := make(chan struct{}), make(chan struct{})
		phaseAt(t, func() {
			close(entered)
			<-release
		})
		done := startDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", key)...)
		select {
		case <-entered:
		case got := <-done:
			t.Fatalf("the run ended before its sanitize phase: %d (stderr %q)", got.code, got.stderr)
		case <-time.After(wallLimit(t)):
			t.Fatal("the run reached no sanitize phase")
		}
		raw, _ := rawIn(t, r)
		during := sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}, map[string]string{"in": raw,
			"out": filepath.Join(t.TempDir(), "during"), "key": key})
		close(release)
		if exit.Code(during) != 2 || !strings.Contains(during.Error(), "a capture holds it") {
			t.Errorf("a sanitize of the raw output during the phase: %v; want 2, the input held", during)
		}
		if got := ends(t, done); got.code != 0 {
			t.Fatalf("the run exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		after := sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}, map[string]string{"in": raw,
			"out": filepath.Join(t.TempDir(), "after"), "key": key})
		if after != nil {
			t.Errorf("a sanitize of the raw output after the run: %v, want none", after)
		}
	})
	t.Run("T-CAP-267", func(t *testing.T) {
		for _, cancelled := range []bool{true, false} {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			phaseAt(t, func() {
				close(entered)
				<-release
			})
			var staged string
			stepAt(t, func(step, path string) {
				if step == "output" {
					staged = path
					if cancelled {
						cancel()
					}
				}
			})
			done := startDefault(t, ctx, sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t))...)
			select {
			case <-entered:
			case got := <-done:
				t.Fatalf("the run ended before its sanitize phase: %d (stderr %q)", got.code, got.stderr)
			case <-time.After(wallLimit(t)):
				t.Fatal("the run reached no sanitize phase")
			}
			// The roost as the phase finds it: the raw output whole, and the directories above it.
			before := treeOf(t, r)
			close(release)
			got := ends(t, done)
			want := map[bool]int{true: 13, false: 0}[cancelled]
			if got.code != want || staged == "" {
				t.Fatalf("cancelled %v: exited %d, want %d, the output made (stderr %q)", cancelled, got.code, want,
					got.stderr)
			}
			raw, _ := rawIn(t, r)
			if !cancelled {
				sanitizedOut(t, rawKept(t, raw), filepath.Join(r, "captures", "sanitized", filepath.Base(raw)))
				continue
			}
			if !maps.Equal(before, treeOf(t, r)) {
				t.Error("the stopped phase left the roost other than it found it")
			}
			marked(t, raw)
			if !loggedMsg(t, got.stderr, "not sanitized") {
				t.Errorf("stderr %q does not say the run is not sanitized", got.stderr)
			}
		}
	})
	t.Run("T-CAP-268", func(t *testing.T) {
		for _, panics := range []bool{true, false} {
			withCredentials(t)
			b := serve(t, nil)
			r := gitRoost(t)
			reached := false
			stepAt(t, func(step, _ string) {
				if step == "output" {
					reached = true
					if panics {
						panic("a fault in the phase")
					}
				}
			})
			got := asDefault(t, t.Context(), sanitizingArgs(t, "https://"+b.Addr(), "--roost", r, "--key", keyFile(t))...)
			want := map[bool]int{true: 5, false: 0}[panics]
			if got.code != want || !reached {
				t.Fatalf("panics %v: exited %d, want %d, the phase reached (stderr %q)", panics, got.code, want, got.stderr)
			}
			raw, all := rawIn(t, r)
			d := rawKept(t, raw)
			out := filepath.Join(r, "captures", "sanitized", filepath.Base(raw))
			if !panics {
				sanitizedOut(t, d, out)
				continue
			}
			if len(all) != 1 {
				t.Errorf("captures/raw holds %v, want the raw output alone", all)
			}
			gone(t, out)
		}
	})
}
