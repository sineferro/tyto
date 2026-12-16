// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
)

const quoteMark = "TytoQuoteMark"

// selectName is what a selected name may be: printable text with no comma; a + is itself, not a space.
var selectName = regexp.MustCompile(`^[^\x00-\x1f\x7f,]+$`)

func queryCount(n int) *int { return &n }

// readQueries are query strings and what they read as.
var readQueries = []struct {
	raw  string
	want redfish.Query
}{
	{"", redfish.Query{}},
	{"$expand=.($levels=1)", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 1}}},
	{"%24expand=.(%24levels%3D2)", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 2}}},
	{"$expand=.", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 1}}},
	{"$expand=*", redfish.Query{Expand: &redfish.Expand{Kind: '*', Levels: 1}}},
	{"$expand=~($levels=3)", redfish.Query{Expand: &redfish.Expand{Kind: '~', Levels: 3}}},
	{"$expand=.($levels=0)", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 0}}},
	{"$expand=.($levels=10)", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 10}}},
	{"$select=Id", redfish.Query{Select: []string{"Id"}}},
	{"$select=Name,Id", redfish.Query{Select: []string{"Name", "Id"}}},
	{"%24select=Id%2CName", redfish.Query{Select: []string{"Id", "Name"}}},
	{"$top=2&$skip=1", redfish.Query{Top: queryCount(2), Skip: queryCount(1)}},
	{"$skip=0", redfish.Query{Skip: queryCount(0)}},
	{"$top=9223372036854775807", redfish.Query{Top: queryCount(1<<63 - 1)}},
	{"only", redfish.Query{Only: true}},
	{"only&$select=Id", redfish.Query{Only: true, Select: []string{"Id"}}},
	{"$filter=Id%20eq%201", redfish.Query{Unknown: true}},
	{"$excerpt", redfish.Query{Unknown: true}},
	{"$Expand=.", redfish.Query{Unknown: true}},
	{"$TOP=1", redfish.Query{Unknown: true}},
	{"tyto=1", redfish.Query{}},
	{"ONLY", redfish.Query{}},
	{"tyto=1&tyto=2", redfish.Query{}},
	{"tyto=%24top%3D1", redfish.Query{}},
	{"tyto=%26%24top%3D1", redfish.Query{}},
	{"%2524top=1", redfish.Query{}},
	{"$expand=.%28%24levels%3D2%29", redfish.Query{Expand: &redfish.Expand{Kind: '.', Levels: 2}}},
	{"$select=Status/Health", redfish.Query{Select: []string{"Status/Health"}}},
	{"$select=@odata.etag,Members", redfish.Query{Select: []string{"@odata.etag", "Members"}}},
	{"$top=007", redfish.Query{Top: queryCount(7)}},
	{"$select=a+b", redfish.Query{Select: []string{"a+b"}}},
}

// unreadQueries are query strings that cannot be read.
var unreadQueries = []string{
	"$top=-1", "$top=abc", "$top=", "$top", "$top=1.5", "$top=%2B1", "$top=1e3", "$top=99999999999999999999999",
	"$skip=-1", "$top=1&$top=2", "$top=1&$top=1", "%24top=1&$top=1", "only&only", "only=1", "only=",
	"$expand=", "$expand=Foo", "$expand=..", "$expand=.(", "$expand=.($levels=1", "$expand=.($levels=)",
	"$expand=.($levels=-1)", "$expand=.($levels=x)", "$expand=.($levels=99999999999999999999)",
	"$expand=.(($levels=1))", "$expand=.($levels=1;$select=Id)", "$expand=.($levels=1)x", "$expand=.&$expand=*",
	"$expand=." + strings.Repeat("(", 10000) + strings.Repeat(")", 10000),
	"$select=", "$select=Id,,Name", "$select=,Id", "$select=Id%00", "$select=I%0Ad", "$select=%ff",
	"%2", "%zz", "tyto=%zz", "$top=1%00",
	"$top=+1", "$select=%C3%28", "$top=1;$skip=1", "$top=1%26$skip=1", "%24top%3D1",
	"&$top=1", "$top=1&", "$top=1&&$skip=1", "=1", "$expand=.()", "$select=Id,Id", "$top=0x10", "$top=%201",
	"$top=1%20", "$top=%D9%A1", "$expand=.($levels=01)", "$expand=.($levels=00)", "$expand=*($levels=007)",
}

