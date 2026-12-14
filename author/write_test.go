// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// endsAfter is a context that ends once n of files are in the roost at dir, however often it is asked, panicking then
// where panics is set; then, where given, runs on dir once as it first ends.
type endsAfter struct {
	context.Context
	dir    string
	files  []file
	n      int
	panics bool
	then   func(dir string)
}

var errPanicked = errors.New("a panic mid-write")

func (c *endsAfter) Err() error {
	written := 0
	for _, f := range c.files {
		if _, err := os.Lstat(filepath.Join(c.dir, f.path)); err == nil {
			written++
		}
	}
	if written < c.n {
		return nil
	}
	if c.then != nil {
		c.then(c.dir)
		c.then = nil
	}
	if c.panics {
		panic(errPanicked)
	}
	return context.Canceled
}

func TestStoreCutShort(t *testing.T) {
	files := []file{{"platforms/p/a.yaml", []byte("a\n")}, {"platforms/p/sub/b.yaml", []byte("b\n")},
		{"machines/m.yaml", []byte("m\n")}}
	tree := func(t *testing.T, dir string) []string {
		t.Helper()
		var out []string
		if err := fs.WalkDir(os.DirFS(dir), ".", func(p string, _ fs.DirEntry, err error) error {
			out = append(out, p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// stored is a roost that holds platforms/ and a file in it already, what tree it holds before store, and the
	// panic and error of store with a context that ends as ends says, once given the roost and the files.
	stored := func(t *testing.T, ends endsAfter) (dir string, before []string, panicked any, err error) {
		t.Helper()
		dir = t.TempDir()
		write(t, dir, "platforms/kept.yaml", "kept\n")
		before = tree(t, dir)
		ends.Context, ends.dir, ends.files = t.Context(), dir, files
		ctx := &ends
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		defer func() { panicked = recover() }()
		return dir, before, nil, store(ctx, root, files)
	}
	t.Run("a context that never ends writes every file", func(t *testing.T) {
		dir, before, _, err := stored(t, endsAfter{n: len(files) + 1})
		if got := tree(t, dir); err != nil || len(got) != len(before)+6 {
			t.Errorf("store = %v, and the roost holds %v", err, got)
		}
	})
	for n := range len(files) {
		t.Run(fmt.Sprintf("an interruption after %d files removes what was written", n), func(t *testing.T) {
			dir, before, _, err := stored(t, endsAfter{n: n})
			if !errors.Is(err, ErrInterrupted) || errors.Is(err, ErrLeft) {
				t.Errorf("store ended after %d files = %v, want %v alone", n, err, ErrInterrupted)
			}
			if got := tree(t, dir); !slices.Equal(got, before) {
				t.Errorf("store ended after %d files left %v, want %v", n, got, before)
			}
		})
		t.Run(fmt.Sprintf("a panic after %d files removes what was written and goes on", n), func(t *testing.T) {
			dir, before, panicked, _ := stored(t, endsAfter{n: n, panics: true})
			if panicked != errPanicked {
				t.Errorf("store panicking after %d files recovered %v, want the panic", n, panicked)
			}
			if got := tree(t, dir); !slices.Equal(got, before) {
				t.Errorf("store panicking after %d files left %v, want %v", n, got, before)
			}
		})
	}
	t.Run("a removal that fails is said", func(t *testing.T) {
		_, _, _, err := stored(t, endsAfter{n: 1, then: func(dir string) {
			// The directory of the first file written keeps it, so that the rollback cannot remove it.
			held := filepath.Join(dir, "platforms/p")
			if err := os.Chmod(held, 0o500); err != nil { //nolint:gosec // a directory needs its search bit to be read
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(held, 0o750) }) //nolint:gosec // so the test's directory can be removed
		}})
		if !errors.Is(err, ErrInterrupted) || !errors.Is(err, ErrLeft) {
			t.Errorf("store whose rollback cannot remove a file = %v, want %v and %v", err, ErrInterrupted, ErrLeft)
		}
	})
}
