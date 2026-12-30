// SPDX-License-Identifier: BSD-3-Clause

package controller

import "testing"

func TestReadOnly(t *testing.T) {
	const system = "ComputerSystem.v1_25_0.ComputerSystem"
	for _, c := range []struct {
		typ, pointer string
		rule         WriteRule
		want         bool
	}{
		{system, "/PowerState", WriteRule{}, true},
		{system, "/PowerState", WriteRule{Class: WriteActed}, true},
		{system, "/PowerState", WriteRule{Class: WriteStored}, false},
		{system, "/PowerState", WriteRule{Class: WriteBound}, false},
		{system, "/PowerState", WriteRule{Class: WriteStored, Whole: true}, true},
		{system, "/AssetTag", WriteRule{Class: WriteStored, Whole: true}, false},
		{"", "/PowerState", WriteRule{Class: WriteStored, Whole: true}, false},
		{system, "/PowerState", WriteRule{Class: WriteStored, ReadOnly: true}, true},
		{system, "/Boot/BootOptions/@odata.id", WriteRule{}, true},
		{system, "/Boot/BootSourceOverrideTarget", WriteRule{}, false},
		{system, "/Boot/BootSourceOverrideTarget", WriteRule{ReadOnly: true}, true},
		{system, "/Status/Health", WriteRule{}, true},
		{"ComputerSystem.v1_0_0.ComputerSystem", "/PowerState", WriteRule{}, true},
		{"Memory.v1_7_0.Memory", "/CapacityMiB", WriteRule{}, true},
		{"ComputerSystem.v1_999_0.ComputerSystem", "/PowerState", WriteRule{}, false},
		{"", "/PowerState", WriteRule{}, false},
	} {
		if got := c.rule.over(c.typ, c.pointer); got.ReadOnly != c.want || got.Class != c.rule.Class {
			t.Errorf("%s of %q with %+v: %+v, want read-only %v", c.pointer, c.typ, c.rule, got, c.want)
		}
	}
}

// What an action sets, such as a certificate, is kept though a client may only read it.
func TestKeeps(t *testing.T) {
	for r, want := range map[WriteRule]bool{{Class: WriteStored}: true, {Class: WriteStored, ReadOnly: true}: false,
		{Class: WriteActed, ReadOnly: true}: true, {Class: WriteBound}: false, {}: false} {
		if got := r.keeps(); got != want {
			t.Errorf("%+v is kept: %v, want %v", r, got, want)
		}
	}
}

func TestMatches(t *testing.T) {
	target := []string{"redfish", "v1", "Systems", "{id}"}
	for path, want := range map[string]bool{"/redfish/v1/Systems/1": true, "/redfish/v1/Systems/1/": true,
		"/redfish/v1/Systems/1/Bios": false, "/redfish/v1/Systems": false, "/redfish/v1/Systems//": false,
		"/redfish/v1/Chassis/1": false} {
		if got := matches(target, path); got != want {
			t.Errorf("matches(%q) = %v, want %v", path, got, want)
		}
	}
	if matches([]string{"a", "{id}", "b"}, "/a//b") {
		t.Error("a wildcard matched an empty segment")
	}
}
