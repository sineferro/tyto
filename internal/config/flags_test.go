// SPDX-License-Identifier: BSD-3-Clause

package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
)

func TestSettings(t *testing.T) {
	flags := []Flag{{Name: "out", Default: "def-out"}, {Name: "mode"}, {Name: "token", Env: "TYTO_TOKEN", Secret: true},
		{Name: "config", Where: Alone}}
	t.Run("the table's defaults fill what nothing sets, and a flag read alone is no setting", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(file, []byte("config: file.yaml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e, err := Settings(flags, map[string]string{"mode": "flag-mode", "config": file}, envOf("TYTO_TOKEN", "t"))
		if err == nil {
			t.Fatalf("config in the file: accepted as %v", e)
		}
		if err := os.WriteFile(file, []byte("# nothing\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e, err = Settings(flags, map[string]string{"mode": "flag-mode", "config": file}, envOf("TYTO_TOKEN", "t",
			"TYTO_CONFIG", "env.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		want := Effective{"out": {Val: "def-out", From: "default"}, "mode": {Val: "flag-mode", From: "flag"},
			"token": {Val: "t", From: "env", Secret: true}}
		if len(e) != len(want) || e["out"] != want["out"] || e["mode"] != want["mode"] || e["token"] != want["token"] {
			t.Errorf("Settings = %v, want %v", e, want)
		}
	})
	t.Run("a secret or an unknown flag given is a usage error", func(t *testing.T) {
		for name, set := range map[string]map[string]string{"a secret": {"token": "t"}, "an unknown flag": {"bogus": "x"}} {
			_, err := Settings(flags, set, nil)
			wantUsage(t, name, err)
		}
	})
}

// An environment is read by the program's own names alone: a caller that names no prefix has no variable read as its own.
func TestEnvSettings(t *testing.T) {
	flags := []Flag{{Name: "password", Env: "{env}PASSWORD", Secret: true}}
	var asked []string
	env := Env{Program: Program{Name: "nest"}, Getenv: func(name string) (string, bool) {
		asked = append(asked, name)
		return "p", true
	}}
	if e, err := env.Settings(flags, nil); exit.Code(err) != int(exit.Internal) || len(asked) != 0 {
		t.Errorf("no prefix: Settings = %v, %v with %q read, want it refused as internal and nothing read", e, err, asked)
	}
	env.Program.Env = "NEST_"
	if e, err := env.Settings(flags, nil); err != nil || e["password"].Val != "p" ||
		!slices.Equal(asked, []string{"NEST_PASSWORD"}) {
		t.Errorf("a prefix: Settings = %v, %v with %q read, want NEST_PASSWORD's value", e, err, asked)
	}
	if e, err := (Env{}).Settings(flags, nil); err != nil || len(e) != 0 {
		t.Errorf("no environment: Settings = %v, %v, want nothing set", e, err)
	}
}
