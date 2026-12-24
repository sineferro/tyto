// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// FuzzOmitted holds leaving members out to JSON: whichever scalars of a body are picked, what is left is the body with
// each picked object member gone and every array element kept.
func FuzzOmitted(f *testing.F) {
	for _, c := range []struct {
		body string
		pick uint64
	}{{`{"A":1, "B":2,"C":3}`, 1}, {`{"A":1, "B":2,"C":3}`, 2}, {`{"A":1, "B":2,"C":3}`, 4}, {`{"A":1}`, 1},
		{"{ \"A\" : 1 ,\n \"B\" : 2 }", 1}, {`{"A":1, "B":2,"C":3,"D":4}`, 7}, {`{"A":1, "B":2,"C":3}`, 7},
		{`{"T":[{"R":40,"S":{"State":"x"}},{"R":41}]}`, 3}, {`{"a\"b":1,"c\\":2}`, 3}, {`{"L":[1,2,3]}`, 5},
		{`{"A":{"B":null,"C":"x"},"D":true}`, 5}} {
		f.Add(c.body, c.pick)
	}
	f.Fuzz(func(t *testing.T, body string, pick uint64) {
		var want any
		if json.Unmarshal([]byte(body), &want) != nil {
			return
		}
		var pointers []string
		n := 0
		if rfbody.VisitScalars([]byte(body), maxScalars, func(p []byte, _ byte, _ redfish.Span) error {
			if pick>>(n%64)&1 == 1 {
				pointers = append(pointers, string(p))
			}
			n++
			return nil
		}) != nil {
			return
		}
		for _, p := range pointers {
			want = without(want, strings.Split(p, "/")[1:])
		}
		var got any
		out := omitted([]byte(body), pointers)
		if err := json.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("left out %q of %q: %q (%v), want %v", pointers, body, out, err, want)
		}
	})
}

// without is v less the object member at path, the segments of a JSON pointer; an array's element stays.
func without(v any, path []string) any {
	if len(path) == 0 {
		return v
	}
	seg := strings.ReplaceAll(strings.ReplaceAll(path[0], "~1", "/"), "~0", "~")
	switch o := v.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(o, seg)
		} else {
			o[seg] = without(o[seg], path[1:])
		}
	case []any:
		var i int
		if len(path) > 1 && json.Unmarshal([]byte(seg), &i) == nil {
			o[i] = without(o[i], path[1:])
		}
	}
	return v
}
