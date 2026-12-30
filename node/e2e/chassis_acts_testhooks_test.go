// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"maps"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
)

const (
	theChassis   = "/redfish/v1/Chassis/1"
	chassisReset = theChassis + "/Actions/Chassis.Reset"
	auxReset     = theChassis + "/Actions/Oem/Vendor.AuxReset"
)

// chassisOf is a chassis that lists actions, its power as state says, in a collection of its own, before the resource at next.
func chassisOf(actions, state, next string) string {
	return "  - path: /redfish/v1/Chassis\n    style: bmc\n    allow: GET\n" +
		"    collection: {type: ChassisCollection, name: Chassis, members: [" + theChassis + "]}\n" +
		"  - path: " + theChassis + "\n    style: bmc\n    allow: GET\n    build: Chassis\n    version: v1_28_0\n" +
		"    body: {Name: Chassis, ChassisType: Shelf" + state + ", Actions: {" + actions + "}}\n" + next
}

// shelfMachine is the media machine made a shelf: no system, and a chassis whose reset does the power acts of its computer.
func shelfMachine(t *testing.T) *machines.M {
	t.Helper()
	const media, sets, managers = "machines/media.yaml", "platforms/media/controllers/bmc/", "  - path: /redfish/v1/Managers\n"
	set := "apiVersion: roost/v1\nkind: ControllerSet\ncaptures: [{machine: media}]\ncapabilities:\n  machine-acts:\n    acts:\n"
	for _, form := range []string{"\"On\", act: on", "ForceOff, act: off", "PowerCycle, act: dc-cycle"} {
		set += "      - {path: " + chassisReset + ", pointer: /ResetType, value: " + form + ", computer: host}\n"
	}
	return machines.CraftedNamed(t, "media",
		machines.Cut(media, "  - path: /redfish/v1/Systems\n", managers),
		machines.Replace(media, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n"),
		machines.Replace(media, managers, chassisOf("\"#Chassis.Reset\": {target: "+chassisReset+
			", \"ResetType@Redfish.AllowableValues\": [\"On\", ForceOff, PowerCycle]}", ", PowerState: \"On\"", managers)),
		machines.Remove(sets+"L1.yaml"), machines.Remove(sets+"L2.yaml"), machines.Remove("platforms/media/bundles/b2.yaml"),
		machines.Replace("platforms/media/topology.yaml", "levels: [L1, L2]", "levels: [L1]"),
		machines.Write(sets+"L1.yaml", set+"stated:\n  - {at: \""+theChassis+"#/PowerState\", source: host.power}\n"))
}

func TestChassisActs(t *testing.T) {
	t.Parallel()
	t.Run("T-ACTION-003", func(t *testing.T) {
		t.Run("a shelf with no system is turned off and on by its chassis' reset", func(t *testing.T) {
			r := firstModelled(t, shelfMachine(t))
			power := func(when, want string) {
				t.Helper()
				if got := servedLiteral(t, r, theChassis, "/PowerState"); got != want {
					t.Errorf("%s the chassis' power is %s, want %s", when, got, want)
				}
			}
			reset := func(kind string, status int) {
				t.Helper()
				if got := r.Fetch(t, "POST", chassisReset, `{"ResetType":"`+kind+`"}`); got.Status/100 != status {
					t.Fatalf("%s = %d %s, want %dxx", kind, got.Status, got.Body, status)
				}
			}
			power("as captured", `"On"`)
			reset("Nmi", 4)
			power("after a type no form states", `"On"`)
			reset("ForceOff", 2)
			r.clk.Advance(applyTime)
			power("forced off", `"Off"`)
			reset("On", 2)
			r.clk.Advance(applyTime)
			power("turned on", `"On"`)
			reset("PowerCycle", 2)
			r.clk.Advance(applyTime)
			power("cycled", `"On"`)
		})
		t.Run("a tray's chassis takes a reset of its auxiliary power as the operator's AC cycle", func(t *testing.T) {
			const update, first = "machines/update.yaml", "  - path: /redfish/v1/AccountService\n"
			m := mappedMachine(t, "      - {path: "+auxReset+", pointer: /ResetType, value: AuxPowerCycle, act: ac-cycle, "+
				"computer: host}\n",
				machines.Replace(update, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
					"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n"),
				machines.Replace(update, first, chassisOf("Oem: {\"#Vendor.AuxReset\": {target: "+auxReset+"}}", "", first)))
			r, twin := firstModelled(t, m), firstModelled(t, m)
			before := machineState(t, r)
			if got := r.Fetch(t, "POST", auxReset, `{"ResetType":"AuxPowerCycle"}`); got.Status/100 != 2 {
				t.Fatalf("the reset = %d %s, want it done", got.Status, got.Body)
			}
			adminWant(t, twin.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
			if got, want := machineState(t, r), machineState(t, twin); !maps.Equal(got, want) || maps.Equal(want, before) {
				t.Errorf("the machine holds %v, want %v as after the operator's AC cycle", got, want)
			}
			wantDarkForBoot(t, r, bootOf(t, m, answerer.BMC))
		})
	})
}
