// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

var satellite = machine.Source{Kind: machine.Controller, ID: "satellite"}

// slotParts are the parts of slotHardware with firmware, each holding one image whose class is its name's.
var slotParts = map[string]string{"bios": fw.HostReset, "cpld1": fw.DCCycle, "gpu1": fw.ACCycle, "bmc0": fw.ControllerReset,
	"satellite0": fw.ControllerReset, "fru1": fw.None}

// slotHardware is one host whose BMC flashes, besides its own image, parts realised by each class, none with a
// chart of its own; the relayed controller flashes only its own image.
func slotHardware() *platform.Hardware {
	hw := &platform.Hardware{
		SKU:           "slots",
		Computers:     map[string]platform.Computer{"host": {}},
		Components:    map[string]platform.Component{},
		Power:         platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		FirmwareRules: map[string]platform.FirmwareRule{},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"bios", "cpld1", "gpu1", "bmc0", "fru1"}},
			"satellite": {Flash: []string{"satellite0"}}},
		Statechart: map[string]platform.Chart{"host": chart("", []string{machine.PowerRegion},
			map[string]string{"ac-loss": "propagate"}, nil)},
	}
	for part, class := range slotParts {
		kind := part[:len(part)-1]
		if part == "bios" {
			kind = part
		}
		hw.Components[part] = platform.Component{Kind: kind, Firmware: []string{"fw"}}
		hw.FirmwareRules[kind+".fw"] = platform.FirmwareRule{RealisedBy: class}
	}
	return hw
}

func slotState() map[machine.Key]machine.Value {
	s := map[machine.Key]machine.Value{nodePower: valid(machine.Main), hostPower: valid(machine.PowerOn)}
	for part := range slotParts {
		s[active(part)] = valid("1")
	}
	return s
}

func active(part string) machine.Key { return machine.Slot(part, "fw", machine.Active) }

func staged(part string) machine.Key { return machine.Slot(part, "fw", machine.Pending) }

func ownReset(from machine.Source, controller string) machine.Command {
	return cmd(from, machine.Reset{Target: controller, Class: machine.ControllerReset})
}

// wantSlot requires part's image to be active at act, and pending at pend or not pending when pend is empty.
func wantSlot(t testing.TB, s machine.Instant, part, act, pend string) {
	t.Helper()
	want := map[machine.Key]machine.Value{active(part): valid(act)}
	if pend != "" {
		want[staged(part)] = valid(pend)
	}
	if got := read(s, active(part), staged(part)); !reflect.DeepEqual(got, want) {
		t.Errorf("%s slots %+v, want %+v", part, got, want)
	}
}

func TestSlotClasses(t *testing.T) {
	t.Run("T-MODEL-032", func(t *testing.T) {
		for _, c := range []struct {
			part     string
			realise  machine.Command
			weaker   []machine.Command
			stronger []machine.Command
		}{
			{"bios", reset(bmc, machine.HostReset), []machine.Command{ownReset(bmc, "bmc")}, nil},
			{"cpld1", reset(bmc, machine.DCCycle), []machine.Command{reset(bmc, machine.HostReset), ownReset(bmc, "bmc")}, nil},
			{"gpu1", reset(operator, machine.ACCycle),
				[]machine.Command{reset(bmc, machine.HostReset), reset(bmc, machine.DCCycle), ownReset(bmc, "bmc")}, nil},
			{"bmc0", ownReset(bmc, "bmc"),
				[]machine.Command{reset(bmc, machine.HostReset), reset(bmc, machine.DCCycle), ownReset(satellite, "satellite")},
				[]machine.Command{reset(operator, machine.ACCycle)}},
		} {
			m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
			write := cmd(bmc, machine.WriteSlot{Component: c.part, Firmware: "fw", Slot: machine.Pending, Version: "2"})
			mustDo(t, m, write, machine.Applied)
			for _, w := range c.weaker {
				mustDo(t, m, w, machine.Applied)
				wantSlot(t, m.View(), c.part, "1", "2")
			}
			mustDo(t, m, c.realise, machine.Applied)
			wantSlot(t, m.View(), c.part, "2", "")
			for _, s := range c.stronger {
				m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
				applied(t, m, write, s)
				wantSlot(t, m.View(), c.part, "2", "")
			}
		}
	})
}

