// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

// words says whether v is one of the words the machine holds at k, or any word where it holds no closed list.
func words(k statekey.Key, v string) bool {
	switch {
	case k == statekey.UnitPower:
		return slices.Contains(statekey.UnitStates, v)
	case k.Class() != statekey.RegionKey:
		return true
	case k.Name() == statekey.PowerRegion:
		return slices.Contains(statekey.PowerStates, v)
	case k.Name() == statekey.BootEnabled:
		return slices.Contains(statekey.Enablements, v)
	case k.Name() == statekey.BootProgress:
		return v != "None"
	}
	return true
}

func TestMachineWords(t *testing.T) {
	t.Run("the machine holds only its own words through a power-on, a shutdown and a boot override", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: time.Second,
			Off: time.Second}}, hosts: none(machine.OSHonours)})
		applied(t, m, bootReq("Pxe", "", true), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, bootReq("Hdd", "", false), shutdown)
		clk.Advance(time.Hour)
		applied(t, m, bootReq("", "", false), feedOff)
		seen := map[string]bool{}
		for _, b := range allBatches(t, m) {
			for _, e := range b.Events {
				if e.Gone {
					continue
				}
				if !words(e.Key, e.Value.Text) {
					t.Errorf("batch %+v: %s = %q, not a word the machine has", b.Cause, e.Key, e.Value.Text)
				}
				if e.Key.Class() == statekey.RegionKey && e.Key.Owner() == "host" {
					seen[e.Key.Name()+"="+e.Value.Text] = true
				}
			}
		}
		for _, w := range []string{"power=off", "power=powering-on", "power=on", "power=powering-off", "boot-enabled=continuous",
			"boot-enabled=once", "boot-progress=none"} {
			if !seen[w] {
				t.Errorf("the walk never held %s, so the test checked nothing of it; held %v", w, seen)
			}
		}
	})
	t.Run("a Redfish form of a machine word is no state of a machine", func(t *testing.T) {
		for name, edit := range map[string]func(map[statekey.Key]machine.Value){
			"a computer's power On":         func(s map[statekey.Key]machine.Value) { s[hostPower] = valid("On") },
			"a component's power Off":       func(s map[statekey.Key]machine.Value) { s[pw("psu1")] = valid("Off") },
			"a computer's power PoweringOn": func(s map[statekey.Key]machine.Value) { s[hostPower] = valid("PoweringOn") },
			"an enablement Once":            func(s map[statekey.Key]machine.Value) { s[bootEnabled] = valid("Once") },
			"an enablement of no word":      func(s map[statekey.Key]machine.Value) { s[bootEnabled] = valid("sometimes") },
			"a key that parses to nothing":  func(s map[statekey.Key]machine.Value) { s["bogus"] = valid("1") },
			"a key of a bad owner":          func(s map[statekey.Key]machine.Value) { s["Host.Power"] = valid("on") },
		} {
			state := powered()
			state[bootEnabled] = valid(statekey.Continuous)
			edit(state)
			tryNew(t, name, machine.Config{SKU: "rig", Hardware: rigHardware(), State: state}, false)
		}
		state := powered()
		state[bootEnabled] = valid(statekey.Continuous)
		tryNew(t, "the machine's own words", machine.Config{SKU: "rig", Hardware: rigHardware(), State: state}, true)
	})
}

// gatedBy is the rig with the host's power-on gated by text.
func gatedBy(text string) *platform.Hardware {
	hw := rigHardware()
	c := hw.Statechart["host"]
	c.Guards = map[string]string{"power-on": text}
	hw.Statechart["host"] = c
	return hw
}

func TestGuardWords(t *testing.T) {
	cfg := func(text string) machine.Config {
		return machine.Config{SKU: "rig", Hardware: gatedBy(text), State: powered()}
	}
	t.Run("a guard names a word of the mirrored key's vocabulary", func(t *testing.T) {
		for _, text := range []string{"mirror(psu1.power) == on", "mirror(psu1.power) != powering-off",
			"mirror(node.power) == main", "mirror(host.boot-enabled) == continuous",
			"mirror(host.boot-progress) == AnyWordAtAll", "mirror(q:psu1.serial) == 12"} {
			tryNew(t, text, cfg(text), true)
		}
	})
}

