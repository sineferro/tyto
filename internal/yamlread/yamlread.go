// SPDX-License-Identifier: BSD-3-Clause

package yamlread

import (
	"bytes"
	"encoding"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/atrest"
)

// The kinds of refusal.
var (
	ErrMissing      = errors.New("is missing")
	ErrEntries      = errors.New("holds more entries than allowed")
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

// NodesLeft is how many nodes the reader may still count.
func (r *Reader) NodesLeft() int { return r.Nodes - r.nodes }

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

// Parse reads exactly one document as a node tree within the limits. A text whose structure alone could hold more nodes
// than the reader has left of its limit is refused before the parser builds any: the parser has no way to stop partway,
// and a tree built only to be refused costs hundreds of bytes a node.
func (r *Reader) Parse(data []byte) (*yaml.Node, error) {
	if len(data) > r.Bytes {
		return nil, ErrBytes
	}
	if most(data) > r.Nodes-r.nodes {
		return nil, ErrNodes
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

// ends are the bytes after which a token may start.
var ends = func() (t [256]bool) {
	for _, c := range []byte(" \t\r\n,[]{}?:\"'") {
		t[c] = true
	}
	return t
}()

// Work is the key work of a mapping of width entries, as a reader tallies it.
func Work(width int) int {
	if width > smallMap {
		return width * width
	}
	return 0
}

// Most is the most nodes data may parse to, as a reader counts them before it parses.
func Most(data []byte) int { return most(data) }

// most is at least the nodes the parser builds of data, every document's counted. A node other than a document and its
// root follows a byte that introduces it: a key and its value follow a ':', a '?', a '{' or a ',' (two, for a key
// whose value is left empty); an entry a '-' or a '['. A second document starts at '---' or after '...' at the start of
// a line, with its root. Each byte is taken as such wherever it stands, in a scalar or a comment too, which only counts
// more, except where the parser cannot take it so: a ':' inside a plain scalar, followed by no blank and not at the
// start of a token, and a '-' followed by no blank. A token may also start after the first character of a line: while
// its buffer starts with a byte order mark, the parser skips a line's first character, whatever it is. A text in UTF-16
// is counted by its characters, as the parser reads it.
func most(data []byte) int {
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		data = narrowed(data)
	}
	blank := func(i int) bool { return i >= len(data) || data[i] == ' ' || data[i] == '\t' || breakAt(data, i) }
	lineStart := func(i int) bool { return i == 0 || breakBefore(data, i) || data[i-1] == 0xbf }
	starts := func(lead, i int) bool {
		return lead == i || data[lead] == '*' || data[lead] == '&' || data[lead] == '!'
	}
	n, lead, skipped, second := 2, 0, 0, -1
	for i, c := range data {
		// lead is where the token holding i starts: a ':' in a plain scalar does not start one, but one after an alias,
		// an anchor or a tag may. skipped is where it starts if the parser skipped the line's first character.
		if i > 0 && (ends[data[i-1]] || breakBefore(data, i)) {
			lead, skipped = i, i
		}
		if i == second {
			skipped = i
		}
		if i == 0 || breakBefore(data, i) || i == len(bom) && bytes.HasPrefix(data, bom) {
			_, w := utf8.DecodeRune(data[i:])
			second = i + w
		}
		switch c {
		case ':':
			if blank(i+1) || starts(lead, i) || starts(skipped, i) {
				n += 2
			}
		case ',', '{', '?':
			n += 2
		case '[':
			n++
		case '-':
			if blank(i + 1) {
				n++
			}
			if lineStart(i) && bytes.HasPrefix(data[i:], []byte("---")) {
				n += 2
			}
		case '.':
			if lineStart(i) && bytes.HasPrefix(data[i:], []byte("...")) {
				n += 2
			}
		}
	}
	return n
}

// bom is a byte order mark in UTF-8.
var bom = []byte("\ufeff")

// The breaks the parser takes beside CR and LF: NEL, LS and PS.
var nel, ls, ps = []byte("\u0085"), []byte("\u2028"), []byte("\u2029")

// breakAt says whether a line break starts at i.
func breakAt(data []byte, i int) bool {
	if i >= len(data) {
		return false
	}
	if c := data[i]; c == '\n' || c == '\r' {
		return true
	}
	rest := data[i:]
	return bytes.HasPrefix(rest, nel) || bytes.HasPrefix(rest, ls) || bytes.HasPrefix(rest, ps)
}

// breakBefore says whether a line break ends just before i.
func breakBefore(data []byte, i int) bool {
	head := data[:i]
	return i > 0 && (head[i-1] == '\n' || head[i-1] == '\r') || bytes.HasSuffix(head, nel) || bytes.HasSuffix(head, ls) ||
		bytes.HasSuffix(head, ps)
}

// narrowed is a text in UTF-16, after its byte order mark, a byte for each of its characters: the unit where it is
// ASCII, a line feed where it is a break, and a byte that introduces no node where it is anything else. A low surrogate
// is dropped, so a pair makes one byte; the parser refuses one that follows no high surrogate.
func narrowed(data []byte) []byte {
	big := data[0] == 0xfe
	out := make([]byte, 0, len(data)/2)
	for i := 2; i+1 < len(data); i += 2 {
		u := uint16(data[i]) | uint16(data[i+1])<<8
		if big {
			u = uint16(data[i])<<8 | uint16(data[i+1])
		}
		switch {
		case u == 0x85 || u == 0x2028 || u == 0x2029:
			out = append(out, '\n')
		case u < 0x80:
			out = append(out, byte(u))
		case u >= 0xdc00 && u <= 0xdfff:
		default:
			out = append(out, 'x')
		}
	}
	return out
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
		if err := r.Count(n.Kind, len(n.Content), depth); err != nil {
			return err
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

// Count counts one node against the limits and budgets, of kind, holding held nodes, at depth, as Walk counts each.
func (r *Reader) Count(kind yaml.Kind, held, depth int) error {
	if r.nodes++; r.nodes > r.Nodes {
		return ErrNodes
	}
	if depth > r.Depth {
		return ErrDepth
	}
	if kind == yaml.MappingNode {
		held /= 2
		r.keyWork += Work(held)
	}
	if held > r.Width {
		return ErrWidth
	}
	if r.keyWork > r.KeyWork {
		return ErrKeyWork
	}
	return nil
}

// Pairs are the keys and values of the mapping node n, in the order written.
func Pairs(n *yaml.Node) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(k, v *yaml.Node) bool) {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !yield(n.Content[i], n.Content[i+1]) {
				return
			}
		}
	}
}

// Below is the value at the keys, each in the mapping that the one before it holds, or nil. n may be a document, whose
// one value is read, or nil.
func Below(n *yaml.Node, keys ...string) *yaml.Node {
	if n != nil && n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	for _, key := range keys {
		if n == nil {
			return nil
		}
		var v *yaml.Node
		for k, held := range Pairs(n) {
			if k.Value == key {
				v = held
			}
		}
		n = v
	}
	return n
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

// Decode decodes doc, a tree with no text of its own such as a merge, into v, refusing a field v does not have. A key
// twice is refused before the decoder sees it. The decoder refuses unknown fields only when it reads text, so the tree
// is written out and read again, at about two kilobytes a node: callers bound what they decode by its bytes and nodes. A
// value left empty is written out as the null it reads as, not as the empty string the writer would make of it, so that
// a tree means here what its text means to DecodeText.
func Decode(doc *yaml.Node, v any) error {
	if anyTwice(doc) {
		return ErrDuplicate
	}
	data, err := yaml.Marshal(nulled(doc))
	if err != nil {
		return ErrType
	}
	return decodeText(data, v)
}

// nulled is doc with each null left empty written as null, copied where it holds one: the writer writes an empty null
// in a flow mapping as the empty string.
func nulled(doc *yaml.Node) *yaml.Node {
	empty := func(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Value == "" && n.ShortTag() == "!!null" }
	var holds func(n *yaml.Node) bool
	holds = func(n *yaml.Node) bool { return empty(n) || slices.ContainsFunc(n.Content, holds) }
	if !holds(doc) {
		return doc
	}
	var copied func(n *yaml.Node) *yaml.Node
	copied = func(n *yaml.Node) *yaml.Node {
		out := *n
		if empty(n) {
			out.Value = "null"
		}
		out.Content = make([]*yaml.Node, len(n.Content))
		for i, c := range n.Content {
			out.Content[i] = copied(c)
		}
		return &out
	}
	return copied(doc)
}

// DecodeText decodes data into v, refusing a field v does not have, as Decode does a tree but from the text itself, at a
// few hundred bytes a node. data must be text Parse has read, which bounds it and refuses a key twice.
func DecodeText(data []byte, v any) error {
	return decodeText(data, v)
}

// decodeText decodes one document of text into v, refusing a field v does not have.
func decodeText(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	err := dec.Decode(v)
	// A root left empty is written out as no document at all, which decodes as nothing, as the null it is.
	if err == nil || errors.Is(err, io.EOF) {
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

var whole = regexp.MustCompile(`^(0|[1-9][0-9]*|0x[0-9a-fA-F]+)$`)

// Whole is the whole number from zero up that n writes, in decimal digits with no zero before them or as 0x and hexadecimal
// digits, and the greatest int for one past that. The other forms that YAML has are none, as some of them are another number to
// a reader: 010 is 8.
func Whole(n *yaml.Node) (int, bool) {
	if !whole.MatchString(n.Value) {
		return 0, false
	}
	i, err := strconv.ParseInt(n.Value, 0, strconv.IntSize)
	if err != nil {
		return math.MaxInt, true
	}
	return int(i), true
}

// ErrNumber is a number that Whole reads as none.
var ErrNumber = errors.New("a number that is neither decimal digits nor 0x and hexadecimal digits")

var (
	selfRead     = reflect.TypeFor[yaml.Unmarshaler]()
	textRead     = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType = reflect.TypeFor[time.Duration]()
)

// Numbers refuses a node n at at, which a t is to be read from, with ErrNumber and the place, where a number that t holds as a
// whole number is not written as Whole has it, after a minus sign where the type is one of the smaller signed ones, as only
// those hold what may be below zero. A t of a single value that reads its node itself is held to that for a number of any
// kind; one of many values reads them as it will, and is left. A fraction's type and a duration are left, and so is
// what is read from a text. A place is of t's keys and of indexes: a key of a map is the file's
// own, and is left out. n may be a document, whose one value is read.
func Numbers(t reflect.Type, n *yaml.Node, at string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	self := reflect.PointerTo(t).Implements(selfRead)
	switch {
	case reflect.PointerTo(t).Implements(textRead), t == durationType:
		return nil
	case self && (t.Kind() == reflect.Struct || t.Kind() == reflect.Slice || t.Kind() == reflect.Map):
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		own, digits := self, *n
		switch t.Kind() {
		case reflect.Int8, reflect.Int16, reflect.Int32:
			digits.Value = strings.TrimPrefix(n.Value, "-")
			fallthrough
		case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			own = true
		}
		if _, ok := Whole(&digits); own && !ok && (n.ShortTag() == "!!int" || n.ShortTag() == "!!float") {
			return fmt.Errorf("%s: %w", at, ErrNumber)
		}
		return nil
	}
	var err error
	Parts(t, n, at, func(t reflect.Type, n *yaml.Node, at string) bool {
		err = Numbers(t, n, at)
		return err == nil
	})
	return err
}

// Parts gives f each node right below n, which a t is to be read from, with the type it is read as and its place under at,
// until f says false: a list's items, a map's values, and what a struct has a field for, the fields inline in it as n itself.
// It says whether n is what holds such parts of a t.
func Parts(t reflect.Type, n *yaml.Node, at string, f func(t reflect.Type, n *yaml.Node, at string) bool) bool {
	switch {
	case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode:
		for i, c := range n.Content {
			if !f(t.Elem(), c, at+"/"+strconv.Itoa(i)) {
				return true
			}
		}
	case t.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
		for _, v := range Pairs(n) {
			if !f(t.Elem(), v, at) {
				return true
			}
		}
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		for i := range t.NumField() {
			field := t.Field(i)
			key, options, _ := strings.Cut(field.Tag.Get("yaml"), ",")
			v, place := n, at
			if options != "inline" {
				v, place = Below(n, key), at+"/"+key
			}
			if v != nil && !f(field.Type, v, place) {
				return true
			}
		}
	default:
		return false
	}
	return true
}

// APIVersion is the one version every file of a roost, and the built-in rule files and baselines, are written at.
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

// maxDotfiles is the most dotfiles a listing reads past, beyond the entries it takes.
const maxDotfiles = 4096

// Entries is every entry of the directory d but its dotfiles, in no order, and at most most of them. More of them is
// ErrEntries, as is a directory too full of dotfiles to read through; a d that does not list is ErrRead.
func Entries(d fs.File, most int) ([]fs.DirEntry, error) {
	rd, ok := d.(fs.ReadDirFile)
	if !ok {
		return nil, ErrRead
	}
	var out []fs.DirEntry
	for read := 0; ; {
		es, err := rd.ReadDir(256)
		read += len(es)
		for _, e := range es {
			if !strings.HasPrefix(e.Name(), ".") {
				out = append(out, e)
			}
		}
		switch {
		case err != nil && !errors.Is(err, io.EOF):
			return nil, ErrRead
		case len(out) > most || read > most+maxDotfiles:
			return nil, ErrEntries
		case err != nil:
			return out, nil
		}
	}
}
