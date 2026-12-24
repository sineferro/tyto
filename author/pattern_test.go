// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
)

// The version groups a family's pattern may hold, each widened past escapes, classes and nested groups, and those that
// hold none to widen.
var widenedCases = []struct{ pattern, want string }{
	{`^SAT-(?P<version>X[0-9]+)$`, `^SAT-(?P<version>` + levelWord + `)$`},
	{`(?<version>a(b)c)d`, `(?<version>` + levelWord + `)d`},
	{`x(?P<version>[)(])y`, `x(?P<version>` + levelWord + `)y`},
	{`x(?P<version>[]a)])y`, `x(?P<version>` + levelWord + `)y`},
	{`x(?P<version>[^]a)])y`, `x(?P<version>` + levelWord + `)y`},
	{`x(?P<version>\))y`, `x(?P<version>` + levelWord + `)y`},
	{`x(?P<line>a)`, ""},
	{`x(?P<version>a`, ""},
	{``, ""},
}

func TestWidened(t *testing.T) {
	for _, c := range widenedCases {
		if got, ok := widened(c.pattern); got != c.want || ok != (c.want != "") {
			t.Errorf("widened(%q) = %q, %v, want %q", c.pattern, got, ok, c.want)
		}
	}
}

// The names a relay's member gives, each set of them the captures of a family, and the pattern fitted to cut a level from
// each, by the first way that cuts them all to one level that is no unit's own; none, judged why, where no way does.
var fittedCases = []struct {
	rule    string
	names   []string
	want    string
	version string // of the first name
	why     string // where no pattern is fitted
}{
	{`^SAT-(?P<version>X[0-9]+)$`, []string{"SAT-L1"}, `^SAT-(?P<version>` + levelWord + `)$`, "L1", ""},
	{`^SAT-(?P<version>X[0-9]+)$`, []string{"OTHER-L1"}, versionPattern, "OTHER-L1", ""},
	{``, []string{"SAT-L1"}, versionPattern, "SAT-L1", ""},
	{``, []string{"v 1.2 b 3"}, nthWord(1), "1.2", ""},
	{``, []string{"A 2 r5"}, nthWord(1), "2", ""},
	{``, []string{"A 2 1.2"}, nthWord(2), "1.2", ""},
	{``, []string{"A 1.2 b7", "A 1.2 b7"}, nthWord(1), "1.2", ""},
	{``, []string{"A 1.2 b7", "A 1.2 b9"}, "", "", differs},
	{``, []string{"A x1", "B x1"}, nthWord(1), "x1", ""},
	{``, []string{"HMC 1.2.3", "HMC 1.4.0"}, nthWord(1), "1.2.3", ""},
	{``, []string{"HMC 1.2.3", "HMC 1.4.0", "HMC 1.2.3"}, nthWord(1), "1.2.3", ""},
	{`^(?P<version>X) .*$`, []string{"L1 1.2", "L1 1.3"}, nthWord(1), "1.2", ""},
	{``, []string{"A 1.2", "A a.b"}, "", "", differs},
	{`^sat-(?P<version>X[0-9.]+)$`, []string{"sat-1.2", "sat-1.3"}, `^sat-(?P<version>` + levelWord + `)$`, "1.2", ""},
	{``, []string{"1.2.3 SN0001", "1.4.0 SN0002"}, "", "", unitsOwn},
	{``, []string{"A 1.2 b7", "A 1.3 b9"}, "", "", differs},
	{``, []string{"v1.2 x 3.4", "v1.3 x 3.5"}, "", "", differs},
	{``, []string{"A 1.2", "B 1.3"}, "", "", differs},
	{``, []string{"A 2 r5", "A 2 r6"}, "", "", differs},
	{`^SAT-(?P<version>X[0-9]+)$`, []string{"SAT-L1", "OTHER-L2"}, "", "", differs},
	{``, []string{"FW 1.2.3 SN0001", "FW 1.2.3 SN0002"}, "", "", unitsOwn},
	{``, []string{"FW SN0001"}, "", "", unitsOwn},
	{``, []string{"fw-1.2.3-SN0001"}, "", "", unitsOwn},
	{``, []string{"FW 20240501"}, "", "", unitsOwn},
	{``, nil, "", "", "no member the controller answered gives one text: write the pattern by hand"},
	{``, []string{"no version"}, "", "", noWord},
	{``, []string{"A 1.2", "B"}, "", "", differs},
	{`^pfx-(?P<version>X)$`, []string{"pfx-22.10-1-rc67", "25.05-1-ga35"}, versionPattern, "pfx-22.10-1-rc67", ""},
	{``, []string{"pfx-22.10-1-rc67", "pfx-25.05-1-ga35", "pfx-22.10-1-rc67"}, dottedWord(0), "22.10", ""},
	{`^(?P<version>X[0-9]+)$`, []string{"pfx-22.10-1-rc67", "pfx-25.05-1-ga35"}, dottedWord(0), "22.10", ""},
	{``, []string{"x-1.3", "x1.2.b"}, versionPattern, "x-1.3", ""},
	{``, []string{"aaa-1.2-x", "bbb-1.3-x"}, versionPattern, "aaa-1.2-x", ""},
	{``, []string{"fw-2024.05.17-1.2.3", "fw-2024.06.01-1.2.4"}, versionPattern, "fw-2024.05.17-1.2.3", ""},
	{``, []string{"x-1.2-3.4.5", "x-1.3-3.4.6"}, versionPattern, "x-1.2-3.4.5", ""},
	{``, []string{"img v2.1_b3 x", "img v2.4_b3 x"}, dottedWord(1), "2.1", ""},
	{`^sat-(?P<version>X[0-9.-]+)$`, []string{"sat-1.4.2-rc1", "sat-1.4.2-rc2"}, `^sat-(?P<version>` + levelWord + `)$`,
		"1.4.2-rc1", ""},
	{``, []string{"sat-22.10-a", "sat-22.10-b", "sat-25.05-a"}, versionPattern, "sat-22.10-a", ""},
	{``, []string{"A b", "B b"}, "", "", noWord},
	{``, []string{"A " + strings.Repeat("9", 65)}, "", "", noWord},
	{``, []string{" (" + strings.Repeat("w ", 20) + "7)"}, "", "", noWord},
}

