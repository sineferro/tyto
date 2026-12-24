// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/importer"
)

// The answers no mark names are told apart by the shape of their tag, never by what it holds.
func TestTagShapes(t *testing.T) {
	t.Run("T-ROOST-138", func(t *testing.T) {
		const digits = "c0ffee0123456789"
		tagged := func(tags ...string) []answerer.Header {
			h := []answerer.Header{{Name: "Content-Type", Value: "application/json"}}
			for _, tag := range tags {
				h = append(h, answerer.Header{Name: "ETag", Value: tag})
			}
			return h
		}
		stated := map[string]profile.Marks{"bmc": {ETag: new(16)}, "far": {ETag: new(8)}, "none": {Bare: true}}
		for _, c := range []struct {
			name, want string
			tags       []string
		}{
			{"a count the marks state", "1 quoted hex of 16 digits, as the marks state, whose other headers do not agree",
				[]string{`"` + digits + `"`}},
			{"another controller's count", "1 quoted hex of 8 digits, as the marks state, whose other headers do not agree",
				[]string{`"` + digits[:8] + `"`}},
			{"a count no marks state", "1 quoted hex of 12 digits, which no marks state", []string{`"` + digits[:12] + `"`}},
			{"no quotes, at a count the marks state", "1 hex of 16 digits with no quotes", []string{digits}},
			{"one quote", "1 no hex", []string{`"` + digits}},
			{"weak", "1 weak", []string{`W/"` + digits + `"`}},
			{"two parts", "1 hex in parts", []string{`"` + digits[:8] + "-" + digits[8:] + `"`}},
			{"more digits than a mark states", "1 quoted hex of more than 64 digits, which no marks state", []string{`"` +
				strings.Repeat(digits, 5) + `"`}},
			{"no hex", "1 no hex", []string{`"` + digits + `-marker"`}},
			{"an empty tag", "1 no hex", []string{`""`}},
			{"two tags", "1 more than one", []string{`"` + digits + `"`, `"` + digits + `"`}},
			{"no tag", "1 none", nil},
		} {
			want := "by the shape of their ETag: " + c.want
			got := tagShapes([][]answerer.Header{tagged(c.tags...)}, stated)
			if got != want || strings.Contains(got, digits[:8]) {
				t.Errorf("%s: %q, want %q", c.name, got, want)
			}
		}
		t.Run("the most common shape first, and no more than a judgement holds", func(t *testing.T) {
			heads := [][]answerer.Header{tagged(), tagged(digits), tagged(digits), tagged(), tagged(digits), tagged(`W/"1"`)}
			want := "by the shape of their ETag: 3 hex of 16 digits with no quotes, 2 none, 1 weak"
			if got := tagShapes(heads, stated); got != want {
				t.Errorf("%q, want %q", got, want)
			}
			slices.Reverse(heads)
			if got := tagShapes(heads, stated); got != want {
				t.Errorf("read the other way %q, want %q", got, want)
			}
			for n := 1; n <= 12; n++ {
				heads = append(heads, tagged(strings.Repeat("a", n)), tagged(strings.Repeat("a", n)))
			}
			want = "by the shape of their ETag: 3 hex of 16 digits with no quotes"
			for _, n := range []string{"1", "10", "11", "12", "2", "3", "4"} {
				want += ", 2 hex of " + n + " digits with no quotes"
			}
			if got := tagShapes(heads, stated); got != want+", 13 of other shapes" {
				t.Errorf("%q, want eight shapes, the tied in order, and the count of the rest", got)
			}
		})
	})
}

func FuzzTagShapes(f *testing.F) {
	for _, tag := range []string{`"0123456789abcdef"`, `W/"1"`, "abc", `"a-1"`, `""`, `"`, "a:b.c", `"no hex"`, "W/"} {
		f.Add(tag)
	}
	said := regexp.MustCompile(`^by the shape of their ETag: 1 (weak|no hex|hex in parts|(quoted )?hex of ` +
		`(more than )?[0-9]{1,2} digits( with no quotes|, as the marks state, whose other headers do not agree|` +
		`, which no marks state))$`)
	f.Fuzz(func(t *testing.T, tag string) {
		head := []answerer.Header{{Name: "ETag", Value: tag}}
		if got := tagShapes([][]answerer.Header{head}, map[string]profile.Marks{"bmc": {ETag: new(16)}}); !said.MatchString(got) {
			t.Fatalf("a tag is told as %q, which is no shape of one", got)
		}
	})
}

// The documents of the Redfish service itself are told by whole segments of their path, and an answer there with a relay's
// tag, weak or beside another, is not one of them. A relay's other marks tell nothing there.
func TestUnnamed(t *testing.T) {
	t.Run("T-ROOST-144", func(t *testing.T) {
		const web, satellite, bmc = `"1a2b-3c4d"`, `"0123456789"`, `"0123456789abcdef"`
		marks := map[string]profile.Marks{"bmc": {ETag: new(16), Pragma: new(false)},
			"satellite": {ETag: new(10), Pragma: new(true)},
			"untagged":  {Bare: true, Pragma: new(true)}}
		for _, c := range []struct {
			path, tag string
			known     bool
		}{
			{"/redfish/v1/$metadata", web, true},
			{"/redfish/v1/odata", web, true},
			{"/redfish/v1/odata/", web, true},
			{"/redfish/v1/JsonSchemas", web, true},
			{"/redfish/v1/Schemas/Chassis.json", web, true},
			{"/redfish/v1/Registries/", web, true},
			{"/redfish/v1/Registries/Base/Base.json", web, true},
			{"/redfish/v1/Registries/Base", "", true},
			{"/redfish/v1/Registries/Base", bmc, true},
			{"/redfish/v1/Registries/Base", "0123456789ab", true},
			{"/redfish/v1/Registries/Base", satellite, false},
			{"/redfish/v1/Registries/Base", "W/" + satellite, false},
			{"/redfish/v1/Registries/Base", "W/" + bmc, true},
			{"/redfish/v1/RegistriesX", web, false},
			{"/redfish/v1/odata/x", web, false},
			{"/redfish/v1/Chassis/1/Registries", web, false},
			{"/redfish/v1/Chassis/1", web, false},
		} {
			r := importer.Resource{Path: c.path, Status: 200, Headers: []importer.Header{
				{Name: "Content-Type", Value: "application/json; charset=utf-8"}, {Name: "ETag", Value: c.tag}}}
			if c.tag == "" {
				r.Headers = r.Headers[:1]
			}
			want := 1
			if c.known {
				want = 0
			}
			open, known := unnamed([]importer.Resource{r}, marks)
			if len(open) != want || known != 1-want {
				t.Errorf("%s with the tag %s: %d open and %d known, want known %t", c.path, c.tag, len(open), known, c.known)
			}
		}
		twice := importer.Resource{Path: "/redfish/v1/odata", Status: 200, Headers: []importer.Header{
			{Name: "ETag", Value: web}, {Name: "etag", Value: satellite}}}
		if open, known := unnamed([]importer.Resource{twice}, marks); len(open) != 1 || known != 0 {
			t.Errorf("%d open and %d known of an answer whose second tag is a relay's, want it open", len(open), known)
		}
		named := importer.Resource{Path: "/redfish/v1/Registries", Status: 200, Controller: "satellite"}
		failed := importer.Resource{Path: "/redfish/v1/Registries", Status: 404}
		if open, known := unnamed([]importer.Resource{named, failed}, marks); len(open) != 0 || known != 0 {
			t.Errorf("%d open and %d known of an answer a mark names and a failure, want neither", len(open), known)
		}
	})
}
