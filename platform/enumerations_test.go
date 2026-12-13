// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// enumerated loads the base tree with its BMC's staged settings holding enumerations, none where body is empty.
func enumerated(t *testing.T, body string) (*platform.Platform, error) {
	t.Helper()
	var edits map[string]string
	if body != "" {
		edits = edit(bmcSet, "  virtual-media: {protocols: [HTTP], ejectKeepsImage: true}\n",
			"  virtual-media: {protocols: [HTTP], ejectKeepsImage: true}\n  staged-settings: {enumerations: "+body+"}\n")
	}
	return platform.Load(tree(edits), b1)
}

func TestEnumerations(t *testing.T) {
	t.Run("a set's staged settings carry the BIOS enumerations it names, and a set with none has none", func(t *testing.T) {
		p, err := enumerated(t, "{BootMode: [UEFI, Legacy]}")
		if err != nil {
			t.Fatal(err)
		}
		got := p.Sets["bmc"].Capabilities.StagedSettings.Enumerations["BootMode"]
		if !slices.Equal(got, []string{"UEFI", "Legacy"}) {
			t.Errorf("BootMode takes %q", got)
		}
		if p, err = enumerated(t, ""); err != nil || p.Sets["bmc"].Capabilities.StagedSettings != nil {
			t.Errorf("with no staged settings: %v, %v", p, err)
		}
	})
	t.Run("a stand-in takes the enumerations of its own staged settings, never its templates set's", func(t *testing.T) {
		own := map[string]string{
			bmc8Set:           standInWith("{staged-settings: {enumerations: {Own: [a]}}}"),
			bmcSet:            bmcWith("{reset: {}, staged-settings: {enumerations: {Lent: [b]}}}"),
			"bundles/b5.yaml": bundle("bmc: STD-1.0.2, rly: REL-1.0"),
		}
		sel := platform.Selection{Bundle: "b5"}
		got := set(t, load(t, tree(own), sel), "bmc").Capabilities.StagedSettings.Enumerations
		if len(got) != 1 || !slices.Equal(got["Own"], []string{"a"}) {
			t.Errorf("the stand-in's enumerations %v, want its own alone", got)
		}
		own[bmc8Set] = standInWith("{staged-settings: {}}")
		if got := set(t, load(t, tree(own), sel), "bmc").Capabilities.StagedSettings.Enumerations; len(got) != 0 {
			t.Errorf("the stand-in with none of its own took %v from its templates", got)
		}
	})
	many := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "A%d: [x], ", i)
		}
		return "{" + b.String() + "}"
	}
	for name, body := range map[string]string{
		"an attribute with no values":       "{A: []}",
		"an empty value":                    `{A: [x, ""]}`,
		"a value given twice":               "{A: [x, x]}",
		"an attribute with no name":         `{"": [x]}`,
		"a name with a slash":               "{a/b: [x]}",
		"more attributes than a BIOS holds": many(4097),
		"more values than an attribute has": "{A: [" + strings.Repeat("x, ", 256) + "y]}",
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			if _, err := enumerated(t, body); !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("loads with %v, want it refused as malformed", err)
			}
		})
	}
	t.Run("the most attributes and values a BIOS holds are taken", func(t *testing.T) {
		vals := make([]string, 256)
		for i := range vals {
			vals[i] = fmt.Sprintf("v%d", i)
		}
		if _, err := enumerated(t, many(4096)); err != nil {
			t.Errorf("4096 attributes: %v", err)
		}
		if _, err := enumerated(t, "{A: ["+strings.Join(vals, ", ")+"]}"); err != nil {
			t.Errorf("256 values: %v", err)
		}
	})
}
