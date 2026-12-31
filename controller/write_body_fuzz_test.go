// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/encoding/jsondoc"
)

// FuzzPatched holds that each property a PATCH body is read to set is named by a pointer that finds, in the body,
// exactly the bytes taken for it, and that none of them is an object.
func FuzzPatched(f *testing.F) {
	for _, body := range []string{
		`{"IndicatorLED":"Lit", "Boot":{"Target":"Pxe","a/b~c":[1, 2]},"Empty":{}}`,
		`{"A":{"B":{"C":null}},"D":[{"E":1}]}`, `{"@odata.id":"/x"}`, `{"A":{"@odata.etag":"x"}}`,
		`{}`, `[]`, `{"A":1,"A":2}`, `{"A":1} {}`, `{"":{"":0}}`,
		`{"A":` + strings.Repeat(`{"A":`, 70) + "1" + strings.Repeat("}", 71),
	} {
		f.Add([]byte(body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		values, ok := patched(body)
		if !ok {
			return
		}
		if len(values) == 0 {
			t.Fatal("a body that sets nothing was taken")
		}
		at := -1
		for _, p := range values {
			s, err := jsondoc.Locate(body, p.Pointer)
			if err != nil || !bytes.Equal(body[s.Start:s.End], p.Value) {
				t.Fatalf("%q names %v, not the %d bytes taken for it", p.Pointer, err, len(p.Value))
			}
			if !jsontext.Value(p.Value).IsValid() || p.Value[0] == '{' {
				t.Fatalf("%q takes no one value, or an object", p.Pointer)
			}
			if s.Start <= at {
				t.Fatalf("%q is taken out of the body's order", p.Pointer)
			}
			at = s.Start
			for _, tok := range strings.Split(p.Pointer, "/") {
				if strings.HasPrefix(tok, "@odata.") {
					t.Fatalf("%q sets an OData annotation", p.Pointer)
				}
			}
		}
	})
}