func TestParseQuery(t *testing.T) {
	t.Run("a query reads as its parameters", func(t *testing.T) {
		for _, c := range readQueries {
			got, err := redfish.ParseQuery(c.raw)
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("ParseQuery(%q) = %+v, %v; want %+v", c.raw, got, err, c.want)
			}
		}
	})
	t.Run("a query that cannot be read is refused in fixed words", func(t *testing.T) {
		for _, raw := range unreadQueries {
			for _, planted := range []string{raw + "&tyto=" + quoteMark, quoteMark + "=1&" + raw} {
				_, err := redfish.ParseQuery(planted)
				if !errors.Is(err, redfish.ErrQuery) || err.Error() != redfish.ErrQuery.Error() {
					t.Errorf("ParseQuery(%.80q) = %v, want ErrQuery", planted, err)
				}
			}
		}
	})
	t.Run("a query at the line cap reads in work bounded by its length", func(t *testing.T) {
		long := strings.Repeat("tyto=1&", (64<<10)/7) + "$top=1"
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got, err := redfish.ParseQuery(long)
		runtime.ReadMemStats(&after)
		if err != nil || got.Top == nil || *got.Top != 1 {
			t.Errorf("the long query reads as %+v, %v; want $top=1", got, err)
		}
		if spent := after.TotalAlloc - before.TotalAlloc; spent > 16*uint64(len(long)) {
			t.Errorf("reading %d bytes allocated %d", len(long), spent)
		}
		if _, err := redfish.ParseQuery(strings.Repeat("$select=Id&", 64<<10/11)); !errors.Is(err, redfish.ErrQuery) {
			t.Errorf("a long run of one parameter repeated reads: %v", err)
		}
	})
	t.Run("a $select names at most 256 properties, each once", func(t *testing.T) {
		got, err := redfish.ParseQuery("$select=" + strings.Join(distinctNames(selectCap), ","))
		if err != nil || len(got.Select) != selectCap {
			t.Errorf("%d names read as %d, %v; want all of them", selectCap, len(got.Select), err)
		}
		for _, raw := range []string{"$select=" + strings.Join(distinctNames(selectCap+1), ","),
			"$select=" + strings.Join(distinctNames(selectCap-1), ",") + ",n0"} {
			if _, err := redfish.ParseQuery(raw); !errors.Is(err, redfish.ErrQuery) {
				t.Errorf("a $select of %d names, the last %q, reads: %v", strings.Count(raw, ",")+1, raw[len(raw)-4:], err)
			}
		}
	})
	t.Run("a $select name holds at most 16 path segments", func(t *testing.T) {
		at := strings.Repeat("a/", segmentCap-1) + "x"
		if got, err := redfish.ParseQuery("$select=Id," + at); err != nil || len(got.Select) != 2 {
			t.Errorf("a name of %d segments reads as %+v, %v; want it", segmentCap, got, err)
		}
		if _, err := redfish.ParseQuery("$select=Id,a/" + at); !errors.Is(err, redfish.ErrQuery) {
			t.Errorf("a name of %d segments reads: %v", segmentCap+1, err)
		}
	})
	t.Run("a $select at the line cap is refused in work bounded by its length", func(t *testing.T) {
		long := "$select=" + strings.Join(distinctNames(16<<10), ",")
		var err error
		used := spent(func() { _, err = redfish.ParseQuery(long) })
		if !errors.Is(err, redfish.ErrQuery) {
			t.Errorf("%d names read: %v", 16<<10, err)
		}
		if used > 16*uint64(len(long)) {
			t.Errorf("refusing %d bytes of names allocated %d", len(long), used)
		}
	})
}

