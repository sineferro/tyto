// SPDX-License-Identifier: BSD-3-Clause

package jsonwalk_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sineferro/tyto/internal/jsonwalk"
)

// everything reads the next value by its kind, as far down as it goes, to find what the reader does with it.
func everything(w *jsonwalk.Walk, most int) error {
	switch w.Kind() {
	case '{':
		return w.Members(most, func(string) error { return everything(w, most) })
	case '[':
		return w.Elements(most, func() error { return everything(w, most) })
	case '"':
		_, err := w.Text(most)
		return err
	case '0':
		_, err := w.Number(most)
		return err
	case 't', 'f':
		_, err := w.Bool()
		return err
	}
	_, err := w.Raw(most)
	return err
}

// FuzzWalk holds the reader to its two errors and to its bounds: whatever the document, a read gives one of them or
// nothing, and a value handed on is a valid one within its bound, inside the input.
func FuzzWalk(f *testing.F) {
	for _, s := range []string{
		`{"a":"1","b":[1,2.50,-0,true,null,{"c":"x"}],"a":{}}`, ` [ ] `, `"a\u003c\n"`, `"\ud800"`, `12`, `-`, `01`,
		`{"a":1`, `[1,2`, `[1}`, `{"Zq7Canary":1,"Zq7Canary":2}`, `[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[`, `[1] 2`, ``,
	} {
		f.Add([]byte(s), uint8(9))
		f.Add([]byte(s), uint8(200))
	}
	f.Fuzz(func(t *testing.T, b []byte, most uint8) {
		w := jsonwalk.New(b)
		err := everything(w, int(most))
		if err == nil {
			err = w.End()
		}
		if err != nil && !errors.Is(err, jsonwalk.ErrBound) && !errors.Is(err, jsonwalk.ErrShape) {
			t.Fatalf("a refusal that is neither of the package's: %v", err)
		}
		if err == nil && !json.Valid(b) {
			t.Fatalf("a document that is not JSON read through: %q", b)
		}
		raw, err := jsonwalk.New(b).Raw(int(most))
		if err != nil {
			return
		}
		if len(raw) > int(most) || !json.Valid(raw) || !bytes.Contains(b, raw) {
			t.Fatalf("a value of %d bytes handed on: over %d, invalid or not of the input: %q", len(raw), most, raw)
		}
	})
}
