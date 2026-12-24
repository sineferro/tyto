// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"

	"github.com/sineferro/roost/redfish"
)

// ErrTooMany is a body holding more than its reader's bound.
var ErrTooMany = errors.New("redfish: a body holds more than its bound")

// maxPointer bounds the JSON pointer to any one scalar VisitScalars reads.
const maxPointer = 1 << 10

// VisitScalars reads body, one JSON value and nothing else, calling visit with each scalar in the order written: the
// JSON pointer to it, valid only until visit returns, its kind as jsontext names it ('"', '0', 't', 'f' or 'n'), and
// the span of its literal. It refuses, with ErrShape, a body that is not one, that is nested deeper than 64 levels or
// gives a name twice; with ErrTooMany, one holding more than most scalars or a pointer longer than maxPointer; and
// with visit's own error, one visit refuses.
func VisitScalars(body []byte, most int, visit func(pointer []byte, kind byte, at redfish.Span) error) error {
	return visitScalars(jsontext.NewDecoder(bytes.NewReader(body)), body, most, visit)
}

// VisitStrict is VisitScalars of a body already known to give no name twice, which it does not look for again: a captured
// body that is no declared defect, or one written from it. Never a client's.
func VisitStrict(body []byte, most int, visit func(pointer []byte, kind byte, at redfish.Span) error) error {
	return visitScalars(jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true)), body, most, visit)
}

func visitScalars(dec *jsontext.Decoder, body []byte, most int,
	visit func(pointer []byte, kind byte, at redfish.Span) error) error {
	var ptr, seg []byte // the pointer of the container open, and the segment naming the next value in it
	var opened []int    // each open container's pointer's length
	count := 0
	for started := false; ; started = true {
		depth := dec.StackDepth()
		if started && depth == 0 {
			if _, err := dec.ReadToken(); err != io.EOF {
				return redfish.ErrShape
			}
			return nil
		}
		k := dec.PeekKind()
		if k == '}' || k == ']' {
			if _, err := dec.ReadToken(); err != nil {
				return redfish.ErrShape
			}
			ptr, opened = ptr[:opened[len(opened)-1]], opened[:len(opened)-1]
			continue
		}
		seg = seg[:0]
		if depth > 0 {
			switch kind, n := dec.StackIndex(depth); kind {
			case '{':
				name, err := dec.ReadValue()
				if err != nil {
					return redfish.ErrShape
				}
				if seg, err = escaped(seg, name); err != nil {
					return redfish.ErrShape
				}
				k = dec.PeekKind()
			case '[':
				seg = strconv.AppendInt(seg, n, 10)
			}
		}
		if k == 0 || k == '}' || k == ']' {
			return redfish.ErrShape
		}
		at := len(ptr)
		if depth > 0 {
			if ptr = append(append(ptr, '/'), seg...); len(ptr) > maxPointer {
				return ErrTooMany
			}
		}
		if k == '{' || k == '[' {
			if _, err := dec.ReadToken(); err != nil || dec.StackDepth() > maxDepth {
				return redfish.ErrShape
			}
			opened = append(opened, at)
			continue
		}
		v, err := dec.ReadValue()
		if err != nil {
			return redfish.ErrShape
		}
		if count++; count > most {
			return ErrTooMany
		}
		end := int(dec.InputOffset())
		if err := visit(ptr, byte(k), redfish.Span{Start: end - len(v), End: end}); err != nil {
			return err
		}
		ptr = ptr[:at]
	}
}

// escaped appends the name, a quoted JSON string, to seg as a pointer segment.
func escaped(seg, name []byte) ([]byte, error) {
	start := len(seg)
	seg, err := jsontext.AppendUnquote(seg, name)
	if err != nil {
		return seg, err
	}
	if bytes.IndexByte(seg[start:], '~') >= 0 || bytes.IndexByte(seg[start:], '/') >= 0 {
		raw := string(seg[start:])
		seg = seg[:start]
		for i := range len(raw) {
			switch raw[i] {
			case '~':
				seg = append(seg, "~0"...)
			case '/':
				seg = append(seg, "~1"...)
			default:
				seg = append(seg, raw[i])
			}
		}
	}
	return seg, nil
}
