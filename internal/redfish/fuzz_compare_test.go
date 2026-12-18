// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

// compareFirst and compareSecond are a sensor's two bodies whose changes are each kind of change.
const (
	compareFirst = `{"@odata.type": "#Sensor.v1_0_0.Sensor", "Reading": 1.0, "Name": "AA", "Status": {"State": "Enabled", ` +
		`"Health": "OK"}, "Thresholds": {"Upper": 5}, "List": [1, 2, 3], "Big": [0,1,2,3,4,5,6,7,8,9,10,11], "Gone": true, ` +
		`"Dup": 1, "Dup": 2, "Kind": 5, "Obj": {"x": 1}, "x/y~z": 1, "On": true, "Esc": "A\/B"}`
	compareSecond = `{"Name":"AA","@odata.type":"#Sensor.v1_0_0.Sensor","Reading":1,` +
		`"Status":{"Health":"OK","State":"Disabled"},"Thresholds":{"Upper":5,"Lower":0},"List":[1,9],` +
		`"Big":[0,1,20,3,4,5,6,7,8,9,10,12],"Dup":2,"Kind":"5","Obj":null,` +
		`"New":{"a":1},"x/y~z":2,"On":false,"Esc":"A/B"}`
)

// model is this test's own reading of a body: a value's JSON type (as the first byte of its literal,
// booleans as t), its text and what it holds, a member given twice as given last.
type model struct {
	kind    byte
	text    string
	members map[string]*model
	items   []*model
}

// measured is what the walk's bounds see of a body.
type measured struct {
	values, depth int
	bytes         int64 // pointers and value text
	longest       int   // pointer, escaped
}

var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

// readModel decodes body with jsontext, refusing what is not one JSON value in valid UTF-8.
func readModel(body []byte) (*model, measured, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	var m measured
	var read func(at string, depth int) (*model, bool)
	read = func(at string, depth int) (*model, bool) {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, false
		}
		m.values++
		m.longest = max(m.longest, len(at))
		v := &model{}
		switch k := tok.Kind(); k {
		case '{':
			m.depth = max(m.depth, depth+1)
			v.kind, v.members = '{', map[string]*model{}
			for dec.PeekKind() != '}' {
				name, err := dec.ReadToken()
				if err != nil {
					return nil, false
				}
				key := name.String()
				inner, ok := read(at+"/"+pointerEscape.Replace(key), depth+1)
				if !ok {
					return nil, false
				}
				v.members[key] = inner
			}
		case '[':
			m.depth = max(m.depth, depth+1)
			v.kind = '['
			for i := 0; dec.PeekKind() != ']'; i++ {
				inner, ok := read(at+"/"+strconv.Itoa(i), depth+1)
				if !ok {
					return nil, false
				}
				v.items = append(v.items, inner)
			}
		case 'f':
			v.kind, v.text = 't', "false"
		default:
			v.kind, v.text = byte(k), tok.String()
		}
		if v.kind == '{' || v.kind == '[' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
		}
		m.bytes += int64(len(at) + len(v.text))
		return v, true
	}
	root, ok := read("", 0)
	if !ok {
		return nil, m, false
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, m, false
	}
	return root, m, true
}

// expected is this test's own comparison of a and b, by the rules, in pointer order.
func expected(a, b *model) []redfish.Change {
	var out []redfish.Change
	var diff func(x, y *model, at string)
	diff = func(x, y *model, at string) {
		switch {
		case x.kind != y.kind:
			out = append(out, redfish.Change{Pointer: at, Kind: "type"})
		case x.kind == '{':
			for k, xv := range x.members {
				if yv, ok := y.members[k]; ok {
					diff(xv, yv, at+"/"+pointerEscape.Replace(k))
				} else {
					out = append(out, redfish.Change{Pointer: at + "/" + pointerEscape.Replace(k), Kind: "presence"})
				}
			}
			for k := range y.members {
				if _, ok := x.members[k]; !ok {
					out = append(out, redfish.Change{Pointer: at + "/" + pointerEscape.Replace(k), Kind: "presence"})
				}
			}
		case x.kind == '[':
			if len(x.items) != len(y.items) {
				out = append(out, redfish.Change{Pointer: at, Kind: "length"})
			}
			for i := range min(len(x.items), len(y.items)) {
				diff(x.items[i], y.items[i], at+"/"+strconv.Itoa(i))
			}
		case x.text != y.text:
			out = append(out, redfish.Change{Pointer: at, Kind: "value", Was: x.text, Now: y.text})
		}
	}
	diff(a, b, "")
	slices.SortFunc(out, func(p, q redfish.Change) int { return strings.Compare(p.Pointer, q.Pointer) })
	return out
}

