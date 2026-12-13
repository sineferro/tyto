// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
)

// ErrShape is a body that is not the one object or array it was read as, or is nested past the bound.
var ErrShape = errors.New("redfish: the body is not the object or array expected")

// Span is a range of bytes of a body.
type Span struct{ Start, End int }

// Entry is one top-level member of an object: its name, the span of its key as written, and of its value.
type Entry struct {
	Name       string
	Key, Value Span
}

// Members reads body, which must be one object and nothing else, as its top-level members, each by where it sits, so
// that a body cut at its members keeps the bytes of the writer. A name given twice in any object is refused.
func Members(body []byte) ([]Entry, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(body)) // a buffer is read in place, never copied
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, ErrShape
	}
	var out []Entry
	for dec.PeekKind() != '}' {
		before := int(dec.InputOffset())
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, ErrShape
		}
		name := tok.String()
		keyEnd := int(dec.InputOffset())
		v, err := dec.ReadValue()
		if err != nil {
			return nil, ErrShape
		}
		end := int(dec.InputOffset())
		keyStart := before + bytes.IndexByte(body[before:keyEnd], '"')
		out = append(out, Entry{Name: name, Key: Span{keyStart, keyEnd}, Value: Span{end - len(v), end}})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, ErrShape
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, ErrShape
	}
	return out, nil
}

// Index is the position of the first member called name, or -1.
func Index(ms []Entry, name string) int {
	for i, m := range ms {
		if m.Name == name {
			return i
		}
	}
	return -1
}

// Elements are the spans of the elements of array, which must be one array and nothing else, with no name given
// twice in any object.
func Elements(array []byte) ([]Span, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(array))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '[' {
		return nil, ErrShape
	}
	var out []Span
	for dec.PeekKind() != ']' {
		v, err := dec.ReadValue()
		if err != nil {
			return nil, ErrShape
		}
		end := int(dec.InputOffset())
		out = append(out, Span{end - len(v), end})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, ErrShape
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, ErrShape
	}
	return out, nil
}

// Reference is the target of v when v is a reference: an object whose one member is @odata.id, a string naming a
// clean absolute path.
func Reference(v []byte) (string, bool) {
	ms, err := Members(v)
	if err != nil || len(ms) != 1 || ms[0].Name != "@odata.id" {
		return "", false
	}
	tok, err := jsontext.NewDecoder(bytes.NewReader(v[ms[0].Value.Start:ms[0].Value.End])).ReadToken()
	if err != nil || tok.Kind() != '"' || !clean(tok.String()) {
		return "", false
	}
	return tok.String(), true
}

// Reproduces says whether later is built, byte for byte, but for the integer values of RXBytes and TXBytes, which
// are counters and may have advanced: each must be digits alone in both and no lower in later.
func Reproduces(built, later []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(built), jsontext.AllowDuplicateNames(true))
	at := 0 // built[:at] is matched, later[:seen] with it
	seen := 0
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return err == io.EOF && bytes.Equal(built[at:], later[seen:])
		}
		if tok.Kind() != '0' {
			continue
		}
		end := int(dec.InputOffset())
		start := end - len(tok.String())
		if last := dec.StackPointer().LastToken(); last != "RXBytes" && last != "TXBytes" || !digits(built[start:end]) {
			continue
		}
		if !bytes.HasPrefix(later[seen:], built[at:start]) {
			return false
		}
		from := seen + start - at
		to := from
		for to < len(later) && later[to] >= '0' && later[to] <= '9' {
			to++
		}
		if !digits(later[from:to]) || !grown(built[start:end], later[from:to]) {
			return false
		}
		at, seen = end, to
	}
}

// digits says whether b is an integer written in digits alone, with no leading zero.
func digits(b []byte) bool {
	return len(b) > 0 && (b[0] != '0' || len(b) == 1) && !bytes.ContainsFunc(b, func(r rune) bool { return r < '0' || r > '9' })
}

// grown says whether the digits to are no lower a number than the digits from.
func grown(from, to []byte) bool {
	return len(to) > len(from) || len(to) == len(from) && bytes.Compare(to, from) >= 0
}
