// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
)

func TestOpenBase(t *testing.T) {
	isolate(t)
	t.Run("an empty out names captures/raw under the base, whatever the working directory", func(t *testing.T) {
		base, elsewhere := workTree(t), workTree(t)
		t.Chdir(elsewhere)
		before := listing(t, elsewhere)
		d, err := atrest.Open(base, "", "plat", started)
		checkMade(t, d, err, filepath.Join(base, "captures", "raw", stamp))
		if got := listing(t, elsewhere); !slices.Equal(got, before) {
			t.Errorf("the working directory's tree changed: %v then %v", before, got)
		}
	})
	t.Run("a base reached through a link is resolved", func(t *testing.T) {
		t.Chdir(plainDir(t))
		base := plainDir(t)
		link := filepath.Join(plainDir(t), "link")
		symlink(t, base, link)
		d, err := atrest.Open(link, "", "plat", started)
		checkMade(t, d, err, filepath.Join(base, "captures", "raw", stamp))
	})
	t.Run("an out beats the base, which is left as it was", func(t *testing.T) {
		t.Chdir(plainDir(t))
		base, out := plainDir(t), filepath.Join(plainDir(t), "out")
		before := listing(t, base)
		d, err := atrest.Open(base, out, "plat", started)
		checkMade(t, d, err, out)
		if after := listing(t, base); !slices.Equal(after, before) {
			t.Errorf("the base gained entries: %v", after)
		}
	})
	t.Run("a base that is not there is refused, and made nowhere", func(t *testing.T) {
		t.Chdir(plainDir(t))
		parent := plainDir(t)
		before := listing(t, parent)
		_, err := atrest.Open(filepath.Join(parent, "absent"), "", "plat", started)
		if exit.Code(err) != 2 {
			t.Errorf("Open = %v, want a usage error", err)
		}
		if after := listing(t, parent); !slices.Equal(after, before) {
			t.Errorf("a refused Open made %v", after)
		}
	})
	t.Run("a base in a work tree that does not ignore captures/raw is refused, and made nowhere", func(t *testing.T) {
		t.Chdir(plainDir(t))
		base := plainDir(t)
		gitInit(t, base, "/other/\n")
		before := listing(t, base)
		_, err := atrest.Open(base, "", "plat", started)
		if exit.Code(err) != 2 {
			t.Errorf("Open = %v, want a usage error", err)
		}
		if after := listing(t, base); !slices.Equal(after, before) {
			t.Errorf("a refused Open made %v", after)
		}
	})
}

func TestCheckIgnored(t *testing.T) {
	isolate(t)
	repo := workTree(t)
	for name, c := range map[string]struct {
		path string
		want int
	}{
		"a path git ignores, not yet made":            {filepath.Join(repo, "ignored", "a", "b"), 0},
		"a path in the work tree git does not ignore": {filepath.Join(repo, "tracked", "a"), 2},
		"a path outside any work tree":                {filepath.Join(plainDir(t), "a"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := exit.Code(atrest.CheckIgnored(c.path)); got != c.want {
				t.Errorf("CheckIgnored(%s) exits %d, want %d", c.path, got, c.want)
			}
		})
	}
}
