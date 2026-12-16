// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

// headsFam states an error head for two forms of the BMC, one of them empty, and one for a relayed controller.
const headsFam = `defaults:
  errors:
    heads:
      redfish:
        value: [[Content-Type, application/json], [OData-Version, "4.0"], [Content-Length, "0"], [Date, ""]]
        from: capture
      page: {value: [], from: manual}
  relays:
    rly:
      errors:
        heads: {empty: {value: [[X-Relay, "1"], [Cache-Control, no-store]], from: manual}}
`

func TestErrorHeads(t *testing.T) {
	t.Run("the heads are read by form, each header in order, for the BMC and a relayed controller",
		func(t *testing.T) {
			table, err := famOf(head + headsFam)
			if err != nil {
				t.Fatal(err)
			}
			p := table.Defaults["fam"]
			want := map[profile.Form]profile.Value[[][]string]{
				profile.Redfish: {V: [][]string{{"Content-Type", "application/json"}, {"OData-Version", "4.0"},
					{"Content-Length", "0"}, {"Date", ""}}, From: profile.Capture},
				profile.Page: {V: [][]string{}, From: profile.Manual},
			}
			if got := p.Errors.Heads; !reflect.DeepEqual(got, want) {
				t.Errorf("Heads = %+v, want %+v", got, want)
			}
			rly := map[profile.Form]profile.Value[[][]string]{
				profile.Empty: {V: [][]string{{"X-Relay", "1"}, {"Cache-Control", "no-store"}}, From: profile.Manual}}
			if got := p.Relays["rly"].Errors.Heads; !reflect.DeepEqual(got, rly) {
				t.Errorf("the relayed controller's Heads = %+v, want %+v", got, rly)
			}
		})
	t.Run("a head not from the capture is listed by its form, as its header names", func(t *testing.T) {
		table, err := famOf(head + headsFam)
		if err != nil {
			t.Fatal(err)
		}
		var rows []profile.Sourced
		for _, s := range table.Defaults["fam"].Sourced(profile.Scope{Relays: []string{"rly"}}) {
			if strings.Contains(s.Name, "error head") {
				rows = append(rows, s)
			}
		}
		want := []profile.Sourced{{Name: "page error head", Value: "no headers", From: profile.Manual},
			{Name: "relayed empty error head", Value: "X-Relay, Cache-Control", From: profile.Manual, Controller: "rly"}}
		if !reflect.DeepEqual(rows, want) {
			t.Errorf("rows %+v, want %+v", rows, want)
		}
	})
	t.Run("a family that states none has none", func(t *testing.T) {
		table, err := famOf(head)
		if err != nil {
			t.Fatal(err)
		}
		if got := table.Defaults["fam"].Errors.Heads; len(got) != 0 {
			t.Errorf("Heads = %+v, want none", got)
		}
	})
	tooMany := slices.Repeat([]string{"[X-A, b]"}, 65)
	const framed = "is not a valid family: an error head of over 64 headers, or with one the node frames or that names one " +
		"resource"
	for _, c := range []struct{ name, heads, said string }{
		{"a form tyto has none of", "{html: {value: [], from: manual}}", "has a value of the wrong type"},
		{"a header that is not a pair", "{page: {value: [[X-A]], from: manual}}",
			"is not a valid family: a header that is not a name and a value on one line"},
		{"a header name that is no token", "{page: {value: [['X A', b]], from: manual}}",
			"is not a valid family: a header that is not a name and a value on one line"},
		{"a header value over two lines", "{page: {value: [[X-A, \"b\\r\\nX-B: c\"]], from: manual}}",
			"is not a valid family: a header that is not a name and a value on one line"},
		{"a header value holding a NUL", "{page: {value: [[X-A, \"b\\0\"]], from: manual}}",
			"is not a valid family: a header that is not a name and a value on one line"},
		{"over 64 headers", "{page: {value: [" + strings.Join(tooMany, ", ") + "], from: manual}}", framed},
		{"a Transfer-Encoding", "{redfish: {value: [[transfer-encoding, chunked]], from: manual}}", framed},
		{"an ETag", "{redfish: {value: [[ETag, '\"1\"']], from: manual}}", framed},
		{"an Allow", "{redfish: {value: [[Allow, GET]], from: manual}}", framed},
		{"a Link", "{redfish: {value: [[LINK, '</x>']], from: manual}}", framed},
		{"a head without its source", "{page: {value: []}}", "is not a valid family: a value without its source"},
	} {
		t.Run(c.name+" is refused, for the BMC and a relayed controller", func(t *testing.T) {
			_, err := famOf(head + "defaults: {errors: {heads: " + c.heads + "}}\n")
			refusedAs(t, err, c.said)
			_, err = famOf(head + "defaults: {relays: {rly: {errors: {heads: " + c.heads + "}}}}\n")
			refusedAs(t, err, c.said)
		})
	}
	t.Run("64 headers, and those the node fills in, are taken", func(t *testing.T) {
		at64 := strings.Join(slices.Repeat([]string{"[X-A, b]"}, 63), ", ") + ", [Content-Length, '0']"
		if _, err := famOf(head + "defaults: {errors: {heads: {page: {value: [" + at64 + "], from: manual}}}}\n"); err != nil {
			t.Errorf("64 headers: %v", err)
		}
	})
}
