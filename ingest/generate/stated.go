// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

// Stated row errors. Each one Generate returns wraps one of these and names a row by its index, never its text, or
// names the rows together where they pass a bound only together.
var (
	ErrRow      = errors.New("is not in the row grammar")
	ErrUnplaced = errors.New("matches no captured place")
	ErrConflict = errors.New("binds a place another stated row binds")
	ErrQuantity = errors.New("names a quantity apart from its places")
	ErrReported = errors.New("binds a firmware slot at a place another controller answers")
	ErrTooLarge = errors.New("is over the bound")
	ErrWord     = errors.New("holds a captured word the machine has no word for")
)

// The bounds of stated rows: the rows, the bytes of a row's place and of its source, the holes in a row, the bytes
// a body keeps for them, the places rows bind in all, and the paths and pointers tried against their templates.
const maxRows, maxRowText, maxHoles, maxBodyBytes = 1 << 15, 1 << 10, 8, 16 << 20

var maxPlaces, maxTries = 1 << 16, 1 << 24

// literalIndex tries a row of a literal path at that path alone, and one of a literal pointer at that pointer alone. A
// test turns it off to hold the index to the try at every place.
var literalIndex = true

// segment is one segment of a template: literal text, a hole that binds the text between pre and post, or a
// selector that binds the index of the array member whose string member prop equals value. A pointer's literal
// text and prop are as the pointer escapes them; value is the string itself.
type segment struct {
	pre, hole, post string
	prop, value     string
	selector        bool
}

// template is a stated row parsed: its place's path and pointer, its source as literal text and holes in turn, and
// its transform and form, none where the row states none.
type template struct {
	path, pointer []segment
	source        []segment
	transform     Transform
	form          Form
}

// parse reads a stated row as a template, or says why it cannot.
func parse(r platform.StatedRow) (template, error) {
	if len(r.At) > maxRowText || len(r.Source) > maxRowText {
		return template{}, ErrTooLarge
	}
	t := template{transform: Transform(r.Transform), form: Form(r.Form)}
	if !r.Stated || t.transform != "" && t.transform != Floor {
		return template{}, ErrRow
	}
	switch t.form {
	case "", AsCaptured, Shortest, IntString:
	default:
		return template{}, ErrRow
	}
	path, pointer, ok := strings.Cut(r.At, "#")
	if !ok || !strings.HasPrefix(path, "/") || !strings.HasPrefix(pointer, "/") {
		return template{}, ErrRow
	}
	holes := map[string]bool{}
	var err error
	if t.path, err = segments(strings.Split(path[1:], "/"), false, holes); err != nil {
		return template{}, err
	}
	if t.pointer, err = segments(splitPointer(pointer[1:]), true, holes); err != nil {
		return template{}, err
	}
	n := 0
	for _, s := range slices.Concat(t.path, t.pointer) {
		if s.hole != "" {
			n++
		}
	}
	if n > maxHoles {
		return template{}, ErrTooLarge
	}
	prefix := ""
	for _, p := range []string{quantityPrefix, partPrefix} {
		if strings.HasPrefix(r.Source, p) {
			prefix = p
		}
	}
	rest := strings.TrimPrefix(r.Source, prefix)
	if rest == "" || prefix == "" && !keyStart.MatchString(rest) {
		return template{}, ErrRow
	}
	t.source = append(t.source, segment{pre: prefix})
	for rest != "" {
		i := strings.IndexAny(rest, "{}")
		if i < 0 {
			t.source = append(t.source, segment{pre: rest})
			break
		}
		j := strings.IndexByte(rest, '}')
		if rest[i] != '{' || j < i || !holes[rest[i+1:j]] {
			return template{}, ErrRow
		}
		t.source = append(t.source, segment{pre: rest[:i]}, segment{hole: rest[i+1 : j]})
		rest = rest[j+1:]
	}
	return t, nil
}

// Source is what a row shows: a machine key, or "c:<component>" for a component's presence, which is no machine
// key. A stated row's source names a quantity, "q:<name>", a component's presence, or another key of the machine's
// state, "<owner>.<name>": a region or a setting.
type Source string

const partPrefix = "c:"

var quantityPrefix = machine.Quantity("").String()

