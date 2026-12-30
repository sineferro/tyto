// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

var (
	epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	hostPower = statekey.Region("host", statekey.PowerRegion)
	hostOrder = statekey.Region("host", statekey.BootEntries)
	operator  = machine.Source{Kind: machine.Operator}
	ctl       = machine.Source{Kind: machine.Controller, ID: "ctl"}
)

const orderAB, orderBA = `["a","b"]`, `["b","a"]`

// world is a machine of one computer and its firmware, a controller wired to both, and that controller's belief over it.
type world struct {
	t    *testing.T
	clk  *clock.Driven
	core *machine.Core
	b    *belief.Machine
	ids  int

	sources map[string]platform.PowerSource // of its hardware
}

func valid(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }

// worldOf is a host that is on, with the boot order a, b, under rules, drawing from seed.
func worldOf(t *testing.T, seed string, rules ...platform.DesyncEffect) *world {
	t.Helper()
	const p = "propagate"
	w := &world{t: t, clk: clock.NewDriven(epoch)}
	var err error
	w.sources = map[string]platform.PowerSource{"feed": {External: true}, "spare": {}}
	w.core, err = machine.New(machine.Config{SKU: "neutral", Clock: w.clk, History: 1 << 12,
		Hardware: &platform.Hardware{SKU: "neutral", Computers: map[string]platform.Computer{"host": {}, "other": {}},
			Components: map[string]platform.Component{"bios": {Kind: "bios", Firmware: []string{"fw"}},
				"bmc": {Kind: "bmc", Firmware: []string{"image"}}, "disk": {Kind: "bios", Firmware: []string{"fw"}},
				"card": {Kind: "card", Choices: map[string]platform.Choice{
					"mode": {Values: []string{"Smart", "Plain"}, RealisedBy: platform.ResetSteps{"host-reset"}}}}},
			Power: platform.Power{Sources: w.sources},
			Wiring: map[string]platform.Wiring{"ctl": {Power: "host", Flash: []string{"bios", "bmc", "card"}},
				"peer": {Power: "other", Flash: []string{"disk"}}},
			Hosts: map[string]platform.Host{"host": {Install: &platform.HostInstall{Part: "bios", State: "New", For: time.Hour}},
				"other": {Install: &platform.HostInstall{Part: "disk", State: "New", For: time.Hour}}},
			FirmwareRules: map[string]platform.FirmwareRule{"bios.fw": {RealisedBy: "host-reset"},
				"bmc.image": {RealisedBy: "controller-reset"}},
			Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion, statekey.BootProgress},
				ParentEvents: map[string]string{"ac-loss": p, "ac-restore": p, "host-reset": p, "dc-cycle": p, "ac-cycle": p},
				Guards:       map[string]string{"dc-cycle": "mirror(other.power) == off"}},
				"other": {Regions: []string{statekey.PowerRegion, statekey.BootProgress},
					ParentEvents: map[string]string{"ac-loss": p, "ac-restore": p,
						"host-reset": p, "dc-cycle": p, "ac-cycle": p}},
				"bios": {Parent: "host", Regions: []string{"firmware-activation"},
					ParentEvents: map[string]string{"host-reset": p, "dc-cycle": p}}}},
		State: map[statekey.Key]machine.Value{statekey.UnitPower: valid(statekey.Main), hostPower: valid(statekey.PowerOn),
			statekey.Region("host", statekey.BootProgress): valid("Booted"), hostOrder: valid(orderAB),
			statekey.Slot("bios", "fw", statekey.Active): valid("1.0"), statekey.Slot("bmc", "image",
				statekey.Active): valid("1.0"),
			statekey.Region("other", statekey.PowerRegion):  valid(statekey.PowerOff),
			statekey.Slot("bmc", "image", statekey.Pending): valid("2.0"), statekey.Serial("bios"): valid("SN-1")},
		Hosts: map[string]machine.Host{"other": {OS: machine.OSHonours}, "host": {Complete: "Booted", OS: machine.OSHonours,
			Post: []machine.Step{{State: "Init", For: time.Second}, {State: "Booted"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.core.Stop)
	w.b, err = belief.New(w.core, belief.Config{ID: "ctl", Computer: "host", Effects: rules, Seed: []byte(seed),
		Clock: w.clk, Next: func() int { w.ids++; return w.ids }})
	if err != nil {
		t.Fatal(err)
	}
	w.core.Hook("ctl", w.b)
	return w
}

// rule is a rule for effect that is armed to apply and shows the truth.
func rule(effect, outcome string) platform.DesyncEffect {
	e := platform.DesyncEffect{Effect: effect, Outcome: outcome}
	if outcome == platform.DesyncDeferred {
		e.Until = "dc-cycle"
	}
	return e
}

func asked(r platform.DesyncEffect) platform.DesyncEffect {
	r.Reports = platform.ReportsAsked
	return r
}

func patterned(r platform.DesyncEffect, p platform.DesyncPattern) platform.DesyncEffect {
	r.Pattern = &p
	return r
}

// install is an image that sets the firmware of part, for computer.
func install(computer, part string) machine.Act {
	return machine.Install{Computer: computer, Images: []machine.InstallImage{{Component: part, Firmware: "fw", Version: "3.0"}}}
}

// order is the boot order the machine holds.
func (w *world) order() string {
	w.t.Helper()
	v, _ := w.core.View().Value(hostOrder)
	return v.Text
}

// arm arms effect for count attempts, 0 for no limit, and returns its id.
func (w *world) arm(effect string, count int) int {
	w.t.Helper()
	id, err := w.b.Arm(belief.Arm{Effect: effect, Count: count})
	if err != nil {
		w.t.Fatalf("Arm(%s) = %v", effect, err)
	}
	return id
}

// write asks for a boot order as the controller does.
func (w *world) write(entries ...string) machine.Result {
	return w.b.Do(machine.Command{From: ctl, Act: machine.BootOrder{Computer: "host", Entries: entries}})
}

// operate is an act of the operator on the machine itself, beneath every belief.
func (w *world) operate(a machine.Act) {
	w.t.Helper()
	if r := w.core.Do(machine.Command{From: operator, Act: a}); r.Outcome != machine.Applied {
		w.t.Fatalf("operator %+v = %+v", a, r)
	}
}

func text(s string) *string { return &s }
