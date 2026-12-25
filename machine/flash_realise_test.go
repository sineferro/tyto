// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// A reset realises every pending image it reaches by its own strength, whatever each part does with it.
func TestRealisingEverywhere(t *testing.T) {
	images := func(hw *platform.Hardware) []string {
		var out []string
		for id, c := range hw.Components {
			for _, fw := range c.Firmware {
				out = append(out, id+"."+fw)
			}
		}
		slices.Sort(out)
		return out
	}
	stageAll := func(t *testing.T, m *machine.Core, imgs []string) {
		for _, img := range imgs {
			part, fw, _ := strings.Cut(img, ".")
			mustDo(t, m, cmd(operator, machine.WriteSlot{Component: part, Firmware: fw, Slot: statekey.Pending,
				Version: "new"}), machine.Applied)
		}
	}
	realised := func(m *machine.Core, imgs []string) []string {
		var out []string
		for _, img := range imgs {
			part, fw, _ := strings.Cut(img, ".")
			if v, ok := m.View().Value(statekey.Slot(part, fw, statekey.Active)); ok && v.Text == "new" {
				if _, still := m.View().Value(statekey.Slot(part, fw, statekey.Pending)); !still {
					out = append(out, img)
				}
			}
		}
		return out
	}
	t.Run("every synthetic image by its class, and none by a weaker reset", func(t *testing.T) {
		hw, _ := modelledPlatform(t)
		imgs := images(hw)
		if len(imgs) != 6 {
			t.Fatalf("the synthetic platform has %d images, want 6", len(imgs))
		}
		for _, c := range []struct {
			name string
			act  []machine.Command
			want []string
		}{
			{"a host reset", []machine.Command{reset(bmc, machine.HostReset)}, []string{"bios.fw"}},
			{"a DC cycle", []machine.Command{reset(bmc, machine.DCCycle)}, []string{"bios.fw"}},
			{"an AC cycle", []machine.Command{reset(operator, machine.ACCycle)}, imgs},
			{"AC off and on", []machine.Command{feedOff, feedOn}, imgs},
			{"a power-off", []machine.Command{hostTo(machine.Off)}, nil},
			{"a power-off and a power-on", []machine.Command{hostTo(machine.Off), hostTo(machine.On)}, []string{"bios.fw"}},
			{"a power-on of a host that is on", []machine.Command{hostTo(machine.On)}, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				m := modelledMachine(t)
				stageAll(t, m, imgs)
				for _, a := range c.act {
					mustDo(t, m, a, machine.Applied)
				}
				if got := realised(m, imgs); !slices.Equal(got, c.want) {
					t.Errorf("realised %q\nwant %q", got, c.want)
				}
			})
		}
	})
	t.Run("a part with no chart is realised by the resets of the computer its flasher is wired to", func(t *testing.T) {
		hw, state := modelledPlatform(t)
		hw.FirmwareRules["relay-controller.fw"] = platform.FirmwareRule{RealisedBy: string(machine.HostReset)}
		hw.FirmwareRules["psu.fw"] = platform.FirmwareRule{RealisedBy: string(machine.HostReset)}
		imgs := images(hw)
		m := build(t, rigOpts{hw: hw, state: state})
		stageAll(t, m, imgs)
		mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
		want := []string{"bios.fw", "relayctl.fw"}
		if got := realised(m, imgs); !slices.Equal(got, want) {
			t.Errorf("a host reset realised %q\nwant %q: the flashes under the host, not the charted PSUs", got, want)
		}
		mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
		if got := realised(m, imgs); !slices.Equal(got, imgs) {
			t.Errorf("an AC cycle left %d of %d images pending", len(imgs)-len(got), len(imgs))
		}
	})
	t.Run("a reset of one computer leaves the images placed under another, or under none", func(t *testing.T) {
		hw := twinHardware()
		hw.Components = map[string]platform.Component{"ga": {Kind: "gpu", Firmware: []string{"fw"}},
			"gb": {Kind: "gpu", Firmware: []string{"fw"}}, "gc": {Kind: "gpu", Firmware: []string{"fw"}}}
		hw.FirmwareRules = map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: string(machine.HostReset)}}
		hw.Wiring = map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"ga"}},
			"armbmc": {Power: "arm", Flash: []string{"gb"}}, "relay": {Flash: []string{"gc"}}}
		state := map[statekey.Key]machine.Value{nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn),
			armPower: valid(statekey.PowerOn)}
		imgs := images(hw)
		m := build(t, rigOpts{hw: hw, state: state})
		stageAll(t, m, imgs)
		armReset := cmd(armBMC, machine.Reset{Target: "arm", Class: machine.HostReset})
		for _, c := range []struct {
			reset machine.Command
			want  []string
		}{{reset(bmc, machine.HostReset), []string{"ga.fw"}}, {armReset, []string{"ga.fw", "gb.fw"}}} {
			mustDo(t, m, c.reset, machine.Applied)
			if got := realised(m, imgs); !slices.Equal(got, c.want) {
				t.Errorf("after a reset of %s realised %q, want %q", c.reset.Act.(machine.Reset).Target, got, c.want)
			}
		}
	})
	t.Run("a part that takes a reset as another event realises by the reset", func(t *testing.T) {
		hw := rigHardware()
		hw.FirmwareRules["gpu.fw"] = platform.FirmwareRule{RealisedBy: string(machine.DCCycle)}
		m := build(t, rigOpts{hw: hw})
		applied(t, m, stageImage("gpu1", "2.0"), reset(bmc, machine.HostReset))
		if v := read(m.View(), gpuStaged); v[gpuStaged] != valid("2.0") {
			t.Fatalf("gpu %+v after a host reset, want still pending", v)
		}
		mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
		if v := read(m.View(), gpuActive, gpuStaged); v[gpuActive] != valid("2.0") || len(v) != 1 {
			t.Errorf("gpu %+v after a DC cycle it sees as PERST, want the image realised", v)
		}
	})
}

