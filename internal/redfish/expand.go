// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strings"
)

// The refusals of an expansion, in fixed words: one that would pass its bounds, a body that is not one JSON value
// nested within the bound, and an expand that is no Redfish form.
var (
	ErrBounds = errors.New("redfish: the expansion passes its bounds")
	ErrBody   = errors.New("redfish: the body is not one JSON value within bounds")
	ErrExpand = errors.New("redfish: the expand is no Redfish form")
)

// Bounds cap one expansion: the bodies it may look up and the bytes it may produce.
type Bounds struct {
	Bodies int
	Bytes  int
}

// Inline is body with each reference e selects replaced, e.Levels deep, by the body get gives for its target,
// expanded in turn. A reference is an object whose one member is @odata.id, naming a clean absolute path: no query,
// fragment, scheme, dot segment or empty segment. Bytes are spliced, never re-encoded, so every inlined body is as
// get gives it; a reference get has no JSON object for, or that names no clean path, stays as it is. Every get
// counts against b.Bodies.
func Inline(body []byte, e Expand, get func(path string) ([]byte, bool), b Bounds) ([]byte, error) {
	parts, err := InlineAt(body, e, func(path string, _ int) ([]byte, int, bool) {
		b, ok := get(path)
		return b, e.Levels, ok
	}, b)
	return slices.Concat(parts...), err
}

// Lookup is the body at path for a reference met at level: 1 for a reference in the body expanded, 2 for one in a
// body inlined at level 1, and so on. It gives how many levels below that body may still be expanded.
type Lookup func(path string, level int) (body []byte, below int, ok bool)

// InlineAt is Inline for a lookup that is told each reference's level and bounds how deep its body is expanded. The
// output is in parts, to be written in order.
func InlineAt(body []byte, e Expand, get Lookup, b Bounds) ([][]byte, error) {
	if e.Kind != '.' && e.Kind != '~' && e.Kind != '*' {
		return nil, ErrExpand
	}
	if !wellFormed(body, false) {
		return nil, ErrBody
	}
	if len(body) > b.Bytes {
		return nil, ErrBounds
	}
	if e.Levels <= 0 {
		return [][]byte{body}, nil
	}
	in := &inliner{kind: e.Kind, get: get, b: b, checked: map[string]bool{}}
	if err := in.walk(body, e.Levels, 1); err != nil {
		return nil, err
	}
	return in.out, nil
}

// Object says whether b is one JSON object nested within the bound, with no name given twice.
func Object(b []byte) bool { return wellFormed(b, true) }

// wellFormed says whether b is one JSON value, an object where object is set, nested within maxDepth.
func wellFormed(b []byte, object bool) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	if object && dec.PeekKind() != '{' {
		return false
	}
	for {
		if _, err := dec.ReadToken(); err != nil || dec.StackDepth() > maxDepth {
			return false
		}
		if dec.StackDepth() == 0 {
			break
		}
	}
	_, err := dec.ReadToken()
	return err == io.EOF
}

type inliner struct {
	kind    byte
	get     Lookup
	b       Bounds
	asked   int
	out     [][]byte        // the output, in chunks
	n       int             // its length
	checked map[string]bool // whether the body last given for a path is a well-formed object
}

// chunk is the size output is gathered in, so that a refused expansion has copied nothing it grew past.
const chunk = 64 << 10

// put appends seg to the output, never past the bytes bound.
func (in *inliner) put(seg []byte) error {
	if in.n+len(seg) > in.b.Bytes {
		return ErrBounds
	}
	in.n += len(seg)
	for len(seg) > 0 {
		last := len(in.out) - 1
		if last < 0 || len(in.out[last]) == cap(in.out[last]) {
			in.out = append(in.out, make([]byte, 0, chunk))
			last++
		}
		k := min(len(seg), cap(in.out[last])-len(in.out[last]))
		in.out[last] = append(in.out[last], seg[:k]...)
		seg = seg[k:]
	}
	return nil
}

// walk appends body to the output with its references replaced, levels deep; hop is the level of the references in it.
func (in *inliner) walk(body []byte, levels, hop int) error {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	done := 0
	var visit func(inLinks bool) error
	visit = func(inLinks bool) error {
		switch dec.PeekKind() {
		case '{':
			return in.object(dec, body, &done, levels, hop, inLinks, visit)
		case '[':
			if _, err := dec.ReadToken(); err != nil {
				return ErrBody
			}
			for dec.PeekKind() != ']' {
				if err := visit(inLinks); err != nil {
					return err
				}
			}
		}
		if _, err := dec.ReadToken(); err != nil {
			return ErrBody
		}
		return nil
	}
	if err := visit(false); err != nil {
		return err
	}
	return in.put(body[done:])
}

func (in *inliner) object(dec *jsontext.Decoder, body []byte, done *int, levels, hop int, inLinks bool,
	visit func(bool) error) error {
	if _, err := dec.ReadToken(); err != nil {
		return ErrBody
	}
	start := int(dec.InputOffset()) - 1
	for first := true; dec.PeekKind() != '}'; first = false {
		tok, err := dec.ReadToken()
		if err != nil {
			return ErrBody
		}
		name := tok.String()
		if first && name == "@odata.id" && dec.PeekKind() == '"' {
			tok, _ = dec.ReadToken()
			target := tok.String()
			if dec.PeekKind() != '}' {
				continue
			}
			if _, err := dec.ReadToken(); err != nil {
				return ErrBody
			}
			return in.reference(body, done, start, int(dec.InputOffset()), target, levels, hop, inLinks)
		}
		if in.kind == '.' && name == "Links" {
			if err := dec.SkipValue(); err != nil {
				return ErrBody
			}
			continue
		}
		if err := visit(inLinks || name == "Links"); err != nil {
			return err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return ErrBody
	}
	return nil
}

// reference replaces the reference at body[start:end], when it is one this expand takes and its target has a body.
func (in *inliner) reference(body []byte, done *int, start, end int, target string, levels, hop int,
	inLinks bool) error {
	selected := in.kind == '*' || in.kind == '.' && !inLinks || in.kind == '~' && inLinks
	if !selected || !clean(target) {
		return nil
	}
	if in.asked >= in.b.Bodies {
		return ErrBounds
	}
	in.asked++
	inner, below, ok := in.get(target, hop)
	if !ok {
		return nil
	}
	good, known := in.checked[target]
	if !known {
		good = wellFormed(inner, true)
		in.checked[target] = good
	}
	if !good {
		return nil
	}
	if err := in.put(body[*done:start]); err != nil {
		return err
	}
	*done = end
	if levels <= 1 || below <= 0 {
		return in.put(inner)
	}
	return in.walk(inner, min(levels-1, below), hop+1)
}

// clean says whether p is an absolute path with no query, fragment, dot segment or empty segment but a last one.
func clean(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?#") || strings.Contains(p, "//") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return s == "." || s == ".." })
}
