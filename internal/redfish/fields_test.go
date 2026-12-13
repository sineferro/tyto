// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"encoding/json/jsontext"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
)

func TestFields(t *testing.T) {
	const asked = `{"Model": "M1", "Oem": {"Vendor": {"ImageName": "F"}}, "Count": 7, "Nil": null, ` +
		`"a/b": "slash", "t~": "tilde"}`
	deep := strings.Repeat("[", 65) + strings.Repeat("]", 65)
	for _, c := range []struct {
		name     string
		body     string
		pointers []string
		want     map[string]redfish.Field
		refused  bool
	}{
		{"a top-level string", asked, []string{"/Model"}, map[string]redfish.Field{"/Model": {1, "M1", true}}, false},
		{"a nested string", asked, []string{"/Oem/Vendor/ImageName"},
			map[string]redfish.Field{"/Oem/Vendor/ImageName": {1, "F", true}}, false},
		{"a member that is no string", asked, []string{"/Count", "/Nil"},
			map[string]redfish.Field{"/Count": {Count: 1}, "/Nil": {Count: 1}}, false},
		{"a member that is not there", asked, []string{"/Missing", "/Oem/Model"}, map[string]redfish.Field{}, false},
		{"escaped pointers", asked, []string{"/a~1b", "/t~0"},
			map[string]redfish.Field{"/a~1b": {1, "slash", true}, "/t~0": {1, "tilde", true}}, false},
		{"a member given twice", `{"Model": "A", "Model": "B"}`, []string{"/Model"},
			map[string]redfish.Field{"/Model": {2, "B", true}}, false},
		{"a nested member given twice", `{"Oem": {"X": "A"}, "Oem": {"X": "B"}}`, []string{"/Oem/X"},
			map[string]redfish.Field{"/Oem/X": {2, "B", true}}, false},
		{"a string then a number", `{"Model": "A", "Model": 1}`, []string{"/Model"},
			map[string]redfish.Field{"/Model": {Count: 2}}, false},
		{"an array's element is no member", `[{"Model": "A"}]`, []string{"/Model"}, map[string]redfish.Field{}, false},
		{"a member of an object in an array", `{"L": [{"Model": "A"}]}`, []string{"/L/0/Model"},
			map[string]redfish.Field{"/L/0/Model": {1, "A", true}}, false},
		{"no pointers still checks the body", `{"a": [1, 2]}`, nil, map[string]redfish.Field{}, false},
		{"a number past a float64", `{"Model": 1E700}`, []string{"/Model"},
			map[string]redfish.Field{"/Model": {Count: 1}}, false},
		{"a number alone", `1E700`, nil, map[string]redfish.Field{}, false},
		{"a body nested too deep", deep, nil, nil, true},
		{"a value nested too deep", `{"Model": ` + deep + `}`, []string{"/Model"}, nil, true},
		{"not JSON", `<html>`, []string{"/Model"}, nil, true},
		{"cut short", `{"Model": "A"`, []string{"/Model"}, nil, true},
		{"more after the body", `{"Model": "A"} {}`, []string{"/Model"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := redfish.Fields([]byte(c.body), c.pointers...)
			if (err != nil) != c.refused || !maps.Equal(got, c.want) {
				t.Errorf("got %+v, %v; want %+v, refused %v", got, err, c.want, c.refused)
			}
		})
	}
}

func FuzzFields(f *testing.F) {
	for _, body := range []string{`{"Model": "A", "Model": "B", "Oem": {"X": "y"}}`, `{"Oem": {"X": 1}, "Oem": {"X": "z"}}`,
		`[{"Model": "A"}]`, `{"a": [{"Model": "A"}], "Model": null}`, `{"Model": "A"}`, `{"Model"`,
		strings.Repeat("[", 70), `{"M~": {"x/y": "q"}}`, `{"Model": 1E700}`} {
		f.Add([]byte(body))
	}
	pointers := []string{"/Model", "/Oem/X", "/M~0/x~1y"}
	f.Fuzz(func(t *testing.T, body []byte) {
		got, err := redfish.Fields(body, pointers...)
		again, errAgain := redfish.Fields(body, pointers...)
		if (err == nil) != (errAgain == nil) || !reflect.DeepEqual(got, again) {
			t.Fatalf("two calls differ: %v, %v and %v, %v", got, err, again, errAgain)
		}
		if err != nil {
			if got != nil {
				t.Fatalf("refused (%v) but returned %v", err, got)
			}
			return
		}
		// The same count and last string, from the token stream's own pointers.
		want := map[string]redfish.Field{}
		dec := jsontext.NewDecoder(strings.NewReader(string(body)), jsontext.AllowDuplicateNames(true),
			jsontext.AllowInvalidUTF8(true))
		for {
			tok, err := dec.ReadToken()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("Fields took a body the token reader refuses: %v", err)
			}
			if tok.Kind() == '}' || tok.Kind() == ']' {
				continue
			}
			p := dec.StackPointer()
			if !slices.Contains(pointers, string(p)) || isName(dec, tok) {
				continue
			}
			fld := want[string(p)]
			fld.Count++
			fld.Text, fld.IsText = "", false
			if tok.Kind() == '"' {
				fld.Text, fld.IsText = tok.String(), true
			}
			want[string(p)] = fld
		}
		if !utf8.Valid(body) { // the decoder here keeps what Fields sees as U+FFFD
			for p, w := range want {
				w.Text = got[p].Text
				want[p] = w
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("Fields(%q) = %v, the token stream holds %v", body, got, want)
		}
	})
}

// isName says whether tok, just read, was an object member's name: the object then holds an odd count of names and
// values.
func isName(dec *jsontext.Decoder, tok jsontext.Token) bool {
	if tok.Kind() != '"' {
		return false
	}
	kind, n := dec.StackIndex(dec.StackDepth())
	return kind == '{' && n%2 == 1
}
