// SPDX-License-Identifier: BSD-3-Clause

package replica

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/machine"
)

// A host found in any string is an address standing in it, at a URL's authority, and nothing past its path.
func FuzzURLHost(f *testing.F) {
	for _, s := range []string{"http://9.8.7.6:8080/media/boot.iso", "192.0.2.7/share/x.iso", "https://user@[2001:db8::7]/x",
		"http://example.com/9.8.7.5/x", "build 9.8.7.4 ok", "/redfish/v1/Systems/9.8.7.3", "9.8.7.2:443",
		"http://9.8.7.1x/x", "http://[2001:db8::8]x/y", "http://2001:db8::9/y", "", "://", "a://[", "x@y@1.2.3.4/z"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		start, end, ok := urlHost(v)
		if !ok {
			if start != 0 || end != 0 {
				t.Fatalf("no host, but a span %d..%d", start, end)
			}
			return
		}
		if start < 0 || start >= end || end > len(v) {
			t.Fatalf("span %d..%d of %d bytes", start, end, len(v))
		}
		if _, suffix, _, parsed := identity.ParseAddr(v[start:end]); !parsed || suffix != "" {
			t.Fatal("the host found is no bare address")
		}
		path := strings.IndexAny(v[min(start, len(v)):], "/?#")
		if path >= 0 && start+path < end {
			t.Fatal("the host found runs past the authority")
		}
		if again, againEnd, _ := urlHost(v); again != start || againEnd != end {
			t.Fatal("two reads disagree")
		}
	})
}

// What a replica rewrites stays what it was: JSON stays JSON, of the same members and kinds, and what it cannot read as JSON
// does not fail it.
func FuzzSweep(f *testing.F) {
	for _, s := range []string{`{"SerialNumber":400718,"A":"SN-004217"}`, `{"SerialNumber":[400718,4.0e2,-1]}`,
		`{"A":"\u0053N-004217 \/","HostName":"at pacific"}`, `{"@odata.etag":"W/\"SN-004217\""}`, `[400718]`,
		`SN-004217 at 10.1.2.3`,
		`{"A":"MAC 025A3CAABBCC","B":"http://9.8.7.6/x"}`, `{"SerialNumber":400718,"SerialNumber":"400718"}`, ``} {
		f.Add([]byte(s))
	}
	r := sweeper()
	kinds := func(body []byte) (string, bool) {
		var out strings.Builder
		d := json.NewDecoder(bytes.NewReader(body))
		d.UseNumber()
		for {
			switch tok, err := d.Token(); v := tok.(type) {
			case nil:
				if err != nil {
					return out.String(), json.Valid(body)
				}
				out.WriteString("null ")
			case json.Delim:
				out.WriteString(v.String())
			default:
				fmt.Fprintf(&out, "%T ", v)
			}
		}
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		was, valid := kinds(body)
		if now, still := kinds(r.sweep(body)); valid && (!still || now != was) {
			t.Fatalf("a body of %d bytes was JSON of the shape %q and is %q, valid %v", len(body), was, now, still)
		}
	})
}

// A replica rewrites no path of a header's value, whatever the value is.
func FuzzHead(f *testing.F) {
	for _, s := range []string{"SN-004217", "/a/SN-004217", `</a/SN-004217>; rel="up", <https://bmc-07.lab/SN-004217>`,
		"0; url=https://9.8.7.6?x=/SN-004217", `at="/SN-004217" SN-004217`, "=//SN-004217", ""} {
		f.Add(s)
	}
	r := sweeper()
	paths := func(v string) []string {
		var out []string
		for _, m := range located.FindAllStringSubmatchIndex(v, -1) {
			out = append(out, v[max(m[3], m[4]):m[1]])
		}
		return out
	}
	f.Fuzz(func(t *testing.T, v string) {
		got := r.head([]importer.Header{{Name: "X-Any", Value: v}})[0].Value
		if was, now := paths(v), paths(got); !slices.Equal(now, was) {
			t.Fatalf("a header of %d bytes held the paths %q and holds %q", len(v), was, now)
		}
	})
}

// Any serial number that may be stated comes back as itself from each string of a body, however the capture escapes the old
// one there, and the entity tag's header says what the body does.
func FuzzStated(f *testing.F) {
	for _, s := range []string{"Real-7", `AB"C\D7`, `\`, `"`, `SN/43\u00e8-17"x`, "SN/42\u00e8-17\"x", "SN/42\u00a9-17\"x",
		"/a/b", "<&>\u2028",
		"\U0001f600", " a b ", "A\nB", "\x7f", "\u0085", "42", "\\u0041", strings.Repeat("x", 100)} {
		f.Add(s)
	}
	serial, was := statekey.Serial("nic1"), "SN/42\u00e9-17\"x"
	parts := machine.PartsOf(&platform.Hardware{}, map[statekey.Key]machine.Value{serial: {Text: was}})
	written := []string{"SN/42\u00e9-17\\\"x", `SN\/42\u00e9-17\"x`, `\u0053N\u002f42\u00E9-17\u0022x`}
	body := `{"SerialNumber":"` + strings.Join(written, `","B":"`) + `","@odata.etag":"W/\"` + written[0] + `\""}`
	s := single{r: importer.Resource{Path: "/p", Status: 200, Body: []byte(body),
		Headers: []importer.Header{{Name: "ETag", Value: `W/"` + was + `"`}}}}
	f.Fuzz(func(t *testing.T, text string) {
		if parts.Check(serial, text) != nil {
			return
		}
		views, err := Draw(s, Nodes{First: 1, Count: 1, Parts: parts,
			Stated: map[int]map[statekey.Key]string{1: {serial: text}}})
		if err != nil {
			t.Fatal(err)
		}
		r, text := views[0].Store.Resources()[0], strings.Trim(text, " ")
		var got []string
		d := json.NewDecoder(bytes.NewReader(r.Body))
		for {
			tok, err := d.Token()
			if err != nil {
				break
			}
			if v, ok := tok.(string); ok {
				got = append(got, v)
			}
		}
		tag := `W/"` + text + `"`
		want := []string{"SerialNumber", text, "B", text, "B", text, "@odata.etag", tag}
		if !json.Valid(r.Body) || !slices.Equal(got, want) || r.Headers[0].Value != tag {
			t.Fatalf("%q stated is served as %q and in the header as %q", text, r.Body, r.Headers[0].Value)
		}
	})
}
