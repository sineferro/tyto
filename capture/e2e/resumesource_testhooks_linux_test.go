// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const anotherBuild = "the capture was made by another build: resume it with that build, or capture again"

// partial is a capture a kill left, made by this build with a request cap of 100, and the stub it was made against.
func partial(t *testing.T) (b *bmc, out string) {
	t.Helper()
	withCredentials(t)
	b = serveMockup(t, nil)
	out = filepath.Join(t.TempDir(), "out")
	killedChild(t, nil, "journal", 9, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--max-requests", "100")...)
	return b, out
}

func TestResumeBySource(t *testing.T) {
	t.Run("a setting from the file does not block a resume, one from the command line does", func(t *testing.T) {
		b, out := partial(t)
		tgt := "https://" + b.Addr()
		file := writeConfig(t, "interval: 1h\nmax-links: 5\nnote: from the file\n")
		got := command(t, "--target", tgt, "--resume", copyCapture(t, out), "--config", file)
		if got.code != 10 {
			t.Fatalf("resumed with a file of settings: exited %d, want 10 at the first run's request cap (stderr %q)",
				got.code, got.stderr)
		}
		dump := settings(t, got.stderr)
		for _, name := range []string{"user", "password"} {
			if v, ok := dump[name]; ok {
				t.Errorf("the resume's dump holds %s: %v", name, v)
			}
		}
		if strings.Contains(got.stderr, password) || strings.Contains(got.stderr, `"value":"`+user+`"`) {
			t.Errorf("the resume's stderr holds a credential's value: %s", got.stderr)
		}
		for _, name := range []string{"interval", "max-links", "note"} {
			if v, want := dump[name], journalOf(t, out).Settings[name]; v.Value != want || v.Source != "journal" {
				t.Errorf("%s in force is %+v, want %q from the journal", name, v, want)
			}
		}
		if want := journalOf(t, out).Settings["interval"]; want != "0s" {
			t.Fatalf("the first run's interval is %q, want a value the file's differs from", want)
		}
		for _, flag := range []string{"--note=x", "--auth=basic", "--pass2=all"} {
			commandRefused(t, b, out, flag)
		}
	})
	t.Run("a cap from the file is ignored, one from the command line counts", func(t *testing.T) {
		b, out := partial(t)
		tgt := "https://" + b.Addr()
		for _, key := range []string{"max-requests: 50\n", "max-runtime: 1m\n"} {
			dir := copyCapture(t, out)
			if got := command(t, "--target", tgt, "--resume", dir, "--config", writeConfig(t, key)); got.code != 10 {
				t.Fatalf("a file with %q: exited %d, want 10 under the journal's caps (stderr %q)", key, got.code, got.stderr)
			}
			if c := captured(t, dir); c.Limits.MaxRequests != 100 || c.Limits.MaxRuntimeMS != 2*60*60*1000 {
				t.Errorf("a file with %q: capture.json holds the caps %d and %d ms, want the journal's", key,
					c.Limits.MaxRequests, c.Limits.MaxRuntimeMS)
			}
		}
		refusedFor(t, command(t, "--target", tgt, "--resume", copyCapture(t, out), "--max-requests", "50"), 2,
			"--max-requests with --resume is a count no lower than the one in force")
		if got := command(t, "--target", tgt, "--resume", copyCapture(t, out), "--max-requests", "120"); got.code != 10 {
			t.Errorf("a raised cap by flag: exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}
	})
	t.Run("a capture another build made is refused as such, whatever else is wrong with it", func(t *testing.T) {
		b, out := partial(t)
		tgt := "https://" + b.Addr()
		other := func(t *testing.T, edits map[string]func([]byte) []byte) string {
			t.Helper()
			dir := copyCapture(t, out)
			edits["UNSANITIZED"] = func(d []byte) []byte {
				return []byte(strings.Replace(string(d), "tyto capture v1.2.0-ae54678", "tyto capture v1.3.0-1234567", 1))
			}
			for name, edit := range edits {
				edited(t, dir, name, edit)
			}
			return dir
		}
		oneSettingLess := editJSON(t, func(m map[string]any) { delete(m["settings"].(map[string]any), "retries") })
		for name, edits := range map[string]map[string]func([]byte) []byte{
			"a setting fewer": {"journal": oneSettingLess},
			"a newer capture.json": {"journal": oneSettingLess, "capture.json": editJSON(t, func(m map[string]any) {
				m["format"], m["futureField"] = 2, 1
			})},
		} {
			dir := other(t, edits)
			before, sent := treeOf(t, dir), len(b.Log())
			refusedFor(t, command(t, "--target", tgt, "--resume", dir), 2, anotherBuild)
			if len(b.Log()) != sent {
				t.Errorf("%s: a refused resume sent %v", name, targets(after(b, sent)))
			}
			sameTree(t, dir, before)
		}
	})
	t.Run("a journal of this build that is damaged is refused as unreadable", func(t *testing.T) {
		b, out := partial(t)
		tgt := "https://" + b.Addr()
		dir := copyCapture(t, out)
		edited(t, dir, "journal", editJSON(t, func(m map[string]any) { delete(m["settings"].(map[string]any), "retries") }))
		refusedFor(t, command(t, "--target", tgt, "--resume", dir), 2,
			"--resume names no capture that can be resumed: its journal cannot be read")
		if got := command(t, "--target", tgt, "--resume", copyCapture(t, out)); got.code != 10 {
			t.Errorf("the same capture undamaged: exited %d, want 10 (stderr %q)", got.code, got.stderr)
		}
	})
	t.Run("a capture without a readable marker is no capture that can be resumed", func(t *testing.T) {
		b, out := partial(t)
		dir := copyCapture(t, out)
		if err := os.Remove(filepath.Join(dir, "UNSANITIZED")); err != nil {
			t.Fatal(err)
		}
		refusedFor(t, command(t, "--target", "https://"+b.Addr(), "--resume", dir), 2,
			"--resume names no capture that can be resumed")
	})
}
