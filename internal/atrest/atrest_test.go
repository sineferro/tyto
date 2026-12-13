// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
)

func TestWriteFile(t *testing.T) {
	t.Run("a new file, 0600 even with no umask", func(t *testing.T) {
		old := syscall.Umask(0)
		defer syscall.Umask(old)
		path := filepath.Join(t.TempDir(), "f")
		if err := atrest.WriteFile(path, []byte("data")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "data" || info.Mode().Perm() != 0o600 {
			t.Fatalf("file %q (%v), mode %v; want data, 0600", data, err, info.Mode().Perm())
		}
	})
	t.Run("refuses a path that exists, and leaves it", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := atrest.WriteFile(path, []byte("data")); err == nil {
			t.Fatal("WriteFile over an existing file = nil, want a refusal")
		}
		if data, _ := os.ReadFile(path); string(data) != "keep" {
			t.Fatalf("the existing file now holds %q", data)
		}
	})
}
