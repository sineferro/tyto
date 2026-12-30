// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// stepped is the update service of a controller that flashes a BIOS and a BMC image, over a tree of the bundles b1 to b3, each
// stating both; z states b3's image and b1's BIOS. The steps take b1 to b2 and b2 to b3, and the node is at at.
func stepped(t *testing.T, at string) *update.Config {
	t.Helper()
	hw := &platform.Hardware{
		Components: map[string]platform.Component{"bios": {Kind: "bios", Firmware: []string{"fw"}},
			"bmc": {Kind: "bmc", Firmware: []string{"image"}}},
		Wiring: map[string]platform.Wiring{"": {Flash: []string{"bios", "bmc"}}},
	}
	both := func(image, bios string) platform.Bundle {
		return platform.Bundle{Components: map[string]string{"bmc.image": image, "bios.fw": bios}}
	}
	ctx := capability.Context{Hardware: hw, Ledger: update.NewLedger(), Bundle: at,
		Bundles: map[string]platform.Bundle{"b1": both("1", "a"), "b2": both("2", "b"), "b3": both("3", "c"),
			"z": both("3", "a")},
		Steps: &platform.Steps{Refusal: "blocked",
			Next: map[string][]string{"b1": {"b2"}, "b2": {"b3"}, "b3": {}, "z": {}}}}
	refusals := map[string]platform.UpdateRefusal{"blocked": {Now: &platform.UpdateAnswer{
		Status: 409, Form: profile.Redfish, Message: "ResourceInUse"}}}
	s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{Refusals: refusals}})
	if err != nil {
		t.Fatal(err)
	}
	return s.Writes(controller.Writes{}).Update
}

func slot(component, firmware, slot, version string) machine.WriteSlot {
	return machine.WriteSlot{Component: component, Firmware: firmware, Slot: slot, Version: version}
}

func TestFirmwareUpdateSteps(t *testing.T) {
	held := func(image, bios string, pending ...statekey.Key) machine.Instant {
		v := map[statekey.Key]string{statekey.Slot("bmc", "image", statekey.Active): image,
			statekey.Slot("bios", "fw", statekey.Active): bios}
		for _, k := range pending {
			v[k] = "3"
		}
		return snapOf(v)
	}
	biosAt := func(v string) []machine.WriteSlot {
		return []machine.WriteSlot{slot("bios", "fw", statekey.Pending, v)}
	}
	imageAt := func(v string) []machine.WriteSlot {
		return []machine.WriteSlot{slot("bmc", "image", statekey.Pending, v)}
	}
	t.Run("T-MODEL-452", func(t *testing.T) {
		u := stepped(t, "b1")
		if u.Follows == nil || u.Blocked != "blocked" {
			t.Fatalf("the update judges by %v naming %q, want the steps and their refusal", u.Follows != nil, u.Blocked)
		}
		for _, c := range []struct {
			name   string
			at     string
			active [2]string
			writes []machine.WriteSlot
			want   bool
		}{
			{"a first image on the way to the bundle that follows", "b1", [2]string{"1", "a"}, biosAt("b"), true},
			{"a first image heading for a bundle that does not follow", "b1", [2]string{"1", "a"}, biosAt("c"), false},
			{"a first image that skips to the bundle after", "b1", [2]string{"1", "a"}, imageAt("3"), false},
			{"a first image that turns a part back", "b2", [2]string{"2", "b"}, imageAt("1"), false},
			{"the image a node already runs", "b2", [2]string{"2", "b"}, imageAt("2"), true},
			{"an image that completes the bundle that follows", "b1", [2]string{"1", "a"},
				append(biosAt("b"), imageAt("2")...), true},
		} {
			t.Run(c.name, func(t *testing.T) {
				u := stepped(t, c.at)
				if got := u.Follows(held(c.active[0], c.active[1]), c.writes); got != c.want {
					t.Errorf("Follows = %v, want %v", got, c.want)
				}
			})
		}
	})
	t.Run("T-MODEL-453", func(t *testing.T) {
		u := stepped(t, "b1")
		staged := statekey.Slot("bmc", "image", statekey.Pending)
		if !u.Follows(held("1", "a"), biosAt("a")) {
			t.Fatal("an image that leaves the node's own bundle is refused with nothing staged")
		}
		if u.Follows(held("1", "a", staged), biosAt("a")) {
			t.Error("an image that completes a bundle that does not follow, with a pending slot staged, is allowed")
		}
		if u.Follows(held("1", "a", statekey.Slot("bmc", "image", statekey.Applying)), biosAt("a")) {
			t.Error("an image that completes a bundle that does not follow, with an image being applied, is allowed")
		}
		if !u.Follows(held("1", "a", staged), imageAt("1")) {
			t.Error("an image that sets the staged slot back is refused: its own version wins over the pending one")
		}
		dark := machinetest.New(clock.NewDriven(time.Unix(0, 0)), map[statekey.Key]machine.Value{
			statekey.Slot("bmc", "image", statekey.Active): {Text: "1", Validity: machine.Valid},
			statekey.Slot("bios", "fw", statekey.Active):   {Text: "a", Validity: machine.Valid},
			staged: {Text: "3", Validity: machine.Unpowered}}).View()
		if !u.Follows(dark, biosAt("a")) {
			t.Error("a pending slot that cannot be read is counted as staged")
		}
	})
	t.Run("a context with no steps gives an update nothing judges", func(t *testing.T) {
		ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{}})
		if err != nil {
			t.Fatal(err)
		}
		if u := s.Writes(controller.Writes{}).Update; u.Follows != nil || u.Blocked != "" {
			t.Errorf("the update judges by steps with none given: %v %q", u.Follows != nil, u.Blocked)
		}
	})
}