func TestOwnReset(t *testing.T) {
	stage := func(m machine.Machine, parts ...string) {
		for _, p := range parts {
			mustDo(t, m, stageImage(p, "2"), machine.Applied)
		}
	}
	t.Run("a controller's own reset realises its class in what it flashes, and changes nothing else", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		stage(m, "bmc0", "satellite0", "bios", "cpld1", "gpu1")
		seq := m.View().Seq()
		mustDo(t, m, ownReset(bmc, "bmc"), machine.Applied)
		wantBatches(t, since(t, m, seq), batch(ownReset(bmc, "bmc"), epoch, set(active("bmc0"), "2"),
			machine.Change{Key: staged("bmc0"), Gone: true}))
		for _, p := range []string{"satellite0", "bios", "cpld1", "gpu1"} {
			wantSlot(t, m.View(), p, "1", "2")
		}
	})
	t.Run("the operator resets any controller; a controller only itself", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		stage(m, "bmc0", "satellite0")
		mustDo(t, m, ownReset(satellite, "bmc"), machine.Unreachable)
		mustDo(t, m, ownReset(machine.Source{Kind: machine.Computer, ID: "host"}, "bmc"), machine.Unreachable)
		wantSlot(t, m.View(), "bmc0", "1", "2")
		mustDo(t, m, ownReset(operator, "satellite"), machine.Applied)
		wantSlot(t, m.View(), "satellite0", "2", "")
	})
	t.Run("a controller reset names a wired controller, and a computer reset no controller", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		stage(m, "bmc0", "bios")
		for _, c := range []machine.Command{ownReset(operator, "host"), ownReset(operator, "dpu"), ownReset(operator, ""),
			cmd(operator, machine.Reset{Target: "bmc", Class: machine.HostReset})} {
			mustDo(t, m, c, machine.Invalid)
		}
		wantSlot(t, m.View(), "bmc0", "1", "2")
		wantSlot(t, m.View(), "bios", "1", "2")
	})
	t.Run("without AC a controller reset is refused and realises nothing", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		stage(m, "bmc0")
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}), machine.Applied)
		seq := m.View().Seq()
		for _, from := range []machine.Source{operator, bmc} {
			refusedBy(t, m, ownReset(from, "bmc"), "ac-off")
		}
		nothingPublished(t, m, seq, "refused resets")
		wantSlot(t, m.View(), "bmc0", "1", "2")
	})
	t.Run("without AC a controller's commands are refused, and the operator's are not", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}), machine.Applied)
		seq := m.View().Seq()
		write := machine.WriteSlot{Component: "fru1", Firmware: "fw", Slot: machine.Pending, Version: "2"}
		refusedBy(t, m, cmd(bmc, write), "ac-off")
		refusedBy(t, m, cmd(bmc, machine.Boot{Computer: "host", Target: "Pxe"}), "ac-off")
		nothingPublished(t, m, seq, "a controller's commands with no AC")
		mustDo(t, m, cmd(operator, write), machine.Applied)
	})
	t.Run("on standby with the host off a controller reset realises its image", func(t *testing.T) {
		s := slotState()
		s[nodePower], s[hostPower] = valid(machine.Standby), valid(machine.PowerOff)
		m := build(t, rigOpts{hw: slotHardware(), state: s})
		stage(m, "bmc0")
		mustDo(t, m, ownReset(bmc, "bmc"), machine.Applied)
		wantSlot(t, m.View(), "bmc0", "2", "")
	})
	t.Run("with nothing pending a controller reset is applied and publishes nothing", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		mustDo(t, m, ownReset(bmc, "bmc"), machine.Applied)
		nothingPublished(t, m, 0, "a reset with nothing pending")
	})
}