// hostTo is the host's controller asking its power for op.
func hostTo(op machine.PowerOp) machine.Command {
	return cmd(bmc, machine.Power{Computer: "host", Op: op})
}

// A computer that went off, by whoever's act, takes the images that a DC cycle or a restart realises as its power comes on,
// once, and those of its own parts alone.
func TestPowerOnRealises(t *testing.T) {
	hw := twinHardware()
	hw.Components = map[string]platform.Component{"ga": {Kind: "gpu", Firmware: []string{"fw"}},
		"gb": {Kind: "gpu", Firmware: []string{"fw"}}, "ca": {Kind: "cpld", Firmware: []string{"fw"}},
		"rom": {Kind: "bios", Firmware: []string{"fw"}}}
	hw.FirmwareRules = map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: string(machine.DCCycle)},
		"cpld.fw": {RealisedBy: string(machine.ACCycle)}, "bios.fw": {RealisedBy: string(machine.HostReset)}}
	hw.Wiring = map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"ga", "ca", "rom"}},
		"armbmc": {Power: "arm", Flash: []string{"gb"}}}
	hw.Statechart["host"] = chart("", []string{statekey.PowerRegion, statekey.BootProgress},
		map[string]string{"ac-loss": "propagate"}, nil)
	for _, off := range []machine.PowerOp{machine.Off, machine.Shutdown} {
		t.Run("after its "+string(off), func(t *testing.T) {
			m, clk := driven(t, rigOpts{hw: hw, hosts: none(machine.OSHonours), state: map[statekey.Key]machine.Value{
				nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn), armPower: valid(statekey.PowerOn),
				hostBoot: valid(complete)},
				delays: map[string]machine.Delays{"host": {On: 2 * time.Second, Off: 3 * time.Second}}})
			for _, part := range []string{"ga", "gb", "ca", "rom"} {
				mustDo(t, m, stageImage(part, "2"), machine.Applied)
			}
			pending := func(when string, want ...string) {
				t.Helper()
				for _, part := range []string{"ga", "gb", "ca", "rom"} {
					if _, held := m.View().Value(staged(part)); held != slices.Contains(want, part) {
						t.Errorf("%s, that the image of %s is pending is %v", when, part, held)
					}
				}
			}
			mustDo(t, m, hostTo(off), machine.Applied)
			clk.Advance(time.Minute)
			wantValue(t, m, hostPower, statekey.PowerOff, "after the "+string(off))
			pending("off", "ga", "gb", "ca", "rom")
			mustDo(t, m, hostTo(machine.On), machine.Applied)
			pending("powering on", "ga", "gb", "ca", "rom")
			seq := m.View().Seq()
			clk.Advance(2 * time.Second)
			pending("on", "gb", "ca")
			wantValue(t, m, active("ga"), "2", "on")
			wantValue(t, m, active("rom"), "2", "on")
			clk.Advance(time.Hour)
			var realised int
			for _, b := range since(t, m, seq) {
				for _, e := range b.Events {
					if e.Key == active("ga") {
						realised++
					}
				}
			}
			if realised != 1 {
				t.Errorf("the image was realised %d times, want once", realised)
			}
		})
	}
}

