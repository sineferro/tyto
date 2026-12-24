// SPDX-License-Identifier: BSD-3-Clause

package scan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/scan"
)

// exempt are forms the residual scan never reports: pseudonyms in their reserved ranges and redaction tokens.
var exempt = []string{"5a5a5a5a-1b2c-4d3e-8f40-0123456789ab", "02:00:00:5A:12:34", "192.0.2.77", "198.51.100.9",
	"2001:db8::17", "<redacted:12>", "host-0a1b2c3d.dom-4e5f6a7b.invalid", "user-0a1b2c3d@dom-4e5f6a7b.invalid",
	"255.255.255.0", "127.0.0.1"}

// residue is reported wherever it stands alone.
const residue = "0E:11:22:33:44:55"

func FuzzScan(f *testing.F) {
	for _, s := range []string{"", "0E:11:22:33:44:55", "198.18.7.9", "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f2e",
		"ops@residue-mail.example", strings.Repeat("zQ7", 14), "/redfish/v1/" + strings.Repeat("zQ7", 7) + "/" +
			strings.Repeat("zQ7", 7), "00:11:22:33:44:55:66:77:", "Q7:0E:11:22:33:44:5C", "x@a.invalid.example",
		"2001:db8:8000::99", "0123456789abcdef0123456789abcdef", "<redacted:9> 0E:11:22:33:44:57",
		"a_b/3F2A9C1D_8B7E_4D2A_9C1B_0A1B2C3D4E5F", "'/redfish/v1/A/B_1/" + strings.Repeat("zQ7", 14) + "'",
		"max_idle_ns: 440795210634 ns", "eth0 mac: 0a1b2c3d4e5f", "0e11.225a.4455", "0E11225A4455",
		"5a5a5a5a0123456789abcdef0123456789abcdef+Zz9", "$6$rounds=5000$rvsalt$" + strings.Repeat("rvPlanted0", 9),
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJydiJ9." + strings.Repeat("rv-Planted_", 4), "$1$$2$$"} {
		f.Add(s, uint8(0), false)
		f.Add(s, uint8(5), true)
	}
	f.Fuzz(func(t *testing.T, v string, which uint8, path bool) {
		if len(v) > 4096 {
			return
		}
		e := exempt[int(which)%len(exempt)]
		text := v + " " + e + " " + residue
		got := scan.Text(text, path)
		if !slices.Contains(got, scan.Match{At: len(text) - len(residue), Text: residue}) {
			t.Fatalf("Text(%q) = %+v; the residue standing alone is not reported", text, got)
		}
		seen := map[scan.Match]bool{}
		for k, m := range got {
			if m.Text == "" || m.At < 0 || m.At+len(m.Text) > len(text) || text[m.At:m.At+len(m.Text)] != m.Text || seen[m] ||
				k > 0 && got[k-1].At > m.At {
				t.Fatalf("Text(%q) reports %+v, not once a text of the string in order", text, m)
			}
			seen[m] = true
			if strings.Contains(e, m.Text) && !strings.Contains(v, m.Text) && m.Text != residue {
				t.Fatalf("Text(%q) reports %q, inside the exempt %q", text, m.Text, e)
			}
		}
		// Raw drops only the marker exemptions, so it reports all the exempting scan does but its cut base64 runs.
		raw := scan.Raw(text, path)
		for k, f := range raw {
			if f.At < 0 || f.At+len(f.Text) > len(text) || text[f.At:f.At+len(f.Text)] != f.Text || k > 0 && raw[k-1].At > f.At {
				t.Fatalf("Raw(%q) reports %+v, not a text of the string in order", text, f)
			}
		}
		for _, f := range scan.Matched(text, path) {
			if f.Matcher != scan.Base64 && !slices.Contains(raw, f) {
				t.Fatalf("Raw(%q) misses %+v, which Matched reports", text, f)
			}
		}
	})
}