var keyStart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*\.`)

func sourceOf(k machine.Key) Source { return Source(k) }

// Part is the component whose presence the source shows.
func (s Source) Part() (string, bool) { return strings.CutPrefix(string(s), partPrefix) }

// Key is the machine key the source names, and whether it names one.
func (s Source) Key() (machine.Key, bool) {
	k, err := machine.ParseKey(string(s))
	return k, err == nil
}

// source reads the text a stated row's source expands to: a presence, or a machine key within the characters a
// source's names may hold.
func source(text string) (Source, bool) {
	if part, ok := strings.CutPrefix(text, partPrefix); ok {
		return Source(text), platform.IsName(part)
	}
	k, ok := Source(text).Key()
	return Source(text), ok && (k.Class() == machine.QuantityKey || sourceText(text))
}

// splitPointer cuts a pointer template at each slash outside a selector's quoted value. A quote left open leaves
// a segment no selector reads.
func splitPointer(s string) []string {
	var out []string
	from, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			quoted = !quoted
		case s[i] == '/' && !quoted:
			out, from = append(out, s[from:i]), i+1
		}
	}
	return append(out, s[from:])
}

// segments reads the segments of a path or a pointer, naming their holes in holes. Only a pointer takes a selector.
func segments(parts []string, pointer bool, holes map[string]bool) ([]segment, error) {
	var out []segment
	for _, part := range parts {
		seg, ok := parseSegment(part, pointer)
		if !ok {
			return nil, ErrRow
		}
		if seg.hole != "" {
			holes[seg.hole] = true
		}
		out = append(out, seg)
	}
	return out, nil
}

func parseSegment(s string, pointer bool) (segment, bool) {
	if name, sel, ok := strings.Cut(s, `="`); ok && pointer {
		name, prop, ok := strings.Cut(strings.TrimPrefix(name, "{"), ":")
		value, closed := strings.CutSuffix(sel, `"}`)
		if !strings.HasPrefix(s, "{") || !ok || !closed || !holeName(name) || prop == "" ||
			strings.ContainsAny(prop, `"={}`) || strings.Contains(value, `"`) {
			return segment{}, false
		}
		return segment{hole: name, prop: prop, value: value, selector: true}, true
	}
	open, shut := strings.Count(s, "{"), strings.Count(s, "}")
	if open == 0 && shut == 0 && !strings.Contains(s, `"`) {
		return segment{pre: s}, true
	}
	i, j := strings.IndexByte(s, '{'), strings.IndexByte(s, '}')
	if open != 1 || shut != 1 || j < i || !holeName(s[i+1:j]) || strings.Contains(s, `"`) {
		return segment{}, false
	}
	return segment{pre: s[:i], hole: s[i+1 : j], post: s[j+1:]}, true
}

// holeName says whether s names a hole: a lower-case letter, then up to 15 lower-case letters or digits.
func holeName(s string) bool {
	if s == "" || len(s) > 16 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	return strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
}

// sourceText says whether a hole may write s into a source: a name's characters only.
func sourceText(s string) bool {
	return strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") == ""
}

// match binds the segments of a template to those of a path or pointer, in bound, or says they do not match. A
// pointer's holes bind its text unescaped; sibling, for a pointer, reads a string member of the container a
// selector looks into.
func match(ts []segment, ps []string, bound map[string]string, sibling func(at int, prop string) (string, bool)) bool {
	if len(ts) != len(ps) {
		return false
	}
	for i, t := range ts {
		p := ps[i]
		var text string
		switch {
		case t.selector:
			if strings.Trim(p, "0123456789") != "" || p == "" {
				return false
			}
			if v, ok := sibling(i, t.prop); !ok || v != t.value {
				return false
			}
			text = p
		case t.hole == "":
			if p != t.pre {
				return false
			}
			continue
		default:
			if len(p) <= len(t.pre)+len(t.post) || !strings.HasPrefix(p, t.pre) || !strings.HasSuffix(p, t.post) {
				return false
			}
			text = p[len(t.pre) : len(p)-len(t.post)]
			if sibling != nil {
				text = redfish.Unescape(text)
			}
		}
		if was, ok := bound[t.hole]; ok && was != text {
			return false
		}
		bound[t.hole] = text
	}
	return true
}

// scalar is one scalar of a body as a stated row reads it: its pointer's segments, and a string's text.
type scalar struct {
	pointer string
	segs    []string
	text    string // a string's text, or any other literal as written
	str     bool
	kind    byte
}

// Pointers are the pointers of the scalars of body a stated row may bind, as Generate reads them: none of a body it binds
// nothing in, or reads past its bounds.
func Pointers(body []byte) []string {
	list, _, _ := readBody(body)
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.pointer
	}
	return out
}

// errShape is a body that is not JSON: it binds nothing.
var errShape = errors.New("not JSON")

