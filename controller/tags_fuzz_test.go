// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/libhootl/encoding/jsondoc"
)

// FuzzBodyTag holds the rewrites of the tag a body repeats to JSON: a body that is one object keeps every other member
// as it was, gets the fresh tag where it held one and none where it held none, or loses it whole.
func FuzzBodyTag(f *testing.F) {
	for _, body := range []string{`{"A":1,"@odata.etag":"\"x\""}`, `{"@odata.etag":"x","A":1}`, `{"@odata.etag":"W/\"x\""}`,
		`{"A":1}`, "{ \"@odata.etag\" : \"x\" ,\n \"B\" : [1] }", `{"A":{"@odata.etag":"inner"},"B":2}`, `{}`, `[1]`} {
		f.Add(body, `"fresh"`)
	}
	f.Fuzz(func(t *testing.T, body, fresh string) {
		var was map[string]any
		// A body strict JSON refuses is served as it was captured, and a fresh tag is hex digits, quoted, so text.
		if _, err := jsondoc.Members([]byte(body)); err != nil || json.Unmarshal([]byte(body), &was) != nil ||
			!utf8.ValidString(fresh) {
			return
		}
		_, held := was["@odata.etag"]
		want := map[string]any{}
		for k, v := range was {
			if k != "@odata.etag" {
				want[k] = v
			}
		}
		var gone, tagged map[string]any
		if err := json.Unmarshal(withoutMember([]byte(body), tagName), &gone); err != nil || !reflect.DeepEqual(gone, want) {
			t.Fatalf("withoutMember(%q) = %v (%v), want %v", body, gone, err, want)
		}
		if err := json.Unmarshal(repeated([]byte(body), fresh), &tagged); err != nil {
			t.Fatalf("repeated(%q) is no JSON: %v", body, err)
		}
		tag, has := tagged["@odata.etag"]
		delete(tagged, "@odata.etag")
		if has != held || held && tag != fresh || !reflect.DeepEqual(tagged, want) {
			t.Fatalf("repeated(%q, %q) = %v under %v, want %v under the fresh tag where it held one", body, fresh, tagged,
				tag, want)
		}
	})
}
