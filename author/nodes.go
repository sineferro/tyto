// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"iter"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// nodeAt is the node at a JSON Pointer under n, a document or not, nil where there is none.
func nodeAt(n *yaml.Node, pointer string) *yaml.Node {
	if n != nil && n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		n = n.Content[0]
	}
	if pointer == "" || n == nil {
		return n
	}
	for _, seg := range strings.Split(pointer, "/")[1:] {
		seg = unescaped(seg)
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for k, v := range pairs(n) {
				if k.Value == seg {
					next = v
				}
			}
			n = next
		case yaml.SequenceNode:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(n.Content) {
				return nil
			}
			n = n.Content[i]
		default:
			return nil
		}
		if n == nil {
			return nil
		}
	}
	return n
}

// text is a scalar node's value, "" for none.
func text(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// escaped is s as one segment of a JSON Pointer.
func escaped(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }

// unescaped is a segment of a JSON Pointer as the key it names.
func unescaped(seg string) string { return strings.NewReplacer("~1", "/", "~0", "~").Replace(seg) }

// pairs are the keys and values of the mapping node n, in the order written.
func pairs(n *yaml.Node) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(k, v *yaml.Node) bool) {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !yield(n.Content[i], n.Content[i+1]) {
				return
			}
		}
	}
}

// applied is doc with f applied; doc is changed in place where it is there.
func applied(doc *yaml.Node, f Fragment) *yaml.Node {
	if f.Create || doc == nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		if f.Create {
			return nodeOf(f.Value)
		}
		doc = &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	cur := doc.Content[0]
	segs := strings.Split(f.At, "/")[1:]
	for i, seg := range segs {
		key := unescaped(seg)
		if n, err := strconv.Atoi(key); err == nil && cur.Kind == yaml.SequenceNode {
			// A gap's pointer names an entry of a list the file holds already.
			if n < 0 || n >= len(cur.Content) {
				break
			}
			if i < len(segs)-1 {
				cur = cur.Content[n]
				continue
			}
			cur.Content[n] = nodeOf(Map{{"v", f.Value}}).Content[0].Content[1]
			break
		}
		at := -1
		for j := 0; j+1 < len(cur.Content); j += 2 {
			if cur.Content[j].Value == key {
				at = j + 1
			}
		}
		if i < len(segs)-1 {
			if at < 0 || cur.Content[at].Kind != yaml.MappingNode && cur.Content[at].Kind != yaml.SequenceNode {
				next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				cur.Content, at = setKey(cur.Content, at, key, next)
			}
			cur = cur.Content[at]
			continue
		}
		v := nodeOf(Map{{key, f.Value}}).Content[0].Content[1]
		if _, adds := f.adds(); adds && at >= 0 && cur.Content[at].Kind == yaml.SequenceNode {
			cur.Content[at].Content = append(cur.Content[at].Content, v.Content...)
			break
		}
		cur.Content, _ = setKey(cur.Content, at, key, v)
	}
	return doc
}

// setKey puts v as the value at index at of a mapping's content, or adds key with v where at is none, and gives the
// content and v's index.
func setKey(content []*yaml.Node, at int, key string, v *yaml.Node) ([]*yaml.Node, int) {
	if at >= 0 {
		content[at] = v
		return content, at
	}
	return append(content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v), len(content) + 1
}

// nodeOf is the document of v as tyto writes it.
func nodeOf(v any) *yaml.Node {
	var doc yaml.Node
	if err := yaml.Unmarshal(Emit(v), &doc); err != nil || len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	return &doc
}

// clone is a copy of n that shares nothing with it.
func clone(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, x := range n.Content {
		c.Content[i] = clone(x)
	}
	c.Alias = clone(n.Alias)
	return &c
}
