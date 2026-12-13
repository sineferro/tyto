// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"encoding/json"
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func dropAll(string) bool { return true }

func TestWithoutETags(t *testing.T) {
	for in, c := range map[string]struct {
		out     string
		removed []string
	}{
		`{"a":1,"@odata.etag":"x","@odata.etag":"y"}`:           {`{"a":1}`, []string{"x", "y"}},
		`{"a":1,"@odata.etag":"x","b":2,"@odata.etag":"y"}`:     {`{"a":1,"b":2}`, []string{"x", "y"}},
		"{\r\n  \"a\": 1,\r\n  \"@odata.etag\": \"x\"\r\n}":     {"{\r\n  \"a\": 1\r\n}", []string{"x"}},
		`{"n":{"@odata.etag":"x"}}`:                             {`{"n":{}}`, []string{"x"}},
		`{"a":[{"@odata.etag":"x"},{"b":1,"@odata.etag":"y"}]}`: {`{"a":[{},{"b":1}]}`, []string{"x", "y"}},
		`{"@odata.etag" : "x" , "a":1}`:                         {`{"a":1}`, []string{"x"}},
		`{"a":"@odata.etag","b":["@odata.etag"]}`:               {`{"a":"@odata.etag","b":["@odata.etag"]}`, nil},
		`{"a":"1,2" , "@odata.etag":{"k":[1,{"@odata.etag":"q"}]}}`: {
			`{"a":"1,2" }`, []string{`{"k":[1,{"@odata.etag":"q"}]}`}},
		`{"a,b":1,"@odata.etag":"x"}`:                    {`{"a,b":1}`, []string{"x"}},
		`{"\u0040odata.etag":"x","a":1}`:                 {`{"a":1}`, []string{"x"}},
		`{"@odata\u002eetag":"x","a":1}`:                 {`{"a":1}`, []string{"x"}},
		`{"@Odata.ETag":"x","a":1}`:                      {`{"a":1}`, []string{"x"}},
		`{"Members@odata.etag":"x","@odata.etag@x":"y"}`: {`{"Members@odata.etag":"x","@odata.etag@x":"y"}`, nil},
		`{"a":1}`: {`{"a":1}`, nil},
	} {
		out, removed, ok := withoutETags([]byte(in), dropAll)
		if string(out) != c.out || !slices.Equal(removed, c.removed) || !ok || !json.Valid(out) {
			t.Errorf("withoutETags(%q) = %q, %q, %v; want %q, %q, true", in, out, removed, ok, c.out, c.removed)
		}
	}
	keep := `{"@odata.etag":"x","a":1,"@odata.etag":"y"}`
	if out, removed, _ := withoutETags([]byte(keep), func(v string) bool { return v == "y" }); string(out) !=
		`{"@odata.etag":"x","a":1}` || !slices.Equal(removed, []string{"y"}) {
		t.Errorf("dropping only y: %q, %q", out, removed)
	}
	if out, removed, _ := withoutETags([]byte(keep), func(v string) bool { return v == "x" }); string(out) !=
		`{"a":1,"@odata.etag":"y"}` || !slices.Equal(removed, []string{"x"}) {
		t.Errorf("dropping only x: %q, %q", out, removed)
	}
	if out, removed, _ := withoutETags([]byte(`{"@odata.etag":"x","@odata.etag":"y","@odata.etag":"z"}`),
		func(v string) bool { return v == "y" }); string(out) != `{"@odata.etag":"x","@odata.etag":"z"}` ||
		!slices.Equal(removed, []string{"y"}) {
		t.Errorf("dropping only the middle of three: %q, %q", out, removed)
	}
	for _, bad := range []string{`{"@odata.etag":"x"`, `{"a":1} x`, `{"a":1 /*x*/}`, "", " ",
		`{"@odata.etag":"x"} {"@odata.etag":"y","a":1}`} {
		if out, removed, ok := withoutETags([]byte(bad), dropAll); ok || string(out) != bad || removed != nil {
			t.Errorf("withoutETags(%q) = %q, %q, %v; want it as it was, not read", bad, out, removed, ok)
		}
	}
}

