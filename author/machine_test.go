// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/tyto/ingest/importer"
)

func TestMachineStyles(t *testing.T) {
	t.Run("T-ROOST-022", func(t *testing.T) {
		readable := func(t *testing.T, style Map, body Map) error {
			t.Helper()
			doc := Map{{"apiVersion", "tyto/v1"}, {"kind", "Machine"}, {"family", "plain"}, {"platform", "p"},
				{"styles", Map{{"bmc", style}}},
				{"resources", List{Map{{"path", "/redfish/v1"}, {"style", "bmc"}, {"body", body}}}}}
			_, err := machinefile.Read(Emit(doc))
			return err
		}
		hs := func(kv ...string) []importer.Header {
			var out []importer.Header
			for i := 0; i < len(kv); i += 2 {
				out = append(out, importer.Header{Name: kv[i], Value: kv[i+1]})
			}
			return out
		}
		for _, c := range []struct {
			name string
			in   []importer.Header
			want string // a part of the style's text, or "!" and a part it lacks
		}{
			{"an upper case quoted ETag", hs("ETag", `"ABCDEF"`), "upper: true"},
			{"a weak quoted ETag", hs("ETag", `W/"abcd"`), "weak: true"},
			{"a weak ETag that is not quoted is left out", hs("ETag", "W/abcd", "Date", "d"), "!ETag"},
			{"an ETag that is no hex form is left out", hs("ETag", "zzz"), "!ETag"},
			{"a header the style fills", hs("Content-Length", "12", "Allow", "GET", "Date", "d"), "${length}"},
			{"a Link is the fill, not the first answer's schema", hs("Link", "</s/A.json>; rel=describedby"), "${link}"},
			{"a header that holds a fill is left out", hs("X-Odd", "${path}"), "!X-Odd"},
			{"a header of a name or value past the bound is left out", hs("X-Long", strings.Repeat("v", maxShort+1)), "!X-Long"},
			{"a short header is kept as written", hs("X-Short", "v"), "X-Short"},
			{"a header whose value is not UTF-8 is left out", hs("X-Odd", strings.Repeat("\x870", 100)), "!X-Odd"},
			{"a header whose short value is not UTF-8 is left out", hs("X-Odd", "\x87"), "!X-Odd"},
			{"a header whose name is not UTF-8 is left out", hs("X-\x87", "v"), "!X-"},
			{"a content type that is not UTF-8 is left out", hs("Content-Type", strings.Repeat("\x870", 100)), "!contentType"},
			{"a content type is kept", hs("Content-Type", "application/json"), "contentType: application/json"},
			{"of two ETags the first draws the style", hs("ETag", `"ab"`, "ETag", `"CDEF"`), "digits: 2"},
			{"an ETag after one left out is left out too", hs("ETag", "zzz", "ETag", `"ab"`), "!ETag"},
			{"of two content types the first is kept", hs("Content-Type", "application/json", "content-type", "text/html"),
				"!text/html"},
		} {
			t.Run(c.name, func(t *testing.T) {
				style := styleOf(c.in)
				text := string(Emit(style))
				absent, lacks := strings.CutPrefix(c.want, "!")
				if lacks == strings.Contains(text, absent) || !lacks && !strings.Contains(text, c.want) {
					t.Errorf("the style is\n%s\nwant %s", text, c.want)
				}
				if err := readable(t, style, Map{{"Id", "1"}}); err != nil {
					t.Errorf("the machine reader refuses the style: %v", err)
				}
			})
		}
		for _, c := range []struct{ name, value, want string }{
			{"an Allow is a resource's", "GET, PATCH", "GET, PATCH"},
			{"an Allow past the bound is left out", strings.Repeat("v", maxShort+1), ""},
			{"an Allow that is not UTF-8 is left out", "GET\x87", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				if got := allowOf(hs("Allow", c.value)); got != c.want {
					t.Errorf("allowOf = %q, want %q", got, c.want)
				}
			})
		}
		t.Run("a body nested as deep as a body may be is written as the machine reader reads it", func(t *testing.T) {
			deep := func(n int) string { return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n) }
			body, ok := object([]byte(deep(40)))
			if !ok {
				t.Fatal("a body of 40 levels is refused")
			}
			if err := readable(t, styleOf(nil), body); err != nil {
				t.Errorf("the machine reader refuses a body of 40 levels: %v", err)
			}
			if _, ok := object([]byte(deep(maxDepth + 1))); ok {
				t.Errorf("a body nested past %d levels is taken", maxDepth)
			}
			if body, ok := object([]byte(deep(maxDepth))); !ok || readable(t, styleOf(nil), body) != nil {
				t.Errorf("the deepest body the writer takes is refused by the machine reader")
			}
		})
		t.Run("a body that is the empty object is written as the machine reader reads it", func(t *testing.T) {
			if body, ok := object([]byte(`{}`)); !ok || readable(t, styleOf(nil), body) != nil {
				t.Error("a resource that answers {} is left out of the machine")
			}
		})
		t.Run("a body that gives a name twice is no object, as the machine reader would refuse it", func(t *testing.T) {
			if _, ok := object([]byte(`{"a": 1, "b": {"c": 1, "c": 2}}`)); ok {
				t.Error("a body that gives a name twice is taken")
			}
		})
	})
}

// FuzzStyle holds what a style is made of: whatever headers a BMC answers with, the same twice included, the machine
// reader takes the style written.
func FuzzStyle(f *testing.F) {
	for _, s := range [][4]string{{"ETag", `"ABCDEF"`, "Date", "d"}, {"ETag", `W/"ab"`, "Allow", "GET"},
		{"ETag", "W/ab", "X", "v"}, {"Allow", "GET", "X", "${path}"}, {"Content-Type", "application/json", "Content-Length", "1"},
		{"", "", "Date", "d"},
		{"ETag", "", "Date", "d"}, {"ETag", `"ab"`, "ETag", `"cd"`}, {"ETag", "zz", "etag", `"ab"`},
		{"Content-Type", "application/json", "content-type", "text/html"}} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	f.Fuzz(func(t *testing.T, name, value, name2, value2 string) {
		hs := []importer.Header{{Name: name, Value: value}, {Name: name2, Value: value2}}
		doc := Map{{"apiVersion", "tyto/v1"}, {"kind", "Machine"}, {"family", "plain"}, {"platform", "p"},
			{"styles", Map{{"bmc", styleOf(hs)}}},
			{"resources", List{Map{{"path", "/redfish/v1"}, {"style", "bmc"}, {"body", Map{{"Id", "1"}}}}}}}
		if _, err := machinefile.Read(Emit(doc)); err != nil && !bad(name, value) && !bad(name2, value2) {
			t.Fatalf("the machine reader refuses the style: %v", err)
		}
	})
}

// bad says whether a header is one the machine reader may refuse whatever the writer does, which is a name that is no
// header's: the writer does not check what a header is called.
func bad(name, value string) bool {
	return name == "" || strings.ContainsAny(name, " :\r\n\x00") || strings.ContainsAny(value, "\r\n\x00")
}
