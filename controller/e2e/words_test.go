// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// surface is each word of the machine's own vocabulary as the Redfish surface spells it, written here apart from
// the table it checks.
var surface = map[string]map[string]string{
	statekey.PowerRegion:  {"off": "Off", "powering-on": "PoweringOn", "on": "On", "powering-off": "PoweringOff"},
	statekey.BootEnabled:  {"once": "Once", "continuous": "Continuous", "disabled": "Disabled"},
	statekey.BootProgress: {"none": "None"},
	statekey.HealthRegion: {"ok": "OK", "warning": "Warning", "critical": "Critical"},
	statekey.KeptHealth:   {"ok": "OK", "warning": "Warning", "critical": "Critical"},
}

// A power region at a text place shows the Redfish words as the machine walks them; boot progress none, and an
// enablement, are mapped; the node's power, a boot target and a word of no table are as the machine holds them.
func TestRenderWords(t *testing.T) {
	const body = `{"P":"x","C":"x","N":"x","E":"x","B":"x","T":"x","S":"x"}`
	bounds := []controller.BoundProperty{
		{Pointer: "/P", Key: statekey.Region("host", statekey.PowerRegion), Kind: controller.Text},
		{Pointer: "/C", Key: statekey.Region("psu1", statekey.PowerRegion), Kind: controller.Text},
		{Pointer: "/N", Key: statekey.UnitPower, Kind: controller.Text},
		{Pointer: "/E", Key: statekey.Region("host", statekey.BootEnabled), Kind: controller.Text},
		{Pointer: "/B", Key: statekey.Region("host", statekey.BootProgress), Kind: controller.Text},
		{Pointer: "/T", Key: statekey.Region("host", statekey.BootTarget), Kind: controller.Text},
		{Pointer: "/S", Key: statekey.Region("host", statekey.BootMode), Kind: controller.Text},
	}
	shown := func(t *testing.T, power, enabled, progress string) string {
		t.Helper()
		vals := map[statekey.Key]machine.Value{
			statekey.Region("host", statekey.PowerRegion): valid(power),
			statekey.Region("psu1", statekey.PowerRegion): valid(power),
			statekey.UnitPower: valid(statekey.Main),
			statekey.Region("host", statekey.BootEnabled):  valid(enabled),
			statekey.Region("host", statekey.BootProgress): valid(progress),
			statekey.Region("host", statekey.BootTarget):   valid("None"),
			statekey.Region("host", statekey.BootMode):     valid("UEFI"),
		}
		return staged(t, map[string]string{one: body}, map[string][]controller.BoundProperty{one: bounds}, vals).body(t, one)
	}
	for _, power := range statekey.PowerStates {
		want := surface[statekey.PowerRegion][power]
		got := shown(t, power, statekey.Once, statekey.BootNone)
		wantBody := fmt.Sprintf(`{"P":%q,"C":%q,"N":"main","E":"Once","B":"None","T":"None","S":"UEFI"}`, want, want)
		if got != wantBody {
			t.Errorf("power %q: %s, want %s", power, got, wantBody)
		}
	}
	for _, enabled := range statekey.Enablements {
		if got := shown(t, statekey.PowerOn, enabled, "Booted"); !strings.Contains(got, fmt.Sprintf(`"E":%q,"B":"Booted"`,
			surface[statekey.BootEnabled][enabled])) {
			t.Errorf("enablement %q: %s", enabled, got)
		}
	}
	if got := shown(t, statekey.PowerOn, statekey.Once, "SystemHardwareInitializationComplete"); !strings.Contains(got,
		`"B":"SystemHardwareInitializationComplete"`) {
		t.Errorf("a boot progress word of no table: %s", got)
	}
}
