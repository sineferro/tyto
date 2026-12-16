// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/roost"
)

// What a run holds a file to be, with its proposals applied, is what an applier writes of them.
func TestApplied(t *testing.T) {
	const base = "kind: Set\ncaptures:\n  - sanitized: a\n    states: [s1]\n  - sanitized: b\nkeyed:\n  x: 1\n"
	for _, c := range []struct {
		name string
		f    []Fragment
	}{
		{"entries added to a list", []Fragment{{At: "/captures", Value: List{Map{{"sanitized", "c"}}}}}},
		{"a key made with the mappings on its way", []Fragment{{At: "/new/deep/key", Value: "v"}}},
		{"a key beside others", []Fragment{{At: "/keyed/y", Value: Raw("2")}}},
		{"a value replaced", []Fragment{{At: "/keyed", Replace: true, Value: Map{{"z", "3"}}}}},
		{"a list replaced", []Fragment{{At: "/captures", Replace: true, Value: List{Map{{"sanitized", "d"}}}}}},
		{"entries added to a list of a list's entry", []Fragment{{At: "/captures/0/states", Value: List{"s2"}}}},
		{"a key of a list's entry", []Fragment{{At: "/captures/1/unit", Value: "u1"}}},
		{"a file made", []Fragment{{Create: true, Value: Map{{"kind", "Set"}, {"captures", List{}}}}}},
		{"one after another", []Fragment{{At: "/captures", Value: List{Map{{"sanitized", "c"}}}},
			{At: "/captures/2/states", Value: List{"s3"}}, {At: "/keyed/y", Value: Raw("2")}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var doc *yaml.Node
			if !c.f[0].Create {
				doc = &yaml.Node{}
				if err := yaml.Unmarshal([]byte(base), doc); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "set.yaml"), []byte(base), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var fs []authortest.Fragment
			for _, f := range c.f {
				doc = applied(doc, f)
				mode := ""
				switch {
				case f.Create:
					mode = "create"
				case f.Replace:
					mode = "replaces"
				}
				fs = append(fs, authortest.Fragment{File: "set.yaml", At: f.At, Mode: mode, YAML: string(Emit(f.Value))})
			}
			authortest.Apply(t, dir, fs)
			data, err := os.ReadFile(filepath.Join(dir, "set.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := doc.Decode(&got); err != nil {
				t.Fatal(err)
			}
			if err := yaml.Unmarshal(data, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the run holds %v, want %v as applied", got, want)
			}
		})
	}
}

// A file laid over a tree takes no more bytes than a proposal counts it at, so that one within the bound loads.
func TestLaidOverAsCounted(t *testing.T) {
	r, err := roost.Open(authortest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p := &proposer{o: &opened{roost: r}, docs: map[string]*yaml.Node{}}
	f := Fragment{File: "platforms/p/hardware.yaml", Create: true, Value: Map{{"kind", "Hardware"},
		{"signals", Map{{"a", Map{{"from", Raw("1")}}}, {"b", Map{{"from", Raw("2")}}}}},
		{"rows", List{Map{{"at", "x"}, {"source", "q:a"}}}}}}
	tree, err := p.treeFS("p", f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(tree, "hardware.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if counted := p.sized(f)[0]; len(data) == 0 || len(data) > counted {
		t.Errorf("the file laid over holds %d bytes, counted at %d:\n%s", len(data), counted, data)
	}
}
