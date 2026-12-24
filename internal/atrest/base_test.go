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
		"a path git ignores, not yet made":               {filepath.Join(repo, "ignored", "a", "b"), 0},
		"a path a directory pattern names, not yet made": {filepath.Join(repo, "captures", "raw"), 0},
		"a path in the work tree git does not ignore":    {filepath.Join(repo, "tracked", "a"), 2},
		"a path outside any work tree":                   {filepath.Join(plainDir(t), "a"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			err := atrest.CheckIgnored(c.path)
			if got := exit.Code(err); got != c.want {
				t.Errorf("CheckIgnored(%s) exits %d, want %d", c.path, got, c.want)
			}
			if want := c.path + " is not ignored by git"; c.want == 2 && err.Error() != want {
				t.Errorf("CheckIgnored(%s) = %q, want %q", c.path, err, want)
			}
		})
	}
}

func TestCheckIgnoredFile(t *testing.T) {
	isolate(t)
	repo := workTree(t)
	write(t, filepath.Join(repo, ".gitignore"), "/ignored/\n*.prom\nm/\n")
	for name, c := range map[string]struct {
		path string
		want int
	}{
		"a file a file pattern ignores":           {filepath.Join(repo, "tracked", "x.prom"), 0},
		"a file under an ignored directory":       {filepath.Join(repo, "ignored", "a", "x"), 0},
		"a file git does not ignore":              {filepath.Join(repo, "tracked", "x"), 2},
		"a file only a directory pattern matches": {filepath.Join(repo, "tracked", "m"), 2},
		"a file outside any work tree":            {filepath.Join(plainDir(t), "x"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := exit.Code(atrest.CheckIgnoredFile(c.path)); got != c.want {
				t.Errorf("CheckIgnoredFile(%s) exits %d, want %d", c.path, got, c.want)
			}
		})
	}
}
