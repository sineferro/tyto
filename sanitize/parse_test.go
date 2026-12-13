// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// rewrittenStrings passes each string value of a JSON text through rewrite, leaving member names and every other
// byte as they are; a text that is not JSON comes back unchanged.
func rewrittenStrings(body []byte, rewrite func(string) string) []byte {
	out, _, err := rewriteStrings(body, nil, nil, func(v string, _ []string, _ []bool, _ int, number bool) string {
		if number {
			return v
		}
		return rewrite(v)
	}, nil)
	if err != nil {
		return body
	}
	return out
}

// strs splits a JSON text into its string tokens, raw, and what is left with each string emptied.
func strs(data []byte) (raw []string, skeleton string) {
	var b strings.Builder
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			b.WriteByte(data[i])
			continue
		}
		j := i + 1
		for ; j < len(data) && data[j] != '"'; j++ {
			if data[j] == '\\' {
				j++
			}
		}
		raw = append(raw, string(data[i:j+1]))
		b.WriteString(`""`)
		i = j
	}
	return raw, b.String()
}

func FuzzSweep(f *testing.F) {
	for _, s := range []string{
		`{ "Reading":1152921504606846977 ,"MetricValueStale" :  true, "Serial":"S-PLANTED-0003"}`,
		`{"Escaped": "\u0053-PLANTED-0001 tag", "Path": "\/redfish\/v1\/Systems\/S-PLANTED-0001", "U": "caf\u00e9 \u0041"}`,
		`{"S-PLANTED-0001": {"@odata.id": "/redfish/v1/Systems/S-PLANTED-0001"}, "x": ["<S-PLANTED-0001> & co", 1e3]}`,
		`["S-PLANTED-0001X", "XS-PLANTED-0001", null]`, `"S-PLANTED-0001"`, `{"a": "S-PLANTED-0001"`, `not json`, ``,
		`{"q": "/rv?k=<redacted:9>", "S-PLANTED-0001": "/rv?k=S-PLANTED-0001"}`,
	} {
		f.Add([]byte(s))
	}
	rewrite := func(s string) string { return strings.ReplaceAll(s, "S-PLANTED-0001", "X-QWERTYU-1234") }
	f.Fuzz(func(t *testing.T, body []byte) {
		out := rewrittenStrings(body, rewrite)
		if json.Valid(out) != json.Valid(body) {
			t.Fatalf("rewriteStrings(%q) = %q: one parses and the other does not", body, out)
		}
		if !json.Valid(body) {
			return
		}
		ra, ska := strs(body)
		rb, skb := strs(out)
		if ska != skb || len(ra) != len(rb) {
			t.Fatalf("rewriteStrings(%q) = %q: bytes outside strings moved", body, out)
		}
		names := memberNames(body)
		for k := range ra {
			var a, b string
			if json.Unmarshal([]byte(ra[k]), &a) != nil || json.Unmarshal([]byte(rb[k]), &b) != nil {
				t.Fatalf("a string %s or %s does not decode", ra[k], rb[k])
			}
			want := rewrite(a)
			if names[k] {
				want = a
			}
			if b != want || b == a && ra[k] != rb[k] {
				t.Fatalf("the string %s became %s (a member name: %v)", ra[k], rb[k], names[k])
			}
		}
	})
}

// memberNames says of each string token of a JSON text, in order, whether it is a member name.
func memberNames(data []byte) []bool {
	var out []bool
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		j := i + 1
		for ; j < len(data) && data[j] != '"'; j++ {
			if data[j] == '\\' {
				j++
			}
		}
		rest := bytes.TrimLeft(data[min(j+1, len(data)):], " \t\r\n")
		out = append(out, len(rest) > 0 && rest[0] == ':')
		i = j
	}
	return out
}
