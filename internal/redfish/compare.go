// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	"container/heap"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Tree is a JSON body as the comparison walk read it: Type is its top-level @odata.type, when a
// string.
type Tree struct {
	Type string
	root *node
}

// node is one value, kind being its JSON type as its token's first byte: { [ " 0 for an object, an
// array, a string and a number, t for a boolean, n for null. A string's text is decoded, a number's as
// written.
type node struct {
	kind    byte
	text    string
	members map[string]*node
	items   []*node
}

// Change is one difference between two trees: the JSON pointer where it applies, and its kind,
// value, presence, type or length. Was and Now are the texts that a value changed between, a string's decoded.
type Change struct{ Pointer, Kind, Was, Now string }

// errWalk is every failure of the walk, in words that quote nothing of the body.
var errWalk = errors.New("redfish: not one JSON value within the walk's bounds")

// Walk reads body for a comparison, holding at most most values and room bytes of pointers and
// value text together, with no pointer over MaxLink bytes escaped, nested no deeper than 64 levels,
// in valid UTF-8 and with nothing after it. A member given twice counts twice, and as given last.
func Walk(body []byte, most int, room int64) (*Tree, error) {
	w := comparing{dec: jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true)), most: most,
		room: room}
	root, err := w.value(0, 0)
	if err != nil {
		return nil, errWalk
	}
	if _, err := w.dec.ReadToken(); err != io.EOF {
		return nil, errWalk
	}
	t := &Tree{root: root}
	if typ := root.members["@odata.type"]; typ != nil && typ.kind == '"' {
		t.Type = typ.text
	}
	return t, nil
}

type comparing struct {
	dec  *jsontext.Decoder
	most int
	room int64
}

// value reads one value whose pointer is n bytes long, escaped, inside depth containers.
func (w *comparing) value(n int64, depth int) (*node, error) {
	tok, err := w.dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if w.most--; w.most < 0 || n > MaxLink {
		return nil, errWalk
	}
	v := &node{kind: byte(tok.Kind())}
	switch v.kind {
	case '{', '[':
		if depth++; depth > maxDepth {
			return nil, errWalk
		}
		if v.kind == '{' {
			err = w.object(v, n, depth)
		} else {
			err = w.array(v, n, depth)
		}
	case 'f', 't':
		v.kind, v.text = 't', tok.String()
	default:
		v.text = tok.String()
	}
	if w.room -= n + int64(len(v.text)); err != nil || w.room < 0 {
		return nil, errWalk
	}
	return v, nil
}

func (w *comparing) object(v *node, n int64, depth int) error {
	v.members = map[string]*node{}
	for w.dec.PeekKind() != '}' {
		name, err := w.dec.ReadToken()
		if err != nil {
			return err
		}
		key := name.String()
		inner, err := w.value(n+1+int64(len(key)+strings.Count(key, "~")+strings.Count(key, "/")), depth)
		if err != nil {
			return err
		}
		v.members[key] = inner
	}
	_, err := w.dec.ReadToken()
	return err
}

func (w *comparing) array(v *node, n int64, depth int) error {
	for i := 0; w.dec.PeekKind() != ']'; i++ {
		inner, err := w.value(n+1+int64(len(strconv.Itoa(i))), depth)
		if err != nil {
			return err
		}
		v.items = append(v.items, inner)
	}
	_, err := w.dec.ReadToken()
	return err
}

// Compare lists the changes from a to b, ordered by pointer as bytes: at most most of them, the first in
// that order, and whether there were more. It holds no more than most+1 as it goes, whatever the bodies hold.
func Compare(a, b *Tree, most int) ([]Change, bool) {
	k := kept{most: most}
	diff(a.root, b.root, nil, k.add)
	slices.SortFunc(k.held, byPointer)
	return k.held, k.capped
}

func byPointer(x, y Change) int { return strings.Compare(x.Pointer, y.Pointer) }

// kept is the first changes in pointer order of those found so far, at most most, as a heap whose root is
// the last of them.
type kept struct {
	most   int
	held   []Change
	capped bool
}

func (k *kept) add(c Change) {
	heap.Push(k, c)
	if len(k.held) > k.most {
		heap.Pop(k)
		k.capped = true
	}
}

func (k *kept) Len() int           { return len(k.held) }
func (k *kept) Less(i, j int) bool { return byPointer(k.held[i], k.held[j]) > 0 }
func (k *kept) Swap(i, j int)      { k.held[i], k.held[j] = k.held[j], k.held[i] }
func (k *kept) Push(c any)         { k.held = append(k.held, c.(Change)) }

func (k *kept) Pop() any {
	last := k.held[len(k.held)-1]
	k.held = k.held[:len(k.held)-1]
	return last
}

// diff gives keep the changes from a to b, which sit at path.
func diff(a, b *node, path []string, keep func(Change)) {
	add := func(kind string, path []string) { keep(Change{Pointer: Pointer(path...), Kind: kind}) }
	switch {
	case a.kind != b.kind:
		add("type", path)
	case a.kind == '{':
		for key, x := range a.members {
			if y, ok := b.members[key]; ok {
				diff(x, y, append(path, key), keep)
			} else {
				add("presence", append(path, key))
			}
		}
		for key := range b.members {
			if _, ok := a.members[key]; !ok {
				add("presence", append(path, key))
			}
		}
	case a.kind == '[':
		if len(a.items) != len(b.items) {
			add("length", path)
		}
		for i := range min(len(a.items), len(b.items)) {
			diff(a.items[i], b.items[i], append(path, strconv.Itoa(i)), keep)
		}
	case a.text != b.text:
		keep(Change{Pointer(path...), "value", a.text, b.text})
	}
}