// TestWithoutETagsLinear holds the remover's work in step with the body by the bytes it allocates, which no load
// on the machine changes: one that copied the body for each member it cut allocated the body once per member.
func TestWithoutETagsLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"Members":[`)
	for i := range 4000 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"@odata.etag":"W/\"12345678\"","Name":"padding padding padding","Id":1}`)
	}
	b.WriteString(`]}`)
	doc := []byte(b.String())
	allocated := uint64(math.MaxUint64)
	for range 3 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		withoutETags(doc, dropAll)
		runtime.ReadMemStats(&after)
		allocated = min(allocated, after.TotalAlloc-before.TotalAlloc)
	}
	if limit := 16 * uint64(len(doc)); allocated > limit {
		t.Errorf("removing 4000 members of a %d-byte body allocated %d bytes, over %d", len(doc), allocated, limit)
	}
}

func FuzzWithoutETags(f *testing.F) {
	for _, s := range []string{`{"a":1,"@odata.etag":"x","@odata.etag":"y"}`, `{"@odata.etag":"x","@odata.etag":"y","b":2}`,
		"{\r\n  \"a\": 1,\r\n  \"@odata.etag\": \"x\"\r\n}", `{"a":[{"@odata.etag":"x"},{"b":1,"@odata.etag":"y"}]}`,
		`{"\u0040odata.etag":"x","a":1}`, `[1,{"@odata.etag":{"@odata.etag":2}}]`, `"x"`,
		`{"@odata.etag":"a","@odata.etag":"b","@odata.etag":"c"}`} {
		f.Add([]byte(s), uint64(0b101))
	}
	f.Fuzz(func(t *testing.T, doc []byte, mask uint64) {
		out, removed, ok := withoutETags(doc, dropAll)
		if !ok {
			if string(out) != string(doc) || removed != nil {
				t.Fatalf("a document not read changed: %q", out)
			}
			return
		}
		if !json.Valid(out) {
			t.Fatalf("%q became %q, not JSON", doc, out)
		}
		again, more, _ := withoutETags(out, dropAll)
		if string(again) != string(out) || len(more) != 0 {
			t.Fatalf("%q still holds a member: %q", out, more)
		}
		if len(removed) == 0 && string(out) != string(doc) {
			t.Fatalf("%q changed with nothing removed: %q", doc, out)
		}
		// Whichever members a caller drops, the body stays JSON and loses those alone.
		k := 0
		some, dropped, _ := withoutETags(doc, func(string) bool {
			k++
			return mask&(1<<(k%64)) != 0
		})
		if !json.Valid(some) {
			t.Fatalf("%q dropping by %b became %q, not JSON", doc, mask, some)
		}
		if _, left, _ := withoutETags(some, dropAll); len(left)+len(dropped) != len(removed) {
			t.Fatalf("%q dropping by %b left %d of %d members, %d dropped", doc, mask, len(left), len(removed), len(dropped))
		}
	})
}

func TestEntityTags(t *testing.T) {
	for v, want := range map[string][]string{
		`"com,ma12345"`:            {"com,ma12345"},
		`W/"a", "b,c" ,W/"d"`:      {"a", "b,c", "d"},
		`*`:                        nil,
		`W/"x"`:                    {"x"},
		`"unterminated, still one`: {`"unterminated, still one`},
	} {
		if got := entityTags(v); !slices.Equal(got, want) {
			t.Errorf("entityTags(%q) = %q, want %q", v, got, want)
		}
	}
	for name, want := range map[string]bool{"If-None-Match": true, "if-match": true, "If-Range": true,
		"If-Modified-Since": false} {
		if conditional(name) != want {
			t.Errorf("conditional(%q) = %v", name, !want)
		}
	}
}
