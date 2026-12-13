// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLogin(t *testing.T) {
	file := func(t *testing.T, mode os.FileMode, body string) string {
		t.Helper()
		name := filepath.Join(t.TempDir(), "login.json")
		if err := os.WriteFile(name, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, mode); err != nil {
			t.Fatal(err)
		}
		return name
	}
	t.Run("a login in a file only its user reads", func(t *testing.T) {
		user, pass, err := readLogin(file(t, 0o600, `{"user":"u","password":"p"}`))
		if err != nil || user != "u" || pass != "p" {
			t.Errorf("login = %q %q, %v", user, pass, err)
		}
	})
	for name, c := range map[string]struct {
		mode os.FileMode
		body string
	}{
		"a file the group reads":       {0o640, `{"user":"u","password":"p"}`},
		"a file anyone reads":          {0o644, `{"user":"u","password":"p"}`},
		"a file with no user":          {0o600, `{"password":"p"}`},
		"a file that is no JSON":       {0o600, `u:p`},
		"a file past the bound":        {0o600, `{"user":"u","password":"` + strings.Repeat("p", maxLogin) + `"}`},
		"a file that is empty":         {0o600, ``},
		"a file that holds two logins": {0o600, `{"user":"u"}{"user":"v"}`},
	} {
		t.Run(name, func(t *testing.T) {
			if user, pass, err := readLogin(file(t, c.mode, c.body)); err == nil || user != "" || pass != "" {
				t.Errorf("login = %q %q, %v; want a refusal and nothing read", user, pass, err)
			}
		})
	}
	t.Run("a file that is not there", func(t *testing.T) {
		if _, _, err := readLogin(filepath.Join(t.TempDir(), "none")); err == nil {
			t.Error("a login was read from nowhere")
		}
	})
	t.Run("a directory", func(t *testing.T) {
		if _, _, err := readLogin(t.TempDir()); err == nil {
			t.Error("a login was read from a directory")
		}
	})
}
