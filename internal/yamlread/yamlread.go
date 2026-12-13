// SPDX-License-Identifier: BSD-3-Clause

package yamlread

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/atrest"
)

// The kinds of refusal.
var (
	ErrMissing      = errors.New("is missing")
	ErrRead         = errors.New("cannot be read")
	ErrNotRegular   = errors.New("is not a regular file")
	ErrBytes        = errors.New("is over the byte limit")
	ErrFiles        = errors.New("is a file over the file limit")
	ErrTotal        = errors.New("takes the files over their byte limit")
	ErrSyntax       = errors.New("is not YAML")
	ErrEmpty        = errors.New("holds no document")
	ErrDocuments    = errors.New("holds more than one document")
	ErrNodes        = errors.New("takes the nodes over their limit")
	ErrWidth        = errors.New("has a mapping or sequence too wide")
	ErrDepth        = errors.New("is nested too deep")
	ErrKeyWork      = errors.New("takes the wide mappings over their limit")
	ErrAnchor       = errors.New("has an anchor")
	ErrAlias        = errors.New("has an alias")
	ErrMerge        = errors.New("has a merge key")
	ErrTag          = errors.New("has a tag outside the core schema")
	ErrUnknownField = errors.New("has an unknown field")
	ErrType         = errors.New("has a value of the wrong type")
	ErrVersion      = errors.New("has an unknown version")
	ErrKind         = errors.New("is of another kind")
	ErrDuplicate    = errors.New("has a key twice")
)

// Limits bound one reader. Files, Total, Nodes and KeyWork are shared by everything it reads.
type Limits struct {
	Bytes, Files, Total int // bytes per file, files, bytes in all
	Nodes, Width, Depth int // nodes in all (each document node counts), entries in one mapping or sequence, nesting
	KeyWork             int // the squared widths of the mappings wider than smallMap, in all
}

// smallMap is the width under which a mapping's duplicate-key check is cheap enough to leave unbudgeted.
const smallMap = 256

// Reader reads within its limits; it is not safe for concurrent use.
type Reader struct {
	Limits
	files, bytes, nodes, keyWork int
}

// New returns a reader that has read nothing yet.
func New(l Limits) *Reader { return &Reader{Limits: l} }

// File reads name from fsys. It is checked to be a regular file before it is opened, so a FIFO or device does not
// block the open, and again once open, so one swapped in between is not read. A FIFO swapped in between the two
// checks still blocks the open: fs.FS cannot open without blocking. An fsys that cannot stat without opening is
// refused, since its stat would block where the check is meant to.
func (r *Reader) File(fsys fs.FS, name string) ([]byte, error) {
	sf, ok := fsys.(fs.StatFS)
	if !ok {
		return nil, ErrRead
	}
	fi, err := sf.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, ErrRead
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if r.files++; r.files > r.Files {
		return nil, ErrFiles
	}
	f, err := fsys.Open(name)
	if err != nil {
		return nil, ErrRead
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	data, err := readMost(f, r.Bytes)
	if err != nil {
		return nil, err
	}
	if r.bytes += len(data); r.bytes > r.Total {
		return nil, ErrTotal
	}
	return data, nil
}

// ReadFile reads the regular file at path, refusing one over most bytes without reading past them. It opens without
// blocking, so a FIFO is refused rather than waited on.
func ReadFile(path string, most int) ([]byte, error) {
	data, err := atrest.ReadFile(path, int64(most))
	switch {
	case errors.Is(err, atrest.ErrNotRegular):
		return nil, ErrNotRegular
	case errors.Is(err, atrest.ErrLimit):
		return nil, ErrBytes
	case err != nil:
		return nil, ErrRead
	}
	return data, nil
}

func readMost(f io.Reader, most int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, int64(most)+1))
	if err != nil {
		return nil, ErrRead
	}
	if len(data) > most {
		return nil, ErrBytes
	}
	return data, nil
}

// Parse reads exactly one document as a node tree within the limits.
func (r *Reader) Parse(data []byte) (*yaml.Node, error) {
	if len(data) > r.Bytes {
		return nil, ErrBytes
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, more yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, ErrEmpty
	} else if err != nil {
		return nil, ErrSyntax
	}
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, ErrDocuments
	}
	if err := r.Walk(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// Walk counts a tree against the limits and budgets, as Parse does; a tree built from parsed ones, such as a merge,
// is walked before it is decoded. The decoder compares each pair of a mapping's keys, spending an error on every
// equal pair, so a key twice is refused here and the squares of the wide mappings' widths share a budget. An alias
// is refused at once; an anchor, merge key or tag only once the rest of the tree is in bounds, so an alias is never
// reported as its anchor.
func (r *Reader) Walk(doc *yaml.Node) error {
	type at struct {
		n     *yaml.Node
		depth int
	}
	var later error
	for stack := []at{{doc, 0}}; len(stack) > 0; {
		n, depth := stack[len(stack)-1].n, stack[len(stack)-1].depth
		stack = stack[:len(stack)-1]
		if r.nodes++; r.nodes > r.Nodes {
			return ErrNodes
		}
		if depth > r.Depth {
			return ErrDepth
		}
		w := len(n.Content)
		if n.Kind == yaml.MappingNode {
			w /= 2
			if w > smallMap {
				r.keyWork += w * w
			}
		}
		if w > r.Width {
			return ErrWidth
		}
		if r.keyWork > r.KeyWork {
			return ErrKeyWork
		}
		if twice(n) {
			return ErrDuplicate
		}
		if n.Kind == yaml.AliasNode {
			return ErrAlias
		}
		if later == nil {
			later = strict(n)
		}
		for _, c := range n.Content {
			stack = append(stack, at{c, depth + 1})
		}
	}
	return later
}

// twice reports whether a mapping holds a key twice, compared as the decoder compares them.
func twice(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}
	type key struct {
		kind  yaml.Kind
		value string
	}
	seen := make(map[key]bool, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		k := key{n.Content[i].Kind, n.Content[i].Value}
		if seen[k] {
			return true
		}
		seen[k] = true
	}
	return false
}