func FuzzCompare(f *testing.F) {
	for _, pair := range [][2]string{
		{compareFirst, compareSecond},
		{compareFirst, `[]`},
		{`{"a": 1}`, `{"a": 1} {}`},
		{`{"a":1,"B":1}`, `{"a":2,"B":2}`},
		{`{"a": "\u00e9"}`, "{\"a\": \"\u00e9\"}"},
		{`{"a": 1e2}`, `{"a": 100}`},
		{`{"a": [{"b": true}]}`, `{"a": [{"b": false}, null]}`},
		{"{\"\xff\": 1, \"\xfe\": 2}", "{\"\xfe\": 1}"},
		{`{"a": "\ud800"}`, `{"a": "x"}`},
		{`{"` + strings.Repeat("~", 1023) + `": 1}`, `{"` + strings.Repeat("/", 1024) + `": 1}`},
		{strings.Repeat(`{"x":`, 63) + "{}" + strings.Repeat("}", 63),
			strings.Repeat(`{"x":`, 64) + "{}" + strings.Repeat("}", 64)},
		{`"text"`, `null`},
		{`{"a":1`, `<html/>`},
	} {
		f.Add([]byte(pair[0]), []byte(pair[1]))
	}
	f.Fuzz(func(t *testing.T, a, b []byte) {
		var trees [2]*redfish.Tree
		var models [2]*model
		for i, body := range [][]byte{a, b} {
			tree, err := redfish.Walk(body, math.MaxInt, math.MaxInt64)
			again, err2 := redfish.Walk(body, math.MaxInt, math.MaxInt64)
			if (err == nil) != (err2 == nil) || !reflect.DeepEqual(tree, again) {
				t.Fatalf("two walks of %q differ", body)
			}
			m, size, ok := readModel(body)
			if want := ok && size.depth <= 64 && size.longest <= redfish.MaxLink; (err == nil) != want {
				t.Fatalf("Walk(%q) = %v; want it taken %v (%+v)", body, err, want, size)
			}
			if err != nil {
				continue
			}
			for _, bound := range []struct {
				most int
				room int64
				ok   bool
			}{
				{size.values, size.bytes, true}, {size.values, size.bytes + 7, true}, {size.values + 3, math.MaxInt64, true},
				{size.values - 1, math.MaxInt64, false}, {math.MaxInt, size.bytes - 1, false},
			} {
				if _, err := redfish.Walk(body, bound.most, bound.room); (err == nil) != bound.ok {
					t.Fatalf("Walk(%q, %d values, %d bytes) = %v; it holds %d values and %d bytes", body, bound.most,
						bound.room, err, size.values, size.bytes)
				}
			}
			trees[i], models[i] = tree, m
		}
		if trees[0] == nil || trees[1] == nil {
			return
		}
		if self, capped := redfish.Compare(trees[0], trees[0], 1); len(self) != 0 || capped {
			t.Fatalf("a body compared with itself changes: %v, capped %v", self, capped)
		}
		got, capped := redfish.Compare(trees[0], trees[1], math.MaxInt)
		if want := expected(models[0], models[1]); !slices.Equal(got, want) || capped {
			t.Fatalf("Compare(%q, %q) =\n%v, capped %v\nwant\n%v", a, b, got, capped, want)
		}
		back, _ := redfish.Compare(trees[1], trees[0], math.MaxInt)
		for i, c := range back {
			back[i].Was, back[i].Now = c.Now, c.Was
		}
		if !slices.Equal(back, got) {
			t.Fatalf("%v one way, %v the other", got, back)
		}
		// Under a cap, the first changes in pointer order, and capped only when some were left out.
		for _, most := range []int{1, len(got) / 2, len(got) - 1, len(got)} {
			if most < 1 {
				continue
			}
			kept, capped := redfish.Compare(trees[0], trees[1], most)
			if n := min(most, len(got)); !slices.Equal(kept, got[:n]) || capped != (len(got) > most) {
				t.Fatalf("Compare(%q, %q) under %d = %v, capped %v; want %v, capped %v", a, b, most, kept, capped, got[:n],
					len(got) > most)
			}
		}
	})
}
