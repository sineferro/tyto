// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json/jsontext"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
)

func TestLocated(t *testing.T) {
	host := func(v ...string) []wire.Header {
		var hs []wire.Header
		for _, h := range v {
			hs = append(hs, wire.Header{Name: "Host", Value: h})
		}
		return hs
	}
	for _, c := range []struct {
		path, query string
		head        []wire.Header
		want        string
	}{
		{"/redfish/v1", "$select=Id", host("bmc"), "https://bmc/redfish/v1/?$select=Id"},
		{"/redfish/v1/", "only", host("10.0.0.1:443"), "https://10.0.0.1:443/redfish/v1/?only"},
		{"/a", "x=%0d%0a", host("[::1]"), "https://[::1]/a/?x=%0d%0a"},
		{"/a", "x=\xff\"<> {}|\\^`", host("bmc"), "https://bmc/a/?x=%FF%22%3C%3E%20%7B%7D%7C%5C%5E%60"},
		{"/a", "", host("bmc"), "https://bmc/a/"},
		{"/a", "q", host("bmc/x"), "https:///a/?q"}, {"/a", "q", host("a@b"), "https:///a/?q"},
		{"/a", "q", host("b mc"), "https:///a/?q"}, {"/a", "q", host("bmc", "bmc"), "https:///a/?q"},
		{"/a", "q", nil, "https:///a/?q"},
		{"@evil.example/x", "q", host("bmc"), "https://bmc/@evil.example/x/?q"},
		{"//evil.example/x", "q", nil, "https:///evil.example/x/?q"}, {"", "q", host("bmc"), "https://bmc/?q"},
	} {
		if got := located("https://", &Request{Path: c.path, RawQuery: c.query, Header: c.head}); got != c.want {
			t.Errorf("located(%q, %q, %v) = %q, want %q", c.path, c.query, c.head, got, c.want)
		}
	}
}

func FuzzLocated(f *testing.F) {
	f.Add("/redfish/v1", "$select=Id", "bmc")
	f.Add("/a", "x=\xff\"<>", "[::1]:443")
	f.Add("/a/", "", "a@b")
	f.Add("@evil.example/x", "q", "bmc")
	f.Add("//evil.example", "", "")
	f.Fuzz(func(t *testing.T, path, query, host string) {
		got := located("https://", &Request{Path: path, RawQuery: query, Header: []wire.Header{{Name: "Host", Value: host}}})
		rest, ok := strings.CutPrefix(got, "https://")
		h, after, _ := strings.Cut(rest, "/")
		if !ok || strings.ContainsFunc(got, func(r rune) bool { return r <= 0x20 || r >= 0x7f }) ||
			strings.ContainsAny(h, "?#@") || strings.HasPrefix(after, "/") || !strings.Contains(rest, "/") {
			t.Fatalf("located(%q, %q, host %q) = %q", path, query, host, got)
		}
	})
}

// selections are bodies, names selected and, with paths and without, what is kept.
var selections = []struct {
	body          string
	names         []string
	paths, nopath string
}{
	{`{"@odata.id":"/a","Id":"1","Status":{"Health":"OK","State":"Enabled"},"Name":"n"}`, []string{"Status/Health"},
		`{"@odata.id":"/a","Status":{"Health":"OK"}}`, `{"@odata.id":"/a"}`},
	{`{"@odata.id":"/a","Status":{"Health":"OK","State":"Enabled"}}`, []string{"Status/Health", "Status"},
		`{"@odata.id":"/a","Status":{"Health":"OK","State":"Enabled"}}`,
		`{"@odata.id":"/a","Status":{"Health":"OK","State":"Enabled"}}`},
	{`{"A":{"B":{"C":1,"D":2},"@odata.id":"/x"},"E":3}`, []string{"A/B/D", "E"}, `{"A":{"B":{"D":2}},"E":3}`, `{"E":3}`},
	{`{"Id":"1","Status":{"Health":"OK"}}`, []string{"Id/x", "Status/Absent"}, `{}`, `{}`},
	{`{"a/b":1,"a":{"b":2}}`, []string{"a/b"}, `{"a":{"b":2}}`, `{"a/b":1}`},
}

func TestSelected(t *testing.T) {
	for _, c := range selections {
		for paths, want := range map[bool]string{true: c.paths, false: c.nopath} {
			if got, err := selected([]byte(c.body), c.names, paths, true); err != nil || string(got) != want {
				t.Errorf("selected(%s, %q, paths %v) = %s, %v; want %s", c.body, c.names, paths, got, err, want)
			}
		}
	}
	if _, err := selected([]byte(`{"a":1,"a":2}`), []string{"a"}, true, true); err == nil {
		t.Error("a body with a name given twice is selected from")
	}
}

// A select reads its body once, whatever the depth of the path it names.
func TestSelectedOnce(t *testing.T) {
	const depth = 60
	var b strings.Builder
	for range depth {
		b.WriteString(`{"p":"` + strings.Repeat("p", 1<<10) + `","a":`)
	}
	b.WriteString(`{"x":1,"big":"` + strings.Repeat("x", 4<<20) + `"}` + strings.Repeat("}", depth))
	body := []byte(b.String())
	name := strings.Repeat("a/", depth) + "x"
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := selected(body, []string{name}, true, true)
	runtime.ReadMemStats(&after)
	if want := strings.Repeat(`{"a":`, depth) + `{"x":1}` + strings.Repeat("}", depth); err != nil || string(got) != want {
		t.Fatalf("selected = %.200s, %v; want %.200s", got, err, want)
	}
	if spent := after.TotalAlloc - before.TotalAlloc; spent > uint64(len(body))/4 {
		t.Errorf("selecting %d levels deep in %d bytes allocated %d", depth, len(body), spent)
	}
}

func FuzzSelected(f *testing.F) {
	for _, c := range selections {
		f.Add([]byte(c.body), strings.Join(c.names, ","), true)
	}
	f.Fuzz(func(t *testing.T, body []byte, names string, paths bool) {
		got, err := selected(body, strings.Split(names, ","), paths, true)
		if err != nil {
			if _, merr := jsondoc.Members(body); merr == nil {
				t.Fatalf("%.80q refused, though it reads: %v", body, err)
			}
			return
		}
		if !jsontext.Value(got).IsValid() || len(got) > len(body)+2 {
			t.Fatalf("%.80q selected as %.80q", body, got)
		}
		if bytes.Equal(got, []byte("{}")) {
			return
		}
		ms, err := jsondoc.Members(got)
		if err != nil {
			t.Fatalf("the selection %.80q does not read: %v", got, err)
		}
		for _, m := range ms {
			if !strings.HasPrefix(m.Name, "@odata.") && !strings.Contains(","+names+",", ","+m.Name+",") &&
				(!paths || !strings.Contains(","+names, ","+m.Name+"/")) {
				t.Fatalf("%q kept, not named in %q", m.Name, names)
			}
		}
	})
}