func TestImmediateFirmware(t *testing.T) {
	t.Run("an image no reset need realise goes active as it is written; another waits", func(t *testing.T) {
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		w := cmd(bmc, machine.WriteSlot{Component: "fru1", Firmware: "fw", Slot: machine.Pending, Version: "2"})
		mustDo(t, m, w, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(w, epoch, set(active("fru1"), "2")))
		mustDo(t, m, stageImage("bios", "2"), machine.Applied)
		wantSlot(t, m.View(), "bios", "1", "2")
	})
	t.Run("New refuses an immediate image pending, and a slot with no version", func(t *testing.T) {
		for name, s := range map[string]map[machine.Key]machine.Value{
			"pending immediate": with(slotState(), staged("fru1"), "2"),
			"empty active":      with(slotState(), active("bios"), ""),
			"empty pending":     with(slotState(), staged("bios"), ""),
		} {
			tryNew(t, name, machine.Config{SKU: "slots", Hardware: slotHardware(), State: s}, false)
		}
		tryNew(t, "a waiting image", machine.Config{SKU: "slots", Hardware: slotHardware(),
			State: with(slotState(), staged("bios"), "2")}, true)
	})
}

func TestSlotSnapshots(t *testing.T) {
	staging := func(m machine.Machine) {
		for _, p := range []string{"bios", "cpld1", "gpu1", "bmc0"} {
			mustDo(t, m, stageImage(p, "2"), machine.Applied)
		}
	}
	t.Run("pending images survive a snapshot and realise after it on their own resets", func(t *testing.T) {
		src := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		staging(src)
		blob := saved(t, src)
		m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		mustRestore(t, m, blob)
		keys := []machine.Key{}
		for p := range slotParts {
			keys = append(keys, active(p), staged(p))
		}
		if got, want := read(m.View(), keys...), read(src.View(), keys...); !reflect.DeepEqual(got, want) {
			t.Fatalf("restored slots %+v, want %+v", got, want)
		}
		mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
		wantSlot(t, m.View(), "cpld1", "2", "")
		wantSlot(t, m.View(), "bios", "2", "")
		wantSlot(t, m.View(), "gpu1", "1", "2")
		wantSlot(t, m.View(), "bmc0", "1", "2")
	})
	t.Run("a restore of an immediate image pending, or a slot with no version, is refused", func(t *testing.T) {
		src := build(t, rigOpts{hw: slotHardware(), state: slotState()})
		staging(src)
		blob := saved(t, src)
		for name, f := range map[string]func(map[string]any){
			"pending immediate": func(v map[string]any) {
				stateOf(v)[staged("fru1").String()] = map[string]any{"text": "2", "validity": "valid"}
			},
			"empty pending": func(v map[string]any) { entry(v, staged("bios"))["text"] = "" },
			"empty active":  func(v map[string]any) { entry(v, active("gpu1"))["text"] = "" },
		} {
			m := build(t, rigOpts{hw: slotHardware(), state: slotState()})
			before, seq := saved(t, m), m.View().Seq()
			t.Run(name, func(t *testing.T) {
				refused(t, m, m.Restore(bytes.NewReader(mutate(t, blob, f))), before, seq, machine.ErrSnapshot)
			})
		}
	})
}

func TestSlotRules(t *testing.T) {
	t.Run("New refuses firmware no rule realises, a class rule reaching no classless part", func(t *testing.T) {
		for name, edit := range map[string]func(*platform.Hardware){
			"no rule": func(hw *platform.Hardware) { delete(hw.FirmwareRules, "cpld.fw") },
			"only a class rule": func(hw *platform.Hardware) {
				delete(hw.FirmwareRules, "cpld.fw")
				hw.FirmwareRules["cpld/.fw"] = platform.FirmwareRule{RealisedBy: fw.DCCycle}
			},
		} {
			hw := slotHardware()
			edit(hw)
			tryNew(t, name, machine.Config{SKU: "slots", Hardware: hw, State: slotState()}, false)
		}
	})
	t.Run("a class rule realises the part of that class", func(t *testing.T) {
		hw := slotHardware()
		hw.Components["cpld1"] = platform.Component{Kind: "cpld", Class: "c2", Firmware: []string{"fw"}}
		hw.FirmwareRules["cpld/c2.fw"] = platform.FirmwareRule{RealisedBy: fw.HostReset}
		m := build(t, rigOpts{hw: hw, state: slotState()})
		applied(t, m, stageImage("cpld1", "2"), reset(bmc, machine.HostReset))
		wantSlot(t, m.View(), "cpld1", "2", "")
	})
}