// Every key that a hardware file's guard may read is one the machine of the file may hold.
func TestGuardKeys(t *testing.T) {
	hw := rigHardware()
	hw.Links = map[string]platform.Link{"pex1": {Width: 4}}
	hw.Hosts = map[string]platform.Host{"host": {NoBoot: "Stuck"}}
	hosts := map[string]machine.Host{"host": {OS: machine.OSHonours, Post: []machine.Step{{State: "Booted"}}, Complete: "Booted",
		NoBoot: "Stuck", SettingsPart: "bios", SettingsFirmware: "fw", Failures: []string{"Base.1.0.InternalError"}}}
	m, _ := driven(t, rigOpts{hw: hw, state: with(powered(), hostBoot, "Booted"), hosts: hosts})
	taken := 0
	guarded := func(k statekey.Key) {
		word := "x"
		if states := statekey.States(k); states != nil {
			word = states[0]
		}
		c := hw.Statechart["host"]
		c.Guards = map[string]string{"power-on": "mirror(" + k.String() + ") == " + word}
		hw.Statechart["host"] = c
		if _, err := hw.Rules(); err != nil {
			return
		}
		if taken++; !m.MayHold(k) {
			t.Errorf("a guard may read %s, which the machine never holds", k)
		}
	}
	for _, owner := range []string{statekey.Unit, "host", "gpu1", "pex1", "fan1", "gone"} {
		for _, word := range slices.Concat(statekey.RegionWords, statekey.ItemWords) {
			guarded(statekey.Region(owner, word))
		}
		for _, fault := range statekey.FaultWords {
			guarded(statekey.Faulted(owner, fault))
		}
		for _, slot := range append(slices.Clone(statekey.Slots), statekey.Applying) {
			guarded(statekey.Slot(owner, "fw", slot))
		}
	}
	if taken < 40 {
		t.Errorf("only %d keys may be read, so this proves little", taken)
	}
}

func TestHardwareWords(t *testing.T) {
	with := func(edit func(*platform.Hardware)) machine.Config {
		hw := rigHardware()
		edit(hw)
		return machine.Config{SKU: "rig", Hardware: hw, State: powered(), Clock: clock.NewDriven(epoch), History: 8}
	}
	setEvents := func(ev map[string]string) func(*platform.Hardware) {
		return func(hw *platform.Hardware) {
			c := hw.Statechart["psu1"]
			c.ParentEvents = ev
			hw.Statechart["psu1"] = c
		}
	}
	setClass := func(class string) func(*platform.Hardware) {
		return func(hw *platform.Hardware) {
			hw.FirmwareRules["bios.fw"] = platform.FirmwareRule{RealisedBy: class}
			if class == fw.ControllerReset {
				// A controller's own image is on standby power, which no host event takes.
				c := hw.Statechart["bios"]
				c.ParentEvents = map[string]string{"ac-loss": platform.Propagate}
				hw.Statechart["bios"] = c
			}
		}
	}
	setRequest := func(request string) func(*platform.Hardware) {
		return func(hw *platform.Hardware) {
			hw.Power.Constraints = map[string]platform.Constraint{"x": {Require: "count(psu, healthy) >= 0", For: request}}
		}
	}
	t.Run("every word the machine lists is taken", func(t *testing.T) {
		for _, ev := range platform.Events {
			tryNew(t, ev, with(setEvents(map[string]string{ev: platform.Propagate})), true)
			tryNew(t, ev, with(setEvents(map[string]string{"ac-loss": ev})), true)
		}
		for _, c := range platform.ResetClasses {
			tryNew(t, c, with(setClass(c)), true)
		}
		for _, r := range platform.Requests {
			tryNew(t, r, with(setRequest(r)), true)
		}
	})
	t.Run("a hardware file that roost refuses is refused, and said to be in its words", func(t *testing.T) {
		m, err := machine.New(with(setRequest("perst")))
		if m != nil || !errors.Is(err, machine.ErrConfig) || !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("New = %v, %v; want it refused with the platform's own refusal", m, err)
		}
	})
}
