// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// TestStoppedAtTheStart pins that whatever a run killed before its first journal leaves in --out, the same command starts
// there again, a resume says that there is nothing to resume, and a directory that holds anything else is refused as it is.
func TestStoppedAtTheStart(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	// started is a directory as a run has it right after its first journal.
	started := func(t *testing.T) string { return killRun(t, killable(t, b), "journal", 0) }
	order := []string{marker.Name, "capture.json", "bodies", "requests.jsonl", "links.jsonl", "probes.jsonl",
		"volatile.json"}
	entries, err := os.ReadDir(started(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	if want := slices.Sorted(slices.Values(append([]string{"journal"}, order...))); !slices.Equal(names, want) {
		t.Fatalf("a started run holds %v, want %v", names, want)
	}
	cut := func(t *testing.T, n int) string {
		dir := started(t)
		for _, name := range append([]string{"journal"}, order[n:]...) {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	again := func(t *testing.T, dir string) ran {
		return command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--no-probes", "--out", dir)...)
	}
	for n := range len(order) + 1 {
		t.Run("with "+asText(order[:n]), func(t *testing.T) {
			dir := cut(t, n)
			if _, err := capdir.ReadJournal(dir); err == nil {
				t.Fatal("the directory has a journal")
			}
			res := asGiven(t, "--resume", dir, "--target", "https://"+b.Addr())
			if res.code != 2 || !strings.Contains(res.stderr, "stopped before it sent anything") {
				t.Errorf("the resume exited %d (stderr %q), want 2 and that there is nothing to resume", res.code, res.stderr)
			}
			if got := again(t, dir); got.code != 0 {
				t.Fatalf("the run started again exited %d (stderr %q), want 0", got.code, got.stderr)
			}
			if c := captured(t, dir); c.Stop != "complete" {
				t.Errorf("capture.json has stop %q, want complete", c.Stop)
			}
		})
	}
	t.Run("a journal half written", func(t *testing.T) {
		dir := cut(t, len(order))
		if err := os.WriteFile(filepath.Join(dir, ".journal.tmp"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := again(t, dir); got.code != 0 {
			t.Errorf("the run started again exited %d (stderr %q), want 0", got.code, got.stderr)
		}
	})
	for name, spoil := range map[string]func(dir string) error{
		"a journal":         func(dir string) error { return os.WriteFile(filepath.Join(dir, "journal"), nil, 0o600) },
		"a file of another": func(dir string) error { return os.WriteFile(filepath.Join(dir, "notes"), nil, 0o600) },
		"a request line": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "requests.jsonl"), []byte("{}\n"), 0o600)
		},
		"a body":             func(dir string) error { return os.WriteFile(filepath.Join(dir, "bodies", "1"), nil, 0o600) },
		"others may read it": func(dir string) error { return os.Chmod(dir, 0o755) },
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			dir := cut(t, len(order))
			if err := spoil(dir); err != nil {
				t.Fatal(err)
			}
			if got := again(t, dir); got.code != 2 || !strings.Contains(got.stderr, "exists") {
				t.Errorf("exited %d (stderr %q), want 2: it exists", got.code, got.stderr)
			}
			if _, err := os.Stat(filepath.Join(dir, "capture.json")); err != nil {
				t.Errorf("the refused directory lost its capture.json: %v", err)
			}
		})
	}
}