// anyTwice reports whether a mapping anywhere in the tree holds a key twice.
func anyTwice(doc *yaml.Node) bool {
	for stack := []*yaml.Node{doc}; len(stack) > 0; {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if twice(n) {
			return true
		}
		stack = append(stack, n.Content...)
	}
	return false
}

// strict refuses an anchor, a merge key and a tag outside the core schema.
func strict(n *yaml.Node) error {
	if n.Anchor != "" {
		return ErrAnchor
	}
	switch n.ShortTag() {
	case "", "!!null", "!!bool", "!!int", "!!float", "!!str", "!!timestamp", "!!seq", "!!map":
		return nil
	case "!!merge":
		return ErrMerge
	}
	return ErrTag
}

// Merge applies a JSON Merge Patch to a node tree: a null removes a member, a mapping merges, anything else
// replaces. Keys match by their scalar text; a mapping merged wider than width is refused. The result shares the
// nodes it does not change with target and patch. A patch mapping that whole takes, at any depth, replaces its target
// instead of merging into it.
func Merge(target, patch *yaml.Node, width int, whole func(*yaml.Node) bool) (*yaml.Node, error) {
	if patch.Kind != yaml.MappingNode || whole(patch) {
		return patch, nil
	}
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if target != nil && target.Kind == yaml.MappingNode {
		cp := *target
		cp.Content = slices.Clone(target.Content)
		out = &cp
	}
	// The keys are indexed and the width bounded at each merge, so many patches merging into one mapping cost their
	// sizes, not their product.
	at := map[string]int{}
	for x := 0; x+1 < len(out.Content); x += 2 {
		if n := out.Content[x]; n.Kind == yaml.ScalarNode {
			at[n.Value] = x
		}
	}
	gone := false
	for i := 0; i+1 < len(patch.Content); i += 2 {
		k, v := patch.Content[i], patch.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			return nil, ErrType
		}
		j, ok := at[k.Value]
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			if ok {
				out.Content[j], gone = nil, true
				delete(at, k.Value)
			}
			continue
		}
		var old *yaml.Node
		if ok {
			old = out.Content[j+1]
		}
		merged, err := Merge(old, v, width, whole)
		if err != nil {
			return nil, err
		}
		if ok {
			out.Content[j+1] = merged
		} else {
			at[k.Value] = len(out.Content)
			out.Content = append(out.Content, k, merged)
		}
	}
	if gone {
		kept := out.Content[:0]
		for x := 0; x+1 < len(out.Content); x += 2 {
			if out.Content[x] != nil {
				kept = append(kept, out.Content[x], out.Content[x+1])
			}
		}
		out.Content = kept
	}
	if len(out.Content)/2 > width {
		return nil, ErrWidth
	}
	return out, nil
}

// Decode decodes doc into v, refusing a field v does not have. A key twice is refused before the decoder sees it.
// The decoder refuses unknown fields only when it reads text, so the tree is written out and read again, at about a
// kilobyte per node of the document: callers bound what they decode by its bytes and nodes.
func Decode(doc *yaml.Node, v any) error {
	if anyTwice(doc) {
		return ErrDuplicate
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return ErrType
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err = dec.Decode(v); err == nil {
		return nil
	}
	// The decoder says an unknown field only in its text; a second decode to tell them apart would double the cost.
	var te *yaml.TypeError
	unknown := func(e string) bool { return strings.Contains(e, " not found in type ") }
	if errors.As(err, &te) && slices.ContainsFunc(te.Errors, unknown) {
		return ErrUnknownField
	}
	return ErrType
}

// APIVersion is the one version every file of a roost, and tyto's own rule files and baselines, are written at.
const APIVersion = "tyto/v1"

// Header refuses a document that is not of kind at apiVersion.
func Header(doc *yaml.Node, apiVersion, kind string) error {
	var h struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
	}
	if anyTwice(doc) {
		return ErrDuplicate
	}
	if err := doc.Decode(&h); err != nil {
		return ErrType
	}
	if h.APIVersion != apiVersion {
		return ErrVersion
	}
	if h.Kind != kind {
		return ErrKind
	}
	return nil
}
