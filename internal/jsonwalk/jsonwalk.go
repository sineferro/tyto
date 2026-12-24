// SPDX-License-Identifier: BSD-3-Clause

// Package jsonwalk reads a JSON document held whole in memory, one value at a time, within bounds the caller names.
// It tracks no object's names and copies no value it hands on, so that a value of many names costs almost nothing to
// pass over; the caller refuses a name twice in each object it reads itself. Every refusal is one of two errors that
// quote nothing of the input. A bound counts the bytes of a value as written, quotes included.
package jsonwalk

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"time"
)

var (
	// ErrBound is the refusal of a value that is over the bound the caller named.
	ErrBound = errors.New("jsonwalk: over a bound")
	// ErrShape is the refusal of anything else: not JSON, or not the shape asked for.
	ErrShape = errors.New("jsonwalk: not the shape asked for")
)

// Walk is a reader of one document.
type Walk struct {
	d *jsontext.Decoder
	b []byte
}

// New is a reader of b, which it neither copies nor changes, and which the values it hands on share.
func New(b []byte) *Walk {
	return &Walk{d: jsontext.NewDecoder(bytes.NewBuffer(b), jsontext.AllowDuplicateNames(true)), b: b}
}

// Kind is the kind of the next value, or 0 when there is none to read.
func (w *Walk) Kind() jsontext.Kind { return w.d.PeekKind() }

// Object reads an object whose every name is a key of fields, each there once, and runs the field of each name on
// its value, which it must read.
func (w *Walk) Object(fields map[string]func() error) error { return w.ObjectWith(fields, nil) }

// ObjectWith is Object reading also the names of optional, each there at most once.
func (w *Walk) ObjectWith(fields, optional map[string]func() error) error {
	most := 2
	for name := range fields {
		most = max(most, 6*len(name)+2)
	}
	for name := range optional {
		most = max(most, 6*len(name)+2)
	}
	seen := make(map[string]bool, len(fields))
	required := 0
	err := w.Members(most, func(name string) error {
		f, ok := fields[name]
		if ok {
			required++
		} else {
			f, ok = optional[name]
		}
		if !ok || seen[name] {
			return ErrShape
		}
		seen[name] = true
		return f()
	})
	if err == nil && required != len(fields) {
		return ErrShape
	}
	return err
}

// Members reads an object of any names, none over most bytes, and runs each on each name, which it must read the
// value of. A name may come twice.
func (w *Walk) Members(most int, each func(name string) error) error {
	if tok, err := w.d.ReadToken(); err != nil || tok.Kind() != '{' {
		return ErrShape
	}
	for w.d.PeekKind() != '}' {
		name, err := w.Text(most)
		if err != nil {
			return err
		}
		if err := each(name); err != nil {
			return err
		}
	}
	_, err := w.d.ReadToken()
	return shape(err)
}

// Elements reads a list of at most most elements, and runs each on each, which it must read.
func (w *Walk) Elements(most int, each func() error) error {
	if tok, err := w.d.ReadToken(); err != nil || tok.Kind() != '[' {
		return ErrShape
	}
	for n := 0; w.d.PeekKind() != ']'; n++ {
		switch {
		case n == most:
			return ErrBound
		case w.d.PeekKind() == 0:
			return ErrShape
		}
		if err := each(); err != nil {
			return err
		}
	}
	_, err := w.d.ReadToken()
	return shape(err)
}

// Raw reads a value of at most most bytes and returns it as a slice of the input. It stops reading a list or an
// object at the first byte past most.
func (w *Walk) Raw(most int) ([]byte, error) {
	if k := w.d.PeekKind(); k != '{' && k != '[' {
		v, err := w.d.ReadValue()
		switch {
		case err != nil:
			return nil, ErrShape
		case len(v) > most:
			return nil, ErrBound
		}
		end := int(w.d.InputOffset())
		return w.b[end-len(v) : end], nil
	}
	if _, err := w.d.ReadToken(); err != nil {
		return nil, ErrShape
	}
	start := int(w.d.InputOffset()) - 1
	for depth := 1; depth > 0; {
		tok, err := w.d.ReadToken()
		switch {
		case err != nil:
			return nil, ErrShape
		case int(w.d.InputOffset())-start > most:
			return nil, ErrBound
		}
		switch tok.Kind() {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}
	return w.b[start:w.d.InputOffset()], nil
}

// Text reads a string of at most most bytes, quotes included, and returns it decoded.
func (w *Walk) Text(most int) (string, error) {
	if w.d.PeekKind() != '"' {
		return "", ErrShape
	}
	v, err := w.Raw(most)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(v, '\\') < 0 {
		return string(v[1 : len(v)-1]), nil
	}
	s, err := jsontext.AppendUnquote(nil, v)
	if err != nil {
		return "", ErrShape
	}
	return string(s), nil
}

// Number reads a number of at most most bytes and returns it as written.
func (w *Walk) Number(most int) (string, error) {
	if w.d.PeekKind() != '0' {
		return "", ErrShape
	}
	v, err := w.Raw(most)
	return string(v), err
}

// Int reads an integer of at most most bytes.
func (w *Walk) Int(most int) (int, error) {
	s, err := w.Number(most)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(s)
	return n, shape(err)
}

// Instant reads a string of at most 64 bytes, longer than any instant is written, as an instant of RFC 3339.
func (w *Walk) Instant() (time.Time, error) {
	s, err := w.Text(64)
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, ErrShape
	}
	return t, nil
}

// Bool reads true or false.
func (w *Walk) Bool() (bool, error) {
	if k := w.d.PeekKind(); k != 't' && k != 'f' {
		return false, ErrShape
	}
	tok, err := w.d.ReadToken()
	if err != nil {
		return false, ErrShape
	}
	return tok.Bool(), nil
}

// End is nil when nothing but space follows what has been read.
func (w *Walk) End() error {
	if _, err := w.d.ReadToken(); err != io.EOF {
		return ErrShape
	}
	return nil
}

func shape(err error) error {
	if err != nil {
		return ErrShape
	}
	return nil
}
