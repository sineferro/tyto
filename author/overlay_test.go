// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"io/fs"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/tyto/author/authortest"
)

// A file laid over a tree takes no more bytes than a proposal counts it at, so that one within the bound loads.
func TestLaidOverAsCounted(t *testing.T) {
	r, err := roostdir.Open(authortest.Empty(t))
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