// Which parts a reset reaches, and which rule names an image's class.
func TestRealisingScope(t *testing.T) {
	hw := rigHardware()
	hw.Components["psu1"] = platform.Component{Kind: "psu", Firmware: []string{"fw"}}
	hw.Components["pexport"] = platform.Component{Kind: "port", Firmware: []string{"fw"}}
	hw.Components["nic1"] = platform.Component{Kind: "nic", Class: "x", Firmware: []string{"fw"}}
	hw.FirmwareRules["psu.fw"] = platform.FirmwareRule{RealisedBy: string(machine.HostReset)}
	hw.FirmwareRules["port.fw"] = platform.FirmwareRule{RealisedBy: string(machine.HostReset)}
	hw.FirmwareRules["nic.fw"] = platform.FirmwareRule{RealisedBy: string(machine.ACCycle)}
	hw.FirmwareRules["nic/x.fw"] = platform.FirmwareRule{RealisedBy: string(machine.HostReset)}
	state := powered()
	for _, p := range []string{"psu1", "pexport", "nic1"} {
		state[statekey.Slot(p, "fw", statekey.Active)] = valid("1")
	}
	m := build(t, rigOpts{hw: hw, state: state})
	for _, p := range []string{"psu1", "pexport", "nic1"} {
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: p, Firmware: "fw", Slot: statekey.Pending, Version: "2"}),
			machine.Applied)
	}
	mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
	for p, want := range map[string]string{"psu1": "1", "pexport": "2", "nic1": "2"} {
		k := statekey.Slot(p, "fw", statekey.Active)
		if v := read(m.View(), k); v[k] != valid(want) {
			t.Errorf("%s active %+v after the host's reset, want %s", p, v, want)
		}
	}
}

// fwHardware is a host with a CPLD that sees host resets and DC cycles but not AC cycles, holding firmware an
// AC cycle realises, and a BMC whose image a BMC reset realises. The BMC's controller flashes only the CPLD.
func fwHardware() *platform.Hardware {
	const p = "propagate"
	activation := []string{"firmware-activation"}
	return &platform.Hardware{
		SKU:       "fw",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{"cpld1": {Kind: "cpld", Firmware: []string{"fw"}},
			"bmc0": {Kind: "bmc", Firmware: []string{"image"}}},
		Power:  platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"cpld*"}}},
		FirmwareRules: map[string]platform.FirmwareRule{"cpld.fw": {RealisedBy: "ac-cycle"},
			"bmc.image": {RealisedBy: "controller-reset"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion},
				map[string]string{"host-reset": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"cpld1": chart("host", activation, map[string]string{"host-reset": p, "dc-cycle": p}, nil),
			"bmc0":  chart("host", activation, map[string]string{"host-reset": p, "dc-cycle": p, "ac-cycle": p}, nil),
		},
	}
}

var (
	cpldStaged = statekey.Slot("cpld1", "fw", statekey.Pending)
	bmcStaged  = statekey.Slot("bmc0", "image", statekey.Pending)
	bmcActive  = statekey.Slot("bmc0", "image", statekey.Active)
)

func fwState() map[statekey.Key]machine.Value {
	return map[statekey.Key]machine.Value{nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn),
		statekey.Slot("cpld1", "fw", statekey.Active): valid("1.0"), bmcActive: valid("1.0")}
}

func TestRealising(t *testing.T) {
	t.Run("an image waits through weaker resets; an AC cycle realises it, though its part ignores it", func(t *testing.T) {
		m := build(t, rigOpts{hw: fwHardware(), state: fwState()})
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "cpld1", Firmware: "fw", Slot: statekey.Pending, Version: "2"}),
			machine.Applied)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "bmc0", Firmware: "image", Slot: statekey.Pending, Version: "2"}),
			machine.Applied)
		for _, c := range []machine.ResetClass{machine.HostReset, machine.DCCycle} {
			mustDo(t, m, reset(bmc, c), machine.Applied)
			if v := read(m.View(), cpldStaged, bmcStaged); len(v) != 2 {
				t.Fatalf("after a %s the pending slots are %+v, want both still pending", c, v)
			}
		}
		mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
		cpldActive := statekey.Slot("cpld1", "fw", statekey.Active)
		v := read(m.View(), cpldStaged, bmcStaged, bmcActive, cpldActive)
		if v[bmcActive] != valid("2") || v[cpldActive] != valid("2") || len(v) != 2 {
			t.Errorf("after an AC cycle %+v: want both images realised", v)
		}
	})
	t.Run("a controller writes only the pending slot of what it flashes", func(t *testing.T) {
		m := build(t, rigOpts{hw: fwHardware(), state: fwState()})
		write := func(component, firmware, slot string) machine.Command {
			return cmd(bmc, machine.WriteSlot{Component: component, Firmware: firmware, Slot: slot, Version: "2"})
		}
		mustDo(t, m, write("cpld1", "fw", statekey.Pending), machine.Applied)
		mustDo(t, m, write("cpld1", "fw", statekey.Active), machine.Refused)
		mustDo(t, m, write("bmc0", "image", statekey.Pending), machine.Unreachable)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "cpld1", Firmware: "oprom", Slot: statekey.Pending,
			Version: "2"}), machine.Invalid)
		if b := allBatches(t, m); len(b) != 1 {
			t.Errorf("batches %+v, want only the controller's pending write", b)
		}
	})
}
