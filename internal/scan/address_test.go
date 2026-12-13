// SPDX-License-Identifier: BSD-3-Clause

package scan

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// oracle is the pattern the hand scanner replaced; it is the contract the scanner is held to.
var oracle = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9.-]+\.[A-Za-z]+)`)

func oracleSpans(v string) []address {
	var out []address
	for _, loc := range oracle.FindAllStringSubmatchIndex(v, -1) {
		out = append(out, address{loc[0], loc[2], loc[3]})
	}
	return out
}

var addressCases = []string{
	"", "@", "a@", "@b.cc", "a@b", "a@b.", "a@b.c", "a@b.cc", "a@.cc", "a@b.1", "a@b.c1", "a@b.1c", "a@b.c1d",
	"ops@host.example.com", "first.last@host.example", "a+tag@host.example", "a%b@host.example", "a-b_c@h-1.example",
	"A.B@HOST.EXAMPLE", "a@b..cc", "a@-b.cc", "a@b-.cc", "a@b.c-d", "a@b.c.d", "a@b.cc.", "a@b.cc,", "<a@b.cc>", "(a@b.cc).",
	"a@b.cc@d.ee", "a@b@c.dd", "a@@b.cc", "@@a@b.cc", "a@b.cc a@b.cc", "a@b.cc\na@b.cc", "x a@b.cc y",
	"a@[192.0.2.1]", "a@192.0.2.1", "a@b.c1d@e.ff", "a@b.c1d.ee", "a@1.2.3", "a@b.cc1@d.ee",
	"a b@c.dd", "a/b@c.dd", "\x00a@b.cc", "a@b.cc\xff", "\u00e9a@b.cc", "a@b.\u00e9cc", "a@b.c\u00e9",
	"Members@odata.count", "Actions@Redfish.ActionInfo", "a@odata.type.x",
	strings.Repeat("a", 300) + "@" + strings.Repeat("b.", 100) + "cc", strings.Repeat("a.", 200) + "@",
	strings.Repeat("@a", 50), strings.Repeat("a@b.", 50), "a@" + strings.Repeat("b", 200),
}

// The scanner reports the spans of the pattern it replaced, on the edge cases of its shape.
func TestAddressesMatchOracle(t *testing.T) {
	for _, v := range addressCases {
		if got, want := addresses(v), oracleSpans(v); !slices.Equal(got, want) {
			t.Errorf("addresses(%q) = %v, want %v", v, got, want)
		}
	}
}

// Spans a reader can check by eye, so the oracle's own reading is pinned too.
func TestAddressSpans(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []address
	}{
		{"x ops@host.example.com.", []address{{2, 6, 22}}},
		{"a@b.c1d", []address{{0, 2, 5}}},
		{"a@b.cc@d.ee", []address{{0, 2, 6}}},
		{"a@b.c1d@e.ff", []address{{0, 2, 5}, {5, 8, 12}}},
		{"a@b.c.d", []address{{0, 2, 7}}},
		{"a@b", nil}, {"@b.cc", nil}, {"a@.cc", nil}, {"a@b.1", nil},
	} {
		if got := addresses(c.in); !slices.Equal(got, c.want) {
			t.Errorf("addresses(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func FuzzAddresses(f *testing.F) {
	for _, s := range addressCases {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if len(v) > 4096 {
			return
		}
		if got, want := addresses(v), oracleSpans(v); !slices.Equal(got, want) {
			t.Fatalf("addresses(%q) = %v, want %v", v, got, want)
		}
	})
}
