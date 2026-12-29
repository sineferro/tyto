// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSwap(t *testing.T) {
	// plant writes each file of names in dir with its text, and read is what dir holds of names, "" for one that is not there.
	plant := func(t *testing.T, dir string, files map[string]string) {
		t.Helper()
		for n, text := range files {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	read := func(dir string, names ...string) map[string]string {
		out := map[string]string{}
		for _, n := range names {
			b, _ := os.ReadFile(filepath.Join(dir, n))
			out[n] = string(b)
		}
		return out
	}
	t.Run("every new file takes the place of its old one", func(t *testing.T) {
		from, to := t.TempDir(), t.TempDir()
		plant(t, from, map[string]string{"a": "new a", "b": "new b"})
		plant(t, to, map[string]string{"a": "old a"})
		if err := swap(from, to, []string{"a", "b"}, []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
		if got := read(to, "a", "b"); got["a"] != "new a" || got["b"] != "new b" {
			t.Errorf("in place: %q", got)
		}
	})
	t.Run("a swap that fails after its first file leaves the old set whole", func(t *testing.T) {
		from, to := t.TempDir(), t.TempDir()
		// c has no old file, and b no new one to be put in place.
		plant(t, from, map[string]string{"a": "new a", "c": "new c"})
		plant(t, to, map[string]string{"a": "old a", "b": "old b"})
		if err := swap(from, to, []string{"a", "c", "b"}, []string{"a", "c", "b"}); err == nil {
			t.Fatal("the swap of a file that is not there was not refused")
		}
		if got := read(to, "a", "b", "c"); got["a"] != "old a" || got["b"] != "old b" || got["c"] != "" {
			t.Errorf("in place: %q", got)
		}
	})
}