// selectCap is the most names one $select may give.
const selectCap = 256

const segmentCap = 16

// distinctNames are n property names, no two alike.
func distinctNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "n" + strconv.Itoa(i)
	}
	return out
}

// rendered is q written back as a query string, for the fuzz target's round trip.
func rendered(q redfish.Query) string {
	var parts []string
	if q.Expand != nil {
		parts = append(parts, "$expand="+string(q.Expand.Kind)+"($levels="+strconv.Itoa(q.Expand.Levels)+")")
	}
	if q.Select != nil {
		names := make([]string, len(q.Select))
		for i, n := range q.Select {
			names[i] = escapedName(n)
		}
		parts = append(parts, "$select="+strings.Join(names, ","))
	}
	if q.Top != nil {
		parts = append(parts, "$top="+strconv.Itoa(*q.Top))
	}
	if q.Skip != nil {
		parts = append(parts, "$skip="+strconv.Itoa(*q.Skip))
	}
	if q.Only {
		parts = append(parts, "only")
	}
	return strings.Join(parts, "&")
}

// escapedName is a selected name with every byte a query string gives meaning to percent-encoded.
func escapedName(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("._-~@#/", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func FuzzParseQuery(f *testing.F) {
	for _, c := range readQueries {
		f.Add(c.raw)
	}
	for _, raw := range unreadQueries {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := redfish.ParseQuery(raw)
		if err != nil {
			if !errors.Is(err, redfish.ErrQuery) || err.Error() != redfish.ErrQuery.Error() {
				t.Fatalf("ParseQuery refused with %v, want ErrQuery alone", err)
			}
			return
		}
		if e := q.Expand; e != nil && (e.Levels < 0 || !strings.ContainsRune(".~*", rune(e.Kind))) {
			t.Fatalf("an expand of %+v", *e)
		}
		if q.Top != nil && *q.Top < 0 || q.Skip != nil && *q.Skip < 0 {
			t.Fatalf("a negative count read from %q", raw)
		}
		if len(q.Select) > selectCap {
			t.Fatalf("%d names selected, past the cap", len(q.Select))
		}
		seen := map[string]bool{}
		for _, name := range q.Select {
			if !selectName.MatchString(name) || !utf8.ValidString(name) || seen[name] || strings.Count(name, "/") >= segmentCap {
				t.Fatalf("a selected name %q in %q", name, q.Select)
			}
			seen[name] = true
		}
		if q.Unknown {
			return
		}
		again, err := redfish.ParseQuery(rendered(q))
		if err != nil || !reflect.DeepEqual(again, q) {
			t.Fatalf("%q reads as %+v, written back as %q it reads as %+v, %v", raw, q, rendered(q), again, err)
		}
	})
}

func TestCanonicalQuery(t *testing.T) {
	key := func(raw string) string {
		k, ok := redfish.CanonicalQuery(raw)
		if !ok {
			t.Fatalf("CanonicalQuery(%q) refused a readable query", raw)
		}
		return k
	}
	for _, same := range [][2]string{{"$skip=1&$top=2", "$top=2&$skip=1"}, {"%24skip=1", "$skip=1"}, {"", ""}} {
		if key(same[0]) != key(same[1]) {
			t.Errorf("%q and %q are two queries, want one", same[0], same[1])
		}
	}
	for _, other := range [][2]string{{"$skip=1", "$skip=2"}, {"only", "only="}, {"$top=1&$top=1", "$top=1"}} {
		if key(other[0]) == key(other[1]) {
			t.Errorf("%q and %q are one query, want two", other[0], other[1])
		}
	}
	for _, raw := range []string{"$skip=%zz", "a=%00", "%0a=1"} {
		if _, ok := redfish.CanonicalQuery(raw); ok {
			t.Errorf("CanonicalQuery(%q) read it, want it refused", raw)
		}
	}
}
