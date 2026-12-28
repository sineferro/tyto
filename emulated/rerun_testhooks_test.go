// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A reset to factory that is killed between any two of its swap's renames, or before the first or after the last, leaves the
// next Open storage that is all the old or all the new, and all the new only once the swap was complete.
func TestSwapKilled(t *testing.T) {
	names := storageNames(recipe(time.Minute))
	for made := range len(swapSteps("", "", names, names)) + 1 {
		t.Run(fmt.Sprintf("killed after %d renames", made), func(t *testing.T) {
			r := newRig(t)
			r.open(recipe(time.Minute)).Close()
			from := filepath.Join(r.dir, "factory1"+partSuffix)
			if err := os.MkdirAll(filepath.Join(from, asideDir), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				for dir, text := range map[string]string{r.dir: "old", from: "new"} {
					if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			steps := swapSteps(from, r.dir, names, names)
			for _, s := range steps[:made] {
				if err := os.Rename(s[0], s[1]); err != nil {
					t.Fatal(err)
				}
			}
			// The boot environment is written over the first flash at a start, not at Open, so its text stays as planted.
			r.open(recipe(time.Minute))
			want := "old"
			if made == len(steps) {
				want = "new"
			}
			for _, n := range names {
				if got := string(readFile(t, filepath.Join(r.dir, n))); got != want {
					t.Errorf("%s holds %.8q, not the %s file", n, got, want)
				}
			}
			if _, err := os.Lstat(from); !os.IsNotExist(err) {
				t.Error("what the reset built beside is still there")
			}
		})
	}
}

// One killed as it takes the storage of a controller that is replaced away leaves the next Open all of the old storage, or new
// storage of the image once all of the old was taken.
func TestRenewKilled(t *testing.T) {
	names := storageNames(recipe(time.Minute))
	for made := range len(swapSteps("", "", names, nil)) + 1 {
		t.Run(fmt.Sprintf("killed after %d renames", made), func(t *testing.T) {
			r := newRig(t)
			r.open(recipe(time.Minute)).Close()
			from := filepath.Join(r.dir, "replaced1"+partSuffix)
			if err := os.MkdirAll(filepath.Join(from, asideDir), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				if err := os.WriteFile(filepath.Join(r.dir, n), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			steps := swapSteps(from, r.dir, names, nil)
			for _, s := range steps[:made] {
				if err := os.Rename(s[0], s[1]); err != nil {
					t.Fatal(err)
				}
			}
			r.open(recipe(time.Minute))
			for _, n := range names {
				if old := string(readFile(t, filepath.Join(r.dir, n))) == "old"; old != (made < len(steps)) {
					t.Errorf("%s is the old one's: %t", n, old)
				}
			}
		})
	}
}