// readBody is the scalars of body below its top. A body that is not JSON holds none; one over its bounds is
// ErrTooLarge.
func readBody(body []byte) ([]scalar, map[string]scalar, error) {
	var list []scalar
	byPointer := map[string]scalar{}
	kept := 0
	err := redfish.VisitScalars(body, maxScalars, func(p []byte, kind byte, at redfish.Span) error {
		if len(p) == 0 {
			return nil
		}
		if kept += 2*len(p) + at.End - at.Start; kept > maxBodyBytes {
			return ErrTooLarge
		}
		s := scalar{pointer: string(p), segs: strings.Split(string(p[1:]), "/"), kind: kind,
			text: string(body[at.Start:at.End])}
		if kind == '"' {
			u, err := jsontext.AppendUnquote(nil, body[at.Start:at.End])
			if err != nil {
				return errShape
			}
			s.text, s.str = string(u), true
		}
		list = append(list, s)
		byPointer[s.pointer] = s
		return nil
	})
	switch {
	case errors.Is(err, ErrTooLarge) || errors.Is(err, redfish.ErrTooMany):
		return nil, nil, ErrTooLarge
	case err != nil:
		return nil, nil, nil
	}
	return list, byPointer, nil
}

// indexed is a stated row refused, by its index among the rows expanded.
type indexed struct {
	index int
	err   error
}

func rowErr(i int, err error) error { return &indexed{i, err} }

func (e *indexed) Error() string { return fmt.Sprintf("generate: stated row %d %v", e.index, e.err) }

func (e *indexed) Unwrap() error { return e.err }

// StatedError is a stated row of a platform's set refused: the set by its id, and the row by its index among the set's.
type StatedError struct {
	Set string
	Row int
	Err error
}

func (e *StatedError) Error() string {
	return fmt.Sprintf("generate: stated row %d of %s %v", e.Row, e.Set, e.Err)
}

func (e *StatedError) Unwrap() error { return e.Err }

// The bounds stated rows pass only together, each ErrTooLarge too: the rows, the paths and pointers tried against them,
// and the places they bind.
var (
	ErrManyRows   = errors.New("the stated rows are more than the bound")
	ErrManyTries  = errors.New("the stated rows are tried at more paths and pointers than the bound")
	ErrManyPlaces = errors.New("the stated rows bind more places than the bound")
)

// rowsOver is the stated rows over a bound they pass only together.
type rowsOver struct{ bound error }

func (r rowsOver) Error() string { return "generate: " + r.bound.Error() }

func (r rowsOver) Unwrap() []error { return []error{r.bound, ErrTooLarge} }

// statedRow is a row a stated row made, the stated row's index, the literal captured at its place, and whether the
// row marks its name shared.
type statedRow struct {
	Row
	index  int
	lit    literal
	shared bool
}

// expand matches each stated row against the captured places of rs, scalars all, and gives the rows they make by
// place. A row's form is empty where the stated row states none.
func expand(rs []Resource, rows []platform.StatedRow) (map[string]statedRow, error) {
	if len(rows) > rowBound() {
		return nil, rowsOver{ErrManyRows}
	}
	out, _, err := walk(rs, rows, false)
	return out, err
}

// Literal says whether r binds one place: its path and its pointer hold no hole and no selector.
func Literal(r platform.StatedRow) bool {
	t, err := parse(r)
	return err == nil && t.literal()
}

func (t template) literal() bool {
	_, path := literalOf(t.path)
	_, pointer := literalOf(t.pointer)
	return path && pointer
}

// Room is how many more rows of one literal place each rows leave room for as a binding reads them over rs: the least
// of the rows left, the tries, two to such a row, and the places, one to it, that the rows of a pattern leave. A row
// that does not parse is left out, as the platform's loader refuses it first.
func Room(rs []Resource, rows []platform.StatedRow) int {
	var holed []platform.StatedRow
	literal := 0
	for _, r := range rows {
		switch t, err := parse(r); {
		case err != nil:
		case t.literal():
			literal++
		default:
			holed = append(holed, r)
		}
	}
	out, tries, err := walk(rs, holed, true)
	if err != nil {
		return 0
	}
	return min(RowsLeft(rows), (maxTries-tries)/2-literal, maxPlaces-len(out)-literal)
}

// Bound are the places rows, each a set's stated row, bind over rs, as a binding reads them, by the id a quantity at
// each has; a row that does not read, or binds a place another binds or none, binds none, and rows past the tries or
// places a binding reads within bind none at all.
func Bound(rs []Resource, rows []platform.StatedRow) map[string]bool {
	var ok []platform.StatedRow
	for _, r := range rows {
		r.Stated = true
		if _, err := parse(r); err == nil {
			ok = append(ok, r)
		}
	}
	out, _, _ := walk(rs, ok, true) // past a bound, walk binds none
	places := map[string]bool{}
	for at := range out {
		places[at] = true
	}
	return places
}

