// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/testkit"
)

var created = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// tree lists every path below dir with its kind and what it holds, so a test sees what a call changed.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		var held string
		switch {
		case e.Type().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			held = string(b)
		case e.Type()&os.ModeSymlink != 0:
			if held, err = os.Readlink(p); err != nil {
				return err
			}
		}
		out = append(out, rel+" "+e.Type().String()+" "+strconv.Quote(held))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func marked(t *testing.T, dir string) string {
	t.Helper()
	testkit.Must(t, os.MkdirAll(dir, 0o700))
	testkit.Must(t, marker.Create(dir, marker.Capture, 1, created))
	return dir
}

func TestUnmark(t *testing.T) {
	t.Run("removes the marker at the root and nothing else", func(t *testing.T) {
		dir := marked(t, filepath.Join(t.TempDir(), "out"))
		marked(t, filepath.Join(dir, "nested"))
		testkit.Must(t, os.WriteFile(filepath.Join(dir, "capture.json"), []byte("{}\n"), 0o600))
		before := tree(t, dir)
		testkit.Must(t, unmark(dir))
		want := slices.DeleteFunc(before, func(s string) bool { return strings.HasPrefix(s, marker.Name+" ") })
		if got := tree(t, dir); !slices.Equal(got, want) {
			t.Fatalf("after unmark: %v, want %v", got, want)
		}
	})
	t.Run("removes a marker that is a FIFO", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "out")
		testkit.Must(t, os.Mkdir(dir, 0o700))
		testkit.Must(t, syscall.Mkfifo(filepath.Join(dir, marker.Name), 0o600))
		testkit.Must(t, unmark(dir))
		if got := tree(t, dir); len(got) != 1 {
			t.Fatalf("after unmark: %v, want the directory empty", got)
		}
	})
	t.Run("refuses an empty dir, leaving the marker in the working directory", func(t *testing.T) {
		dir := marked(t, filepath.Join(t.TempDir(), "out"))
		t.Chdir(dir)
		before := tree(t, dir)
		var e *exit.Error
		if err := unmark(""); !errors.As(err, &e) || e.Kind != exit.Internal {
			t.Fatalf("unmark(\"\") = %v, want an internal error", err)
		}
		if after := tree(t, dir); !slices.Equal(after, before) {
			t.Fatalf("unmark(\"\") changed %v to %v", before, after)
		}
	})
	for name, target := range map[string]func(t *testing.T, tmp string) string{
		"to a directory": func(t *testing.T, tmp string) string { return marked(t, filepath.Join(tmp, "elsewhere")) },
		"dangling":       func(t *testing.T, tmp string) string { return filepath.Join(tmp, "nowhere") },
	} {
		t.Run("removes a symlink of that name "+name+", not its target", func(t *testing.T) {
			tmp := t.TempDir()
			to := target(t, tmp)
			dir := filepath.Join(tmp, "out")
			testkit.Must(t, os.Mkdir(dir, 0o700))
			testkit.Must(t, os.Symlink(to, filepath.Join(dir, marker.Name)))
			before := tree(t, tmp)
			testkit.Must(t, unmark(dir))
			link := filepath.Join("out", marker.Name) + " "
			want := slices.DeleteFunc(before, func(s string) bool { return strings.HasPrefix(s, link) })
			if after := tree(t, tmp); !slices.Equal(after, want) {
				t.Errorf("unmark changed %v to %v; want only the link gone", before, after)
			}
		})
	}
	for name, setup := range map[string]func(t *testing.T, tmp string) string{
		"a directory that does not exist": func(t *testing.T, tmp string) string { return filepath.Join(tmp, "absent") },
		"no marker at the root, one below": func(t *testing.T, tmp string) string {
			dir := filepath.Join(tmp, "out")
			marked(t, filepath.Join(dir, "nested"))
			return dir
		},
		"a directory named as the marker": func(t *testing.T, tmp string) string {
			dir := filepath.Join(tmp, "out")
			testkit.Must(t, os.MkdirAll(filepath.Join(dir, marker.Name), 0o700))
			return dir
		},
		"a dir that is a regular file": func(t *testing.T, tmp string) string {
			dir := filepath.Join(tmp, "out")
			testkit.Must(t, os.WriteFile(dir, []byte("not a directory\n"), 0o600))
			return dir
		},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			tmp := t.TempDir()
			dir := setup(t, tmp)
			before := tree(t, tmp)
			var e *exit.Error
			if err := unmark(dir); !errors.As(err, &e) || e.Kind != exit.Internal {
				t.Fatalf("unmark = %v, want an internal error", err)
			}
			if after := tree(t, tmp); !slices.Equal(after, before) {
				t.Fatalf("a refused unmark changed %v to %v", before, after)
			}
		})
	}
}

