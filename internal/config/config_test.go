// SPDX-License-Identifier: BSD-3-Clause

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
)

// keys read three variables; mode reads none, though TYTO_MODE would be its derived name.
var keys = []Key{{Name: "out", Env: "TYTO_OUT"}, {Name: "max-auth-failures", Env: "TYTO_MAX_AUTH_FAILURES"}, {Name: "mode"},
	{Name: "password", Env: "TYTO_PASSWORD", Secret: true}}

func wantUsage(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: accepted", what)
	}
	if got := exit.Code(err); got != 2 {
		t.Fatalf("%s: exit code %d, want 2 (usage): %v", what, got, err)
	}
}

// envOf stands in for os.LookupEnv; pairs are name, value.
func envOf(kv ...string) func(string) (string, bool) {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestResolve(t *testing.T) {
	src := Sources{
		Flags: map[string]string{"out": "flag-out"},
		Env: envOf("TYTO_OUT", "env-out", "TYTO_MAX_AUTH_FAILURES", "5", "TYTO_PASSWORD", "fake-pass", "TYTO_UNRELATED", "1",
			"TYTO_MODE", "env-mode", "HOME", "/x"),
		File:     []byte("out: file-out\nmax-auth-failures: 9\nmode: local\n"),
		Defaults: map[string]string{"out": "def-out", "max-auth-failures": "3", "mode": "service"},
	}
	t.Run("precedence flags > env > file > defaults", func(t *testing.T) {
		e, err := Resolve(keys, src)
		if err != nil {
			t.Fatal(err)
		}
		want := []struct {
			key string
			v   Value
		}{
			{"max-auth-failures", Value{Val: "5", From: "env"}},
			{"mode", Value{Val: "local", From: "file"}},
			{"out", Value{Val: "flag-out", From: "flag"}},
			{"password", Value{Val: "fake-pass", From: "env", Secret: true}},
		}
		for _, w := range want {
			if e[w.key] != w.v {
				t.Errorf("%s = %+v, want %+v", w.key, e[w.key], w.v)
			}
		}
		if len(e) != len(want) { // TYTO_UNRELATED, TYTO_MODE (no key names it) and HOME must not add keys
			t.Errorf("Effective has %d keys, want %d: %v", len(e), len(want), e)
		}
	})
	t.Run("a file scalar is its YAML text, without quotes", func(t *testing.T) {
		// Decoding to a typed value would turn these into 9, 1000, 16, true, true, null and 3.1.
		for text, want := range map[string]string{
			"09": "09", "1e3": "1e3", "0x10": "0x10", "on": "on", "true": "true", "~": "~", "3.10": "3.10",
			`"09"`: "09", `'on'`: "on",
		} {
			e, err := Resolve(keys, Sources{File: []byte("max-auth-failures: " + text + "\n")})
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			if e["max-auth-failures"] != (Value{Val: want, From: "file"}) {
				t.Errorf("%s: max-auth-failures = %+v, want %q", text, e["max-auth-failures"], want)
			}
		}
	})
	t.Run("an empty environment value is set", func(t *testing.T) {
		e, err := Resolve(keys, Sources{
			Env:      envOf("TYTO_OUT", ""),
			Defaults: map[string]string{"out": "def-out"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if e["out"] != (Value{Val: "", From: "env"}) {
			t.Fatalf("out = %+v, want empty from env", e["out"])
		}
	})
	t.Run("defaults fill what nothing sets; unset keys are absent", func(t *testing.T) {
		e, err := Resolve(keys, Sources{Defaults: map[string]string{"out": "def-out"}})
		if err != nil {
			t.Fatal(err)
		}
		if e["out"] != (Value{Val: "def-out", From: "default"}) {
			t.Fatalf("out = %+v", e["out"])
		}
		if _, ok := e["mode"]; ok {
			t.Fatalf("mode = %+v, want absent", e["mode"])
		}
	})
	t.Run("a default for a credential is a programming error", func(t *testing.T) {
		_, err := Resolve(keys, Sources{Defaults: map[string]string{"password": "x"}})
		if exit.Code(err) != 5 {
			t.Fatalf("err = %v (code %d), want Internal (5)", err, exit.Code(err))
		}
	})
	t.Run("secrets stay out of fmt and JSON renderings", func(t *testing.T) {
		e, err := Resolve(keys, Sources{Env: envOf("TYTO_PASSWORD", "hunter2", "TYTO_OUT", "visible-out")})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := json.Marshal(e)
		outs := map[string]string{"JSON": string(j)}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			outs[verb] = fmt.Sprintf(verb, e)
		}
		for name, out := range outs {
			if strings.Contains(out, "hunter2") {
				t.Errorf("%s shows the credential: %s", name, out)
			}
			if !strings.Contains(out, "visible-out") {
				t.Errorf("%s lost the non-secret value: %s", name, out)
			}
		}
	})
	t.Run("an unknown key in the file is a usage error", func(t *testing.T) {
		_, err := Resolve(keys, Sources{File: []byte("bogus: 1\n")})
		wantUsage(t, "unknown file key", err)
		if e := (*exit.Error)(nil); !errors.As(err, &e) || e.Kind != exit.Usage {
			t.Fatalf("err = %#v, want an *exit.Error of kind usage", err)
		}
	})
	t.Run("unknown flag is a usage error", func(t *testing.T) {
		_, err := Resolve(keys, Sources{Flags: map[string]string{"bogus": "1"}})
		wantUsage(t, "unknown flag", err)
	})
	t.Run("a file that is not a YAML mapping is a usage error", func(t *testing.T) {
		for _, f := range []string{
			"- out\n", "out: [a, b]\n", "out: {x: 1}\n", "out: \"unterminated\n",
			"out: a\nout: b\n",        // a key set twice
			"? [a, b]\n: x\n",         // a key that is not a name
			"out: a\n---\nbogus: 1\n", // a second document, which would dodge the unknown-key check
		} {
			_, err := Resolve(keys, Sources{File: []byte(f)})
			wantUsage(t, "file "+f, err)
		}
	})
	t.Run("a credential from a flag is a usage error, even empty", func(t *testing.T) {
		for _, v := range []string{"fake-pass", ""} {
			_, err := Resolve(keys, Sources{Flags: map[string]string{"password": v}})
			wantUsage(t, "password flag "+v, err)
		}
	})
	t.Run("a credential in the file is a usage error", func(t *testing.T) {
		_, err := Resolve(keys, Sources{File: []byte("password: fake-pass\n")})
		wantUsage(t, "password in file", err)
	})
	t.Run("Dump lists every key sorted with its source, and no secret", func(t *testing.T) {
		e, err := Resolve(keys, src)
		if err != nil {
			t.Fatal(err)
		}
		got := e.Dump()
		if strings.Contains(got, "fake-pass") || strings.Contains(got, "password") {
			t.Fatalf("Dump() shows the credential: %s", got)
		}
		dumped := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		want := [][3]string{{"max-auth-failures", "5", "env"}, {"mode", "local", "file"}, {"out", "flag-out", "flag"}}
		if len(dumped) != len(want) {
			t.Fatalf("Dump() =\n%s\nwant %d lines", got, len(want))
		}
		for i, w := range want {
			if !strings.HasPrefix(dumped[i], w[0]) || !strings.Contains(dumped[i], w[1]) || !strings.Contains(dumped[i], w[2]) {
				t.Errorf("line %d = %q, want key %s first, value %s and source %s", i, dumped[i], w[0], w[1], w[2])
			}
		}
	})
}
