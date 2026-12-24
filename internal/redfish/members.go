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
