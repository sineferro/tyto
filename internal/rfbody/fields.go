// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/sineferro/tyto/internal/redfish"
)

// Field is what a body holds at a pointer Fields was asked for: how many times it gives it, and its text when the
// last time it was a string.
type Field struct {
	Count  int
	Text   string
	IsText bool
}

// Fields reads body as tokens, as Parse does, and reports each of the object members at the given pointers that
// it holds, by pointer. A member given twice counts twice, so a caller can refuse it. A body that is not one JSON
// value, or is nested deeper than 64 levels, is refused; no pointer is read from an array's elements.
func Fields(body []byte, pointers ...string) (map[string]Field, error) {
	f := fields{dec: json.NewDecoder(bytes.NewReader(body)), want: map[string]bool{}, out: map[string]Field{}}
	f.dec.UseNumber() // a number past a float64's range is still a number
	for _, p := range pointers {
		f.want[p] = true
		f.deepest = max(f.deepest, bytes.Count([]byte(p), []byte("/")))
	}
	if _, err := f.value(); err != nil {
		return nil, err
	}
	switch _, err := f.dec.Token(); err {
	case io.EOF:
		return f.out, nil
	case nil:
		return nil, errors.New("redfish: more after the body")
	default:
		return nil, err
	}
}

type fields struct {
	dec     *json.Decoder
	want    map[string]bool
	deepest int // the most segments any pointer asked for has
	path    []string
	depth   int
	out     map[string]Field
}

func (f *fields) value() (json.Token, error) {
	tok, err := f.dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'), json.Delim('['):
		if f.depth++; f.depth > maxDepth {
			return nil, errors.New("redfish: a body nested too deep")
		}
		defer func() { f.depth-- }()
		if tok == json.Delim('{') {
			return tok, f.object()
		}
		return tok, f.array()
	}
	return tok, nil
}

func (f *fields) object() error {
	for f.dec.More() {
		tok, err := f.dec.Token()
		if err != nil {
			return err
		}
		f.path = append(f.path, tok.(string))
		v, err := f.value()
		if err != nil {
			return err
		}
		if len(f.path) <= f.deepest {
			if p := redfish.Pointer(f.path...); f.want[p] {
				fld := f.out[p]
				fld.Count++
				fld.Text, fld.IsText = "", false
				if s, ok := v.(string); ok {
					fld.Text, fld.IsText = s, true
				}
				f.out[p] = fld
			}
		}
		f.path = f.path[:len(f.path)-1]
	}
	_, err := f.dec.Token()
	return err
}

func (f *fields) array() error {
	for i := 0; f.dec.More(); i++ {
		name := ""
		if len(f.path) < f.deepest {
			name = strconv.Itoa(i)
		}
		f.path = append(f.path, name)
		if _, err := f.value(); err != nil {
			return err
		}
		f.path = f.path[:len(f.path)-1]
	}
	_, err := f.dec.Token()
	return err
}
