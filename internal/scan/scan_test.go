// SPDX-License-Identifier: BSD-3-Clause

package scan_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/scan"
)

// The matchers are named in the sanitize report on disk.
func TestMatcherNames(t *testing.T) {
	for got, want := range map[string]string{scan.MAC: "mac", scan.IPv4: "ipv4", scan.IPv6: "ipv6", scan.UUID: "uuid",
		scan.Hex: "hex", scan.Base64: "base64", scan.Email: "email"} {
		if got != want {
			t.Errorf("matcher %q, want %q", got, want)
		}
	}
}

// A text of a class's own pseudonym form is left alone, and the same text one digit off is reported.
func TestPseudonymsAreExempt(t *testing.T) {
	const hexRun = "0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		text, matcher string
		reported      bool
	}{
		{"02:00:00:5a:12:34", scan.MAC, false}, {"02:00:00:5b:12:34", scan.MAC, true},
		{"0200.005a.1234", scan.MAC, false}, {"0200.005b.1234", scan.MAC, true},
		{"5a5a5a5a-1b2c-4d3e-8f40-0123456789ab", scan.UUID, false}, {"5a5a5a5b-1b2c-4d3e-8f40-0123456789ab", scan.UUID, true},
		{"5A5A5A5A" + hexRun[8:], scan.Hex, false}, {"5A5A5A5B" + hexRun[8:], scan.Hex, true},
		{"192.0.2.77", scan.IPv4, false}, {"198.51.100.9", scan.IPv4, false}, {"198.51.101.9", scan.IPv4, true},
		{"192.0.3.77", scan.IPv4, true}, {"2001:db8:7fff::17", scan.IPv6, false}, {"2001:db8:8000::17", scan.IPv6, true},
		{"2001:db9::17", scan.IPv6, true},
	} {
		found := false
		for _, f := range scan.Matched(c.text, false) {
			found = found || f.Matcher == c.matcher && f.Text == c.text
		}
		if found != c.reported {
			t.Errorf("%q: reported by %s is %v, want %v", c.text, c.matcher, found, c.reported)
		}
	}
}

// Raw input holds no pseudonyms yet, so a text in a marked pseudonym's form is reported; a reserved address or an
// .invalid name, which no one is known by, is still not.
func TestRawReportsMarked(t *testing.T) {
	const hexRun = "5a5a5a5a0123456789abcdef0123456789abcdef"
	for _, c := range []struct{ text, matcher string }{
		{"0e:11:22:5a:44:55", scan.MAC}, {"0e-11-22-5a-44-55", scan.MAC}, {"0e11.225a.4455", scan.MAC},
		{"0E11225A4455", scan.MAC}, {"MAC: 0E11225A4455", scan.MAC},
		{"5a5a5a5a-1b2c-4d3e-8f40-0123456789ab", scan.UUID}, {hexRun, scan.Hex},
		{hexRun + "+Zz9", scan.Base64},
	} {
		if !slices.ContainsFunc(scan.Raw(c.text, false), func(f scan.Found) bool { return f.Matcher == c.matcher }) {
			t.Errorf("Raw(%q) does not report it by %s", c.text, c.matcher)
		}
		if slices.ContainsFunc(scan.Matched(c.text, false), func(f scan.Found) bool { return f.Matcher == c.matcher }) {
			t.Errorf("Matched(%q) reports it by %s, a pseudonym's form", c.text, c.matcher)
		}
	}
	for _, v := range []string{"192.0.2.77", "198.51.100.9", "2001:db8:7fff::17", "user-0a1b2c3d@dom-4e5f6a7b.invalid"} {
		if got := scan.Raw(v, false); len(got) > 0 {
			t.Errorf("Raw(%q) = %+v, want nothing", v, got)
		}
	}
}
