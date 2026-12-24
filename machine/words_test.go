// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

// words says whether v is one of the words the machine holds at k, or any word where it holds no closed list.
func words(k machine.Key, v string) bool {
	switch {
	case k == machine.UnitPower:
		return slices.Contains(machine.UnitStates, v)
	case k.Class() != machine.RegionKey:
		return true
	case k.Name() == machine.PowerRegion:
		return slices.Contains(machine.PowerStates, v)
	case k.Name() == machine.BootEnabled:
		return slices.Contains(machine.Enablements, v)
	case k.Name() == machine.BootProgress:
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
				if e.Key.Class() == machine.RegionKey && e.Key.Owner() == "host" {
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
		for name, edit := range map[string]func(map[machine.Key]machine.Value){
			"a computer's power On":         func(s map[machine.Key]machine.Value) { s[hostPower] = valid("On") },
			"a component's power Off":       func(s map[machine.Key]machine.Value) { s[pw("psu1")] = valid("Off") },
			"a computer's power PoweringOn": func(s map[machine.Key]machine.Value) { s[hostPower] = valid("PoweringOn") },
			"an enablement Once":            func(s map[machine.Key]machine.Value) { s[bootEnabled] = valid("Once") },
			"an enablement of no word":      func(s map[machine.Key]machine.Value) { s[bootEnabled] = valid("sometimes") },
			"a key that parses to nothing":  func(s map[machine.Key]machine.Value) { s["bogus"] = valid("1") },
			"a key of a bad owner":          func(s map[machine.Key]machine.Value) { s["Host.Power"] = valid("on") },
		} {
			state := powered()
			state[bootEnabled] = valid(machine.Continuous)
			edit(state)
			tryNew(t, name, machine.Config{SKU: "rig", Hardware: rigHardware(), State: state}, false)
		}
		state := powered()
		state[bootEnabled] = valid(machine.Continuous)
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
			"mirror(host.boot-progress) == AnyWordAtAll", "mirror(q:psu1.out) == 12"} {
			tryNew(t, text, cfg(text), true)
		}
	})
	t.Run("a guard that names a Redfish form, or a word outside the vocabulary, is refused", func(t *testing.T) {
		for _, text := range []string{"mirror(psu1.power) == On", "mirror(psu1.power) != Off", "mirror(psu1.power) == up",
			"mirror(node.power) == On", "mirror(node.power) == standing", "mirror(host.boot-enabled) == Once",
			"mirror(host.Power) == on", "mirror(psu1) == on"} {
			tryNew(t, text, cfg(text), false)
		}
	})
}

func TestHardwareWords(t *testing.T) {
	const canary = "zq9canary"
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
				c.ParentEvents = map[string]string{"ac-loss": machine.Propagate}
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
		for _, ev := range machine.Events {
			tryNew(t, ev, with(setEvents(map[string]string{ev: machine.Propagate})), true)
			tryNew(t, ev, with(setEvents(map[string]string{"ac-loss": ev})), true)
		}
		for _, c := range machine.ResetClasses {
			tryNew(t, c, with(setClass(c)), true)
		}
		for _, r := range machine.Requests {
			tryNew(t, r, with(setRequest(r)), true)
		}
	})
	t.Run("a word of no list is refused with its own sentinel, quoting none of it", func(t *testing.T) {
		for name, c := range map[string]struct {
			cfg  machine.Config
			want error
		}{
			"an unknown parent event":  {with(setEvents(map[string]string{canary: machine.Propagate})), machine.ErrEvent},
			"an unknown event action":  {with(setEvents(map[string]string{"ac-loss": canary})), machine.ErrEvent},
			"an unknown reset class":   {with(setClass(canary)), machine.ErrResetClass},
			"a reset class of no case": {with(setClass("Host-Reset")), machine.ErrResetClass},
			"an unknown request":       {with(setRequest(canary)), machine.ErrRequest},
			"the old word for a controller's reset, as an event": {
				with(setEvents(map[string]string{"bmc-reset": machine.Propagate})), machine.ErrEvent},
			"the old word for a controller's reset, as a class": {with(setClass("bmc-reset")), machine.ErrResetClass},
			"an event no computer asks":                         {with(setRequest("perst")), machine.ErrRequest},
		} {
			m, err := machine.New(c.cfg)
			if m != nil {
				m.Stop()
			}
			if !errors.Is(err, c.want) || !errors.Is(err, machine.ErrConfig) || strings.Contains(err.Error(), canary) {
				t.Errorf("%s: %v, want %v wrapping ErrConfig, quoting nothing", name, err, c.want)
			}
		}
	})
}

func TestChartEvents(t *testing.T) {
	for name, events := range map[string]map[string]string{
		"an event no parent sends":   {"sideways": "propagate"},
		"an action that is no event": {"power-off": "sideways"},
	} {
		t.Run(name, func(t *testing.T) {
			hw := rigHardware()
			hw.Statechart["nic1"] = chart("host", []string{machine.PowerRegion}, events, nil)
			tryNew(t, name, machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
		})
	}
	hw := rigHardware()
	hw.Statechart["nic1"] = chart("host", []string{machine.PowerRegion}, map[string]string{"dc-cycle": "power-off"}, nil)
	build(t, rigOpts{hw: hw})
}
