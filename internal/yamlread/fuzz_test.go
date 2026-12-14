// SPDX-License-Identifier: BSD-3-Clause

package yamlread_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// kinds are every error the reader returns.
var kinds = []error{yamlread.ErrMissing, yamlread.ErrRead, yamlread.ErrNotRegular, yamlread.ErrBytes, yamlread.ErrFiles,
	yamlread.ErrTotal, yamlread.ErrSyntax, yamlread.ErrEmpty, yamlread.ErrDocuments, yamlread.ErrNodes, yamlread.ErrWidth,
	yamlread.ErrDepth, yamlread.ErrKeyWork, yamlread.ErrAnchor, yamlread.ErrAlias, yamlread.ErrMerge, yamlread.ErrTag,
	yamlread.ErrUnknownField, yamlread.ErrType, yamlread.ErrVersion, yamlread.ErrKind,
	yamlread.ErrDuplicate}

// FuzzYAML holds the reader to its word: what it refuses, it refuses with one of its own errors, and what it takes
// keeps within every bound and carries no anchor, alias, merge key or custom tag.
func FuzzYAML(f *testing.F) {
	for _, seed := range []string{
		"a: 1", "[a, b]", "{a: 1, b: 2}", "[[a]]", wide(257), "a: 1\n---\nb: 2\n", "# c\n", "a: [", "a: &p x\nb: *p",
		"<<: {a: 1}", "'<<': 1", "a: !!str x", "a: !p x", "a: !!binary eA==",
		"apiVersion: v1\nkind: Thing\nname: x", "apiVersion: v1\nkind: Thing\nother: x", "apiVersion: v1\nkind: Thing\nname: [x]",
		"apiVersion: v2\nkind: Thing",
		"apiVersion: tyto/v1alpha1\nkind: Thing", "apiVersion: v1\nkind: Other", "a: 1\nb: 2\na: 3", "a: 1\n'a': 2",
		"x: [{k: 1, k: 2}]", strings.Repeat("a: 0\n", 300), wide(300),
	} {
		f.Add([]byte(seed))
	}
	limits := yamlread.Limits{Bytes: 8 << 10, Files: 1, Total: 8 << 10, Nodes: 2048, Width: 300, Depth: 8, KeyWork: 300 * 300}
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := yamlread.New(limits).Parse(data)
		if err != nil {
			if !slices.Contains(kinds, err) {
				t.Fatalf("Parse: %v is none of the reader's errors", err)
			}
			return
		}
		var nodes, keyWork int
		var walk func(n *yaml.Node, depth int)
		walk = func(n *yaml.Node, depth int) {
			nodes++
			w := len(n.Content)
			if n.Kind == yaml.MappingNode {
				w /= 2
				if w > 256 {
					keyWork += w * w
				}
				keys := map[[2]string]bool{}
				for i := 0; i < len(n.Content); i += 2 {
					k := n.Content[i]
					if k.ShortTag() == "!!merge" {
						t.Fatal("Parse took a merge key")
					}
					if id := [2]string{fmt.Sprint(k.Kind), k.Value}; keys[id] {
						t.Fatal("Parse took a key twice")
					} else {
						keys[id] = true
					}
				}
			}
			if depth > limits.Depth || w > limits.Width || n.Anchor != "" || n.Kind == yaml.AliasNode {
				t.Fatalf("Parse took a node at depth %d, width %d, anchor %t, kind %v", depth, w, n.Anchor != "", n.Kind)
			}
			if !slices.Contains([]string{"!!null", "!!bool", "!!int", "!!float", "!!str", "!!timestamp", "!!seq", "!!map", ""},
				n.ShortTag()) {
				t.Fatalf("Parse took the tag %q", n.ShortTag())
			}
			for _, c := range n.Content {
				walk(c, depth+1)
			}
		}
		walk(doc, 0)
		if nodes > limits.Nodes || keyWork > limits.KeyWork {
			t.Fatalf("Parse took %d nodes and %d key work", nodes, keyWork)
		}
		if err := yamlread.New(limits).Walk(doc); err != nil {
			t.Fatalf("Walk refused what Parse took: %v", err)
		}
		for _, mk := range []func() any{func() any { return new(thing) }, func() any { return new(map[string]any) },
			func() any { return new([]string) }} {
			v, w := mk(), mk()
			err := yamlread.Decode(doc, v)
			if err != nil && err != yamlread.ErrUnknownField && err != yamlread.ErrType {
				t.Fatalf("Decode: %v is none of its errors", err)
			}
			text := yamlread.DecodeText(data, w)
			if text != err || err == nil && fmt.Sprint(v) != fmt.Sprint(w) {
				t.Fatalf("DecodeText = %v and %v, Decode = %v and %v", text, w, err, v)
			}
		}
		if err := yamlread.Header(doc, "v1", "Thing"); err != nil && err != yamlread.ErrVersion &&
			err != yamlread.ErrKind && err != yamlread.ErrType {
			t.Fatalf("Header: %v is none of its errors", err)
		}
	})
}

// FuzzMost holds the count Parse refuses a text by before parsing it to never fall short of the nodes the parser
// builds of it, every document's counted, whatever the text: a count short of them would let a tree past the bound be
// built after all.
func FuzzMost(f *testing.F) {
	for _, seed := range []string{
		"a", "a: 1", "[a, b]", "{a, b}", "{a: 1, b}", "- a\n- - b", "? a\n: b", "{? a}", "[a: b, c]", "[*a:b]", "[&a :b]",
		"[!t:x]", `{"a":1}`, "['a':b]", "[[a]:b]", "[a?b]", "a:b", "x: http://h:1/p", "- -1", "---\na\n---\nb", "a\n...\nb",
		"\xef\xbb\xbf---\na", "a: |\n  b: c\n  - d", "a: &x [1]\nb: *x", "{a: [1, {b: c}], d: }", "- !\n- b", "!", "{0}",
		"%YAML 1.2\n---\na", "a\r...\rb", "[ :b]", "{ :b}", "[a, :b]", "[a:]", "{a:}", "[a:,b]", "{a:,b}",
	} {
		f.Add([]byte(seed))
	}
	for _, br := range []string{"\u0085", "\u2028", "\u2029"} {
		for _, seed := range []string{"-%s-%s- a", "a:%sb:%sc: d", "a%s---%sb", "x:%s- a%s- b"} {
			f.Add([]byte(strings.ReplaceAll(seed, "%s", br)))
		}
	}
	list := []byte("- a\n- b\n- \u0085c\n- {d: e}\n")
	little, big := []byte{0xff, 0xfe}, []byte{0xfe, 0xff}
	for _, u := range utf16.Encode([]rune(string(list))) {
		little, big = append(little, byte(u), byte(u>>8)), append(big, byte(u>>8), byte(u))
	}
	f.Add(little)
	f.Add(big)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		built := 0
		var count func(n *yaml.Node)
		count = func(n *yaml.Node) {
			built++
			for _, c := range n.Content {
				count(c)
			}
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var doc yaml.Node
			if dec.Decode(&doc) != nil {
				break
			}
			count(&doc)
		}
		if most := yamlread.Most(data); most < built {
			t.Fatalf("counted %d nodes of %q, and the parser built %d", most, data, built)
		}
	})
}
