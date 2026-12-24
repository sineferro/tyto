// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestReadRegular(t *testing.T) {
	dir := t.TempDir()
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "four"), []byte("abcd"), 0o600))
	testkit.Must(t, os.WriteFile(filepath.Join(dir, "other"), []byte("zz"), 0o600))
	testkit.Must(t, os.Mkdir(filepath.Join(dir, "sub"), 0o700))
	testkit.Must(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	testkit.Must(t, os.Symlink("other", filepath.Join(dir, "link")))
	testkit.Must(t, os.Link(filepath.Join(dir, "other"), filepath.Join(dir, "hard")))
	root, err := os.OpenRoot(dir)
	testkit.Must(t, err)
	defer root.Close()
	for _, c := range []struct {
		name string
		file string
		most int64
		want string
		err  error
	}{
		{"a file of exactly the bound", "four", 4, "abcd", nil},
		{"a file one byte over the bound", "four", 3, "", atrest.ErrLimit},
		{"a bound of zero on an empty read", "four", 0, "", atrest.ErrLimit},
		{"a missing file", "absent", 4, "", os.ErrNotExist},
		{"a directory", "sub", 4, "", atrest.ErrNotRegular},
		{"a FIFO is refused, not waited on", "pipe", 4, "", atrest.ErrNotRegular},
		{"a symlink", "link", 4, "", atrest.ErrNotRegular},
		{"a file with a second name", "hard", 4, "", atrest.ErrNotRegular},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := atrest.ReadRegular(root, c.file, c.most)
			if c.err == nil && (err != nil || string(got) != c.want) {
				t.Fatalf("ReadRegular = %q, %v; want %q", got, err, c.want)
			}
			if c.err != nil && (!errors.Is(err, c.err) || got != nil) {
				t.Fatalf("ReadRegular = %q, %v; want %v", got, err, c.err)
			}
			if err != nil && strings.Contains(err.Error(), c.file) {
				t.Errorf("an error that names the file: %v", err)
			}
		})
	}
}

func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "four")
	testkit.Must(t, os.WriteFile(name, []byte("abcd"), 0o600))
	testkit.Must(t, os.Symlink("four", filepath.Join(dir, "link")))
	testkit.Must(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	for _, c := range []struct {
		name string
		file string
		most int64
		want string
		err  error
	}{
		{"a file of exactly the bound", name, 4, "abcd", nil},
		{"a file one byte over the bound", name, 3, "", atrest.ErrLimit},
		{"a symlink to a file is followed", filepath.Join(dir, "link"), 4, "abcd", nil},
		{"a FIFO is refused, not waited on", filepath.Join(dir, "pipe"), 4, "", atrest.ErrNotRegular},
		{"a directory", dir, 4, "", atrest.ErrNotRegular},
		{"a missing file", filepath.Join(dir, "absent"), 4, "", os.ErrNotExist},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := atrest.ReadFile(c.file, c.most)
			if c.err == nil && (err != nil || string(got) != c.want) {
				t.Fatalf("ReadFile = %q, %v; want %q", got, err, c.want)
			}
			if c.err != nil && (!errors.Is(err, c.err) || got != nil) {
				t.Fatalf("ReadFile = %q, %v; want %v", got, err, c.err)
			}
			if err != nil && strings.Contains(err.Error(), dir) {
				t.Errorf("an error that names the file: %v", err)
			}
		})
	}
}

// A procfs file reports size 0, so only the bound on the bytes read refuses one over it.
func TestReadFileOfUnreportedSize(t *testing.T) {
	const name = "/proc/self/status"
	if got, err := atrest.ReadFile(name, 8); !errors.Is(err, atrest.ErrLimit) || got != nil {
		t.Errorf("a file over the bound: %d bytes, %v; want ErrLimit", len(got), err)
	}
	if got, err := atrest.ReadFile(name, 1<<20); err != nil || len(got) == 0 {
		t.Errorf("a file under the bound: %d bytes, %v; want its content", len(got), err)
	}
}

func FuzzReadRegular(f *testing.F) {
	for _, s := range []string{"", "a", "abcd", "abcde", strings.Repeat("x", 64)} {
		f.Add([]byte(s), int64(4))
	}
	f.Fuzz(func(t *testing.T, data []byte, most int64) {
		dir := t.TempDir()
		testkit.Must(t, os.WriteFile(filepath.Join(dir, "f"), data, 0o600))
		root, err := os.OpenRoot(dir)
		testkit.Must(t, err)
		defer root.Close()
		got, err := atrest.ReadRegular(root, "f", most)
		switch {
		case int64(len(data)) <= most && (err != nil || string(got) != string(data)):
			t.Fatalf("a file of %d bytes under %d: %q, %v", len(data), most, got, err)
		case int64(len(data)) > most && (!errors.Is(err, atrest.ErrLimit) || got != nil):
			t.Fatalf("a file of %d bytes over %d: %q, %v", len(data), most, got, err)
		}
	})
}