func TestFitted(t *testing.T) {
	for _, c := range fittedCases {
		src := profile.Source{Role: "r", Pointer: "/p", Pattern: c.rule}
		got, why := fitted(src, c.names)
		if got != c.want || why == "" || c.want == "" && why != c.why {
			t.Errorf("fitted(%q, %q) = %q, %q, want %q, %q", c.rule, c.names, got, why, c.want, c.why)
			continue
		}
		if got == "" {
			continue
		}
		src.Pattern = got
		rule, err := profile.ImageSource{Source: src}.Ready()
		if _, _, v, ok := rule.Cut(c.names[0]); err != nil || !ok || v != c.version {
			t.Errorf("fitted(%q, %q) cuts %q, %v, %v, want %q", c.rule, c.names, v, ok, err, c.version)
		}
		// A name that differs from the first in its version is cut to its own level.
		last := c.names[len(c.names)-1]
		if _, _, v, ok := rule.Cut(last); !ok || strings.Contains(c.version, ".") && last != c.names[0] && v == c.version {
			t.Errorf("fitted(%q, %q) cuts %q to %q, %v", c.rule, c.names, last, v, ok)
		}
	}
}

// The BMC's image may be named with a stamp of its build beside its version: where the captures agree on the name, the one
// dotted version in a word of it is cut, as no build is told from another by that.
func TestFittedImage(t *testing.T) {
	t.Run("T-ROOST-142", func(t *testing.T) {
		for _, c := range []struct {
			names []string
			want  string
			why   string
		}{
			{[]string{"4.1.2-20250210"}, dottedWord(0), ""},
			{[]string{"BMC fw-4.1.2-20250210", "BMC fw-4.1.2-20250210"}, dottedWord(1), ""},
			{[]string{"4.1.2"}, versionPattern, ""},
			{[]string{"4.1.2-20250210", "4.1.2-20250310"}, "", unitsOwn},
			{[]string{"4.1.2-20250210", "4.2.0-20250310"}, "", unitsOwn},
			{[]string{"1.0-4.1.2-20250210"}, "", unitsOwn},
			{[]string{"20250210.1-SN0001"}, "", unitsOwn},
			{[]string{"FW SN0001"}, "", unitsOwn},
			{[]string{"no version"}, "", noWord},
		} {
			got, why := fittedImage(profile.Source{Role: "image", Pointer: "/p"}, c.names)
			if got != c.want || why == "" || c.want == "" && why != c.why {
				t.Errorf("%q: %q, %q; want %q, %q", c.names, got, why, c.want, c.why)
			}
		}
	})
}

// A pattern fitted to names is one the family's key takes, and cuts each name to a level a set can be named by.
func FuzzFitted(f *testing.F) {
	for _, c := range widenedCases {
		f.Add(c.pattern, "SAT-L1", "SAT 1.2")
	}
	for _, c := range fittedCases {
		if len(c.names) == 0 {
			continue
		}
		f.Add(c.rule, c.names[0], c.names[len(c.names)-1])
	}
	f.Add("", "fw-4.1.2-20250210 a", "fw-4.1.2-20250210 b")
	f.Fuzz(func(t *testing.T, pattern, a, b string) {
		if w, ok := widened(pattern); ok && (!strings.Contains(w, levelWord) || len(w) > len(pattern)+len(levelWord)) {
			t.Fatalf("widened(%q) = %q", pattern, w)
		}
		for _, fit := range []func(profile.Source, []string) (string, string){fitted, fittedImage} {
			src := profile.Source{Role: "r", Pointer: "/p", Pattern: pattern}
			got, why := fit(src, []string{a, b})
			if why == "" {
				t.Fatal("fitted gave no judgement")
			}
			if got == "" {
				continue
			}
			src.Pattern = got
			rule, err := profile.ImageSource{Source: src}.Ready()
			if err != nil {
				t.Fatalf("fitted gave %q, which the key refuses: %v", got, err)
			}
			var levels []string
			for _, n := range []string{a, b} {
				_, _, v, ok := rule.Cut(n)
				if !ok || v == "" || unitsWord(v) {
					t.Fatalf("fitted gave %q, which cuts %q to %q", got, n, v)
				}
				levels = append(levels, v)
			}
			if levels[0] != levels[1] && (!strings.Contains(levels[0], ".") || !strings.Contains(levels[1], ".")) {
				t.Fatalf("fitted gave %q, which cuts %q and %q to %q and %q, not two versions", got, a, b, levels[0], levels[1])
			}
		}
	})
}
