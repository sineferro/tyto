// SPDX-License-Identifier: BSD-3-Clause

package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var fileFlags = []Flag{{Name: "note"}, {Name: "config", Where: Alone}}

func TestConfigFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	regular := write("regular.yaml", "note: from the file\n")
	link := func(name, to string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sized := func(n int) string { return "note: x\n#" + strings.Repeat("y", n-len("note: x\n#")-1) + "\n" }
	for _, c := range []struct {
		name, path string
		ok         bool
	}{
		{"a regular file", regular, true},
		{"a symlink to a regular file", link("to-regular", regular), true},
		{"1 MiB", write("exact.yaml", sized(MaxFile)), true},
		{"1 MiB and a byte", write("over.yaml", sized(MaxFile+1)), false},
		{"a FIFO with no writer", pipe, false},
		{"a symlink to a FIFO", link("to-pipe", pipe), false},
		{"a directory", dir, false},
		{"no file", filepath.Join(dir, "absent"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			eff, err := Settings(fileFlags, map[string]string{"config": c.path}, nil)
			if c.ok {
				if err != nil || eff["note"].From != "file" {
					t.Errorf("Settings = %v, %v; want the file's note", eff, err)
				}
				return
			}
			wantUsage(t, "a --config that is no regular file of at most 1 MiB", err)
			if !strings.Contains(err.Error(), ErrFile.Error()) || strings.Contains(err.Error(), dir) {
				t.Errorf("the error %q is not the fixed words alone", err)
			}
		})
	}
	t.Run("no --config reads no file", func(t *testing.T) {
		if eff, err := Settings(fileFlags, nil, nil); err != nil || len(eff) != 0 {
			t.Errorf("Settings = %v, %v; want nothing set", eff, err)
		}
	})
}