func TestUnmarkBeside(t *testing.T) {
	t.Run("removes the marker beside a file and nothing else", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "metrics.prom")
		testkit.Must(t, os.WriteFile(file, []byte("x 1\n"), 0o600))
		before := tree(t, dir)
		testkit.Must(t, marker.CreateAt(marker.Beside(file), marker.Sanitize, 0, created))
		testkit.Must(t, unmarkBeside(file))
		if got := tree(t, dir); !slices.Equal(got, before) {
			t.Fatalf("after unmarkBeside: %v, want %v", got, before)
		}
	})
	for name, setup := range map[string]func(t *testing.T, dir string) string{
		"no file named, leaving the marker of no name in the working directory": func(t *testing.T, dir string) string {
			testkit.Must(t, marker.CreateAt(filepath.Join(dir, marker.Beside("")), marker.Sanitize, 0, created))
			return ""
		},
		"a file with no marker beside it": func(t *testing.T, dir string) string {
			file := filepath.Join(dir, "metrics.prom")
			testkit.Must(t, os.WriteFile(file, []byte("x 1\n"), 0o600))
			return file
		},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			dir := t.TempDir()
			file := setup(t, dir)
			t.Chdir(dir)
			before := tree(t, dir)
			var e *exit.Error
			if err := unmarkBeside(file); !errors.As(err, &e) || e.Kind != exit.Internal {
				t.Fatalf("unmarkBeside = %v, want an internal error", err)
			}
			if after := tree(t, dir); !slices.Equal(after, before) {
				t.Fatalf("a refused unmarkBeside changed %v to %v", before, after)
			}
		})
	}
}

func TestUnmarkHeld(t *testing.T) {
	open := func(t *testing.T, dir string) *os.File {
		t.Helper()
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	t.Run("removes the marker of the directory held, though another now stands at its path", func(t *testing.T) {
		dir := marked(t, filepath.Join(t.TempDir(), "out"))
		held := open(t, dir)
		testkit.Must(t, os.Rename(dir, dir+".moved"))
		other := marked(t, dir)
		testkit.Must(t, unmarkHeld(held))
		if _, err := os.Lstat(filepath.Join(dir+".moved", marker.Name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the held directory's marker: %v, want it gone", err)
		}
		if _, err := os.Lstat(filepath.Join(other, marker.Name)); err != nil {
			t.Errorf("the directory now at the path lost its marker: %v", err)
		}
	})
	t.Run("a directory of the marker's name, none, or no directory given is refused, nothing removed", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "out")
		testkit.Must(t, os.MkdirAll(filepath.Join(dir, marker.Name), 0o700))
		for _, f := range []*os.File{open(t, dir), open(t, t.TempDir()), nil} {
			if err := unmarkHeld(f); err == nil {
				t.Error("unmarkHeld took it")
			}
		}
		if info, err := os.Lstat(filepath.Join(dir, marker.Name)); err != nil || !info.IsDir() {
			t.Errorf("the directory of the marker's name went (%v)", err)
		}
	})
}
