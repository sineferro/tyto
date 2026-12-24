// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/platform"
)

func TestParseEmulation(t *testing.T) {
	t.Run("a file read alone reads as in a tree, its references left unchecked", func(t *testing.T) {
		e, err := platform.ParseEmulation([]byte(emuRich))
		if err != nil {
			t.Fatal(err)
		}
		r := e.Recipes[0]
		if len(r.I2C) == 0 || r.Storage[0].Index == nil || r.Ready.Within == 0 || len(r.Links) != 1 {
			t.Errorf("read as %+v", r)
		}
	})
	t.Run("what is written reads back the same", func(t *testing.T) {
		// Empty options are the same as none, and are not written.
		e, err := platform.ParseEmulation([]byte(strings.Replace(emuRich, ", options: {}", "", 1)))
		if err != nil {
			t.Fatal(err)
		}
		out, err := yaml.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		back, err := platform.ParseEmulation(out)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !reflect.DeepEqual(e, back) {
			t.Errorf("read back as %+v\n%s", back, out)
		}
		if !strings.Contains(string(out), "size: 64MiB") {
			t.Errorf("a size is not written in its unit:\n%s", out)
		}
	})
	for _, c := range []struct{ name, from, to string }{
		{"an unknown key", "    kcs: 3\n", "    kcs: 3\n    nope: 1\n"},
		{"a value outside its bounds", "kcs: 3", "kcs: 9"},
		{"a kind that is not this", "kind: Emulation", "kind: Hardware"},
		{"a device that opens a file", "driver: tmp105", "driver: loader"},
		{"two documents", "kind: Emulation\n", "kind: Emulation\n---\n"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			if _, err := platform.ParseEmulation([]byte(strings.Replace(emuRich, c.from, c.to, 1))); err == nil {
				t.Error("accepted")
			}
		})
	}
	t.Run("a file a tree takes reads alone, its parts of every kind and a held flash too", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join("testdata", "emulation", "*.yaml"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files: %v", err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := platform.ParseEmulation(b); err != nil {
				t.Errorf("%s: %v", filepath.Base(f), err)
			}
		}
	})
	t.Run("a size is a whole number of MiB or bytes", func(t *testing.T) {
		for text, want := range map[string]platform.Size{"512MiB": 512 << 20, "4096": 4096, "1GiB": 1 << 30} {
			if got, err := platform.ParseSize(text); err != nil || got != want {
				t.Errorf("%s: %d, %v", text, got, err)
			}
		}
		for _, text := range []string{"", "1.5GiB", "big", "-", "0GiB", "-1KiB", "010", "1_000", "0o10", "-17179869183GiB",
			"-9223372036854775808GiB"} {
			if got, err := platform.ParseSize(text); err == nil {
				t.Errorf("%q: read as %d", text, got)
			}
		}
	})
	t.Run("a size is written in the largest unit that holds it whole", func(t *testing.T) {
		for size, want := range map[platform.Size]string{0: "0", 100: "100", 4096: "4KiB", 3 << 19: "1536KiB", 1 << 30: "1GiB"} {
			if out, err := yaml.Marshal(size); err != nil || strings.TrimSpace(string(out)) != want {
				t.Errorf("%d: %q, %v", size, out, err)
			}
		}
	})
	t.Run("a variable named as YAML names a null is written as a name", func(t *testing.T) {
		out, err := yaml.Marshal(platform.EnvSet{{Name: "null"}})
		if err != nil || !strings.HasPrefix(string(out), `"null":`) {
			t.Errorf("%q, %v", out, err)
		}
	})
	t.Run("a file over the bound is refused", func(t *testing.T) {
		big := emuRich + strings.Repeat("#", 2<<20)
		if _, err := platform.ParseEmulation([]byte(big)); !errors.Is(err, platform.ErrTooLarge) {
			t.Errorf("err %v", err)
		}
	})
}
