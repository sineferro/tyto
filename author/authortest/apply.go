// SPDX-License-Identifier: BSD-3-Clause

package authortest

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/redfish"
)

// Fragment is a proposal as an applier takes it: the file it goes in, the place, how ("at", "replaces" or "create"), and
// its YAML.
type Fragment struct{ File, At, Mode, YAML string }

// Apply writes fs into the roost at dir as an applier does: a value at a place no key holds yet, the mappings on the way
// made, whose list entries are added to a list there; one that replaces what is there; or a new file. Each file is read
// once and written once, at two spaces to a level, as tyto writes its files. A proposal of a key a file states already
// fails the test.
func Apply(tb testing.TB, dir string, fs []Fragment) {
	tb.Helper()
	docs := map[string]*yaml.Node{}
	var order []string
	for _, f := range fs {
		var v yaml.Node
		if err := yaml.Unmarshal([]byte(f.YAML), &v); err != nil {
			tb.Fatalf("a proposal for %s is no YAML: %v", f.File, err)
		}
		if len(v.Content) == 0 {
			continue
		}
		doc, read := docs[f.File]
		if !read {
			doc = &yaml.Node{}
			switch data, err := os.ReadFile(filepath.Join(dir, f.File)); {
			case f.Mode == "create" && err == nil:
				tb.Fatalf("a proposal creates %s, which is there", f.File)
			case f.Mode == "create":
			case err != nil:
				tb.Fatalf("a proposal goes in %s, which cannot be read: %v", f.File, err)
			default:
				if err := yaml.Unmarshal(data, doc); err != nil {
					tb.Fatal(err)
				}
			}
			docs[f.File] = doc
			order = append(order, f.File)
		}
		switch {
		case f.Mode == "create" && len(doc.Content) > 0:
			tb.Fatalf("a proposal creates %s, which another created", f.File)
		case f.Mode == "create":
			*doc = v
		default:
			Put(tb, doc.Content[0], f.At, v.Content[0], f.Mode == "replaces")
		}
	}
	for _, file := range order {
		out, err := Marshal(docs[file])
		if err != nil {
			tb.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o750); err != nil {
			tb.Fatal(err)
		}
		write(tb, filepath.Join(dir, file), out)
	}
}

// Marshal is doc as YAML at two spaces to a level.
func Marshal(doc *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(doc); err != nil {
		return nil, err
	}
	return b.Bytes(), e.Close()
}

// Put sets v at pointer under n, making the mappings on the way that are not there.
func Put(tb testing.TB, n *yaml.Node, pointer string, v *yaml.Node, replace bool) {
	tb.Helper()
	segs := strings.Split(pointer, "/")[1:]
	for i, seg := range segs {
		seg = redfish.Unescape(seg)
		last := i == len(segs)-1
		var next *yaml.Node
		switch n.Kind {
		case yaml.MappingNode:
			for j := 0; j+1 < len(n.Content); j += 2 {
				if n.Content[j].Value == seg {
					next = n.Content[j+1]
					if last && replace {
						n.Content[j+1] = v
						return
					}
				}
			}
			if next == nil {
				next = v
				if !last {
					next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				}
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: seg}, next)
				if last {
					return
				}
			}
		case yaml.SequenceNode:
			k, err := strconv.Atoi(seg)
			if err != nil || k >= len(n.Content) {
				tb.Fatalf("a proposal at %s, which names no entry", pointer)
			}
			next = n.Content[k]
		}
		if last {
			if next.Kind != yaml.SequenceNode || v.Kind != yaml.SequenceNode {
				tb.Fatalf("a proposal at %s, which the file states already", pointer)
			}
			next.Content = append(next.Content, v.Content...)
			return
		}
		n = next
	}
}
