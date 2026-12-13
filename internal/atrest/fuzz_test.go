// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
)

func FuzzOpen(f *testing.F) {
	for _, seed := range [][3]string{
		{"", "plat", ""}, {"ignored/run", "plat", ""}, {"tracked/x", "plat", ""}, {"ignored/../tracked/y", "plat", ""},
		{"ignored/a/../b", "x", ""}, {"", "a/b", ""}, {"", "..", ""}, {"ignored/x", "", ""}, {"ignored", "plat", ""},
		{"ignored/a\x00b", "plat", ""}, {"ignored/./c/.", "plat", ""}, {".git/x", "plat", ""},
		{"", "plat", "sub"}, {"", "plat", "sub/deeper"}, {"", "plat", "absent"}, {"", "plat", "tracked/../sub"},
		{"", "plat", "."}, {"ignored/x", "plat", "sub"},
	} {
		f.Add(seed[0], seed[1], seed[2])
	}
	f.Add("", strings.Repeat("a", 256), "")
	f.Fuzz(func(t *testing.T, out, label, base string) {
		// Only paths that stay inside the work tree, so fuzzing never makes directories elsewhere.
		if out != "" && !filepath.IsLocal(out) || base != "" && !filepath.IsLocal(base) {
			t.Skip()
		}
		isolate(t)
		repo := enteredWorkTree(t)
		before := listing(t, repo)
		d, err := atrest.Open(base, out, label, started)
		badLabel := label == "" || label == "." || label == ".." || strings.ContainsAny(label, "/\x00")
		if err != nil {
			var e *exit.Error
			if !errors.As(err, &e) || (e.Kind != exit.Usage && e.Kind != exit.Internal) {
				t.Fatalf("Open(%q, %q, %q) = %v; want a usage or internal error", base, out, label, err)
			}
			if after := listing(t, repo); !slices.Equal(after, before) {
				t.Fatalf("a refused Open(%q, %q, %q) changed the tree", base, out, label)
			}
			return
		}
		if badLabel {
			t.Fatalf("Open(%q, %q, %q) took a label that is not one path element", base, out, label)
		}
		if !strings.HasPrefix(d.Path, repo+string(filepath.Separator)) {
			t.Fatalf("Open(%q, %q, %q) made %s, outside the work tree", base, out, label, d.Path)
		}
		info, err := os.Lstat(d.Path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("Open(%q, %q, %q) made %s: %v, %v; want a private directory", base, out, label, d.Path, info, err)
		}
		if err := exec.Command("git", "-C", repo, "check-ignore", "-q", "--", d.Path+"/").Run(); err != nil {
			t.Fatalf("Open(%q, %q, %q) made %s, which git does not ignore (%v)", base, out, label, d.Path, err)
		}
		if _, err := atrest.Open(base, out, label, started); exit.Code(err) != 2 {
			t.Fatalf("a second Open(%q, %q, %q) = %v; want a usage error, the directory existing", base, out, label, err)
		}
	})
}
