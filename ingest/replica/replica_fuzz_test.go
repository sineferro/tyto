// SPDX-License-Identifier: BSD-3-Clause

package replica

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/identity"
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