// walk is expand of rows, with the tries it took. Lax counts what the rows try and bind, leaving a row out where it
// binds a place another binds or none, or makes no row there.
func walk(rs []Resource, rows []platform.StatedRow, lax bool) (map[string]statedRow, int, error) {
	if len(rows) == 0 {
		return nil, 0, nil
	}
	over := rowsOver{ErrManyTries}
	ts := make([]template, len(rows))
	for i, r := range rows {
		t, err := parse(r)
		if err != nil {
			return nil, 0, rowErr(i, err)
		}
		ts[i] = t
	}
	// A template whose path is literal is tried at that path alone, and one whose pointer is literal at that pointer
	// alone, so that a row of one place costs a try however many places the capture holds.
	byLiteral, holed := map[string][]int{}, []int(nil)
	for i, t := range ts {
		if at, ok := literalOf(t.path); ok && literalIndex {
			byLiteral["/"+at] = append(byLiteral["/"+at], i)
		} else {
			holed = append(holed, i)
		}
	}
	byPath := slices.SortedFunc(slices.Values(rs), func(x, y Resource) int { return strings.Compare(x.Path, y.Path) })
	out := map[string]statedRow{}
	matched := make([]bool, len(ts))
	tries := 0
	for _, r := range byPath {
		segs := strings.Split(strings.TrimPrefix(r.Path, "/"), "/")
		var list []scalar
		var byPointer map[string]scalar
		var byPtr map[string][]int
		read := false
		for _, i := range slices.Sorted(slices.Values(append(slices.Clone(byLiteral[r.Path]), holed...))) {
			t := ts[i]
			if tries++; tries > maxTries {
				return nil, 0, over
			}
			bound := map[string]string{}
			if !strings.HasPrefix(r.Path, "/") || !match(t.path, segs, bound, nil) {
				continue
			}
			if !read {
				var err error
				if list, byPointer, err = readBody(r.Body); err != nil {
					return nil, 0, rowErr(i, err)
				}
				read = true
			}
			tried := list
			if p, ok := literalOf(t.pointer); ok && literalIndex {
				if byPtr == nil {
					byPtr = map[string][]int{}
					for j, s := range list {
						byPtr[s.pointer] = append(byPtr[s.pointer], j)
					}
				}
				tried = nil
				for _, j := range byPtr["/"+p] {
					tried = append(tried, list[j])
				}
			}
			for _, s := range tried {
				if tries++; tries > maxTries {
					return nil, 0, over
				}
				at := map[string]string{}
				for k, v := range bound {
					at[k] = v
				}
				sibling := func(n int, prop string) (string, bool) {
					m, ok := byPointer["/"+strings.Join(s.segs[:n+1], "/")+"/"+prop]
					return m.text, ok && m.str
				}
				if !match(t.pointer, s.segs, at, sibling) {
					continue
				}
				row, err := t.row(r, s.pointer, at)
				_, dup := out[row.Place()]
				switch {
				case lax && (err != nil || dup):
					continue
				case err != nil:
					return nil, 0, rowErr(i, err)
				case dup:
					return nil, 0, rowErr(i, ErrConflict)
				case len(out) >= maxPlaces:
					return nil, 0, rowsOver{ErrManyPlaces}
				}
				out[row.Place()], matched[i] = statedRow{row, i, literal{s.kind, s.text}, rows[i].Shared}, true
			}
		}
	}
	if i := slices.Index(matched, false); i >= 0 && !lax {
		return nil, 0, rowErr(i, ErrUnplaced)
	}
	return out, tries, nil
}

// literalOf is the text of segments that hold no hole and no selector, joined by slashes, and whether they hold none.
func literalOf(segs []segment) (string, bool) {
	parts := make([]string, len(segs))
	for i, s := range segs {
		if s.hole != "" || s.selector {
			return "", false
		}
		parts[i] = s.pre
	}
	return strings.Join(parts, "/"), true
}

// row is the row t makes at pointer of r, its holes bound.
func (t template) row(r Resource, pointer string, bound map[string]string) (Row, error) {
	var src strings.Builder
	for _, s := range t.source {
		if s.hole != "" && !sourceText(bound[s.hole]) {
			return Row{}, ErrRow
		}
		src.WriteString(s.pre)
		src.WriteString(bound[s.hole])
		if src.Len() > maxRowText {
			return Row{}, ErrTooLarge
		}
	}
	at, ok := source(src.String())
	if !ok {
		return Row{}, ErrRow
	}
	return Row{Path: r.Path, Pointer: pointer, Controller: r.Controller, Rule: StatedRule, Source: at,
		Form: t.form, Transform: t.transform}, nil
}
