// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

func TestSanitizedTree(t *testing.T) {
	m := machines.Named(t, "plain")
	got := fixtures.SanitizedTree(t, fixtures.CaptureDir, m.Tree(t), fixtures.Tree{Seed: 7, Now: now})
	for _, id := range m.Machine.Identity {
		pseudonym := got.Pseudonyms[id.Value]
		if pseudonym == "" || pseudonym == id.Value {
			t.Errorf("the machine's %s %q became %q; want a pseudonym", id.Class, id.Value, pseudonym)
		}
		for name, data := range filesUnder(t, got.Dir) {
			if bytes.Contains(data, []byte(id.Value)) {
				t.Errorf("%s still holds the machine's %s", name, id.Class)
			}
		}
	}
	again := fixtures.SanitizedTree(t, fixtures.CaptureDir, m.Tree(t), fixtures.Tree{Seed: 7, Now: now})
	for orig, pseudonym := range got.Pseudonyms {
		if again.Pseudonyms[orig] != pseudonym {
			t.Errorf("%q became %q, then %q: the build is not repeatable", orig, pseudonym, again.Pseudonyms[orig])
		}
	}
}

// The caller's TYTO_ settings never reach the sanitizer's run.
func TestSanitizedTreeSettings(t *testing.T) {
	m := machines.Named(t, "plain")
	build := func() fixtures.Sanitized {
		return fixtures.SanitizedTree(t, fixtures.CaptureDir, m.Tree(t), fixtures.Tree{Seed: 7, Now: now})
	}
	// capture.json dates the run.
	files := func(dir string) map[string][]byte {
		out := filesUnder(t, dir)
		delete(out, "capture.json")
		return out
	}
	plain := build()
	waivers := filepath.Join(t.TempDir(), "waivers")
	if err := os.WriteFile(waivers, []byte("not a waiver file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"TYTO_DROP_ETAGS": "true", "TYTO_WAIVERS": waivers, "TYTO_KEEP_LOGS": "true",
		"TYTO_REPLACE_OUI": "true", "TYTO_TIME_SHIFT": "1h", "TYTO_RULES": "no-such-rules"} {
		t.Setenv(k, v)
	}
	set := build()
	a, b := files(plain.Dir), files(set.Dir)
	if len(a) == 0 || !maps.EqualFunc(a, b, bytes.Equal) || !maps.Equal(plain.Pseudonyms, set.Pseudonyms) {
		t.Error("the caller's settings changed the sanitized output")
	}
}
