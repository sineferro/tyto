// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

var press = cmd(operator, machine.Power{Computer: "host", Op: machine.Button})

// nothingPublished requires the machine to have published nothing after seq.
func nothingPublished(t testing.TB, m machine.Machine, seq uint64, what string) {
	t.Helper()
	if b := since(t, m, seq); len(b) != 0 {
		t.Errorf("%s published %+v", what, b)
	}
}

func refusedBy(t testing.TB, m machine.Machine, c machine.Command, constraint string) {
	t.Helper()
	if got := m.Do(c); got.Outcome != machine.Refused || got.Constraint != constraint {
		t.Errorf("Do(%+v) = %+v, want refused by %q", c.Act, got, constraint)
	}
}

// An operator's physical act is never refused; a controller's request is.
func TestPhysicalActs(t *testing.T) {
	twinDark := func() map[machine.Key]machine.Value {
		s := twinOff()
		s[nodePower] = valid(machine.ACOff)
		return s
	}
	t.Run("a button with AC off does nothing; a controller's power-on is refused", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinDark()})
		mustDo(t, m, press, machine.Applied)
		nothingPublished(t, m, 0, "a button with AC off")
		refusedBy(t, m, hostOn, "ac-off")
		nothingPublished(t, m, 0, "a refused power-on")
	})
	t.Run("a button mid-transition is moot; a controller's request is refused", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, press, machine.Applied)
		refusedBy(t, m, hostOn, "transition")
		nothingPublished(t, m, seq, "a button mid-transition")
		clk.Advance(time.Second)
		if b := since(t, m, seq); len(b) != 1 || b[0].Cause.From != sched {
			t.Errorf("after the delay %+v, want the power-off to end", b)
		}
	})
	t.Run("a button whose guard fails does nothing; a controller's power-on is refused", func(t *testing.T) {
		state := standby()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{state: state})
		mustDo(t, m, press, machine.Applied)
		nothingPublished(t, m, 0, "a guarded button")
		refusedBy(t, m, hostOn, "host.power-on")
	})
	t.Run("a reset button mid-transition or with AC off does nothing; a controller's host reset is refused", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, reset(operator, machine.HostReset), machine.Applied)
		refusedBy(t, m, reset(bmc, machine.HostReset), "transition")
		nothingPublished(t, m, seq, "a reset button mid-transition")
		clk.Advance(time.Second)
		dark := build(t, rigOpts{state: dark()})
		mustDo(t, dark, reset(operator, machine.HostReset), machine.Applied)
		nothingPublished(t, dark, 0, "a reset button with AC off")
		refusedBy(t, dark, reset(bmc, machine.HostReset), "ac-off")
	})
	t.Run("a reset button resets a host that runs", func(t *testing.T) {
		m := build(t, rigOpts{state: powered()})
		seq := m.View().Seq()
		mustDo(t, m, reset(operator, machine.HostReset), machine.Applied)
		if len(since(t, m, seq)) == 0 {
			t.Error("a reset button on a host that runs published nothing")
		}
	})
	t.Run("a button turns the host on and off", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		mustDo(t, m, press, machine.Applied)
		if v := read(m.View(), hostPower); v[hostPower] != valid(machine.PowerOn) {
			t.Fatalf("host %+v after a button, want on", v)
		}
		mustDo(t, m, press, machine.Applied)
		if c := rigClass(m.View()); c != "standby" {
			t.Errorf("the rig is %q after a second button, want standby", c)
		}
	})
	t.Run("an AC cycle with AC off does nothing; a controller's is refused", func(t *testing.T) {
		m := build(t, rigOpts{state: dark()})
		applied(t, m, stageImage("gpu1", "2.0"), reset(operator, machine.ACCycle))
		refusedBy(t, m, reset(bmc, machine.ACCycle), "ac-off")
		nothingPublished(t, m, 1, "an AC cycle with AC off")
	})
	t.Run("an AC cycle whose guard fails happens; a controller's is refused", func(t *testing.T) {
		hw := rigHardware()
		host := hw.Statechart["host"]
		host.Guards["ac-cycle"] = "mirror(psu1.power) == on"
		hw.Statechart["host"] = host
		state := powered()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, stageImage("gpu1", "2.0"), machine.Applied)
		refusedBy(t, m, reset(bmc, machine.ACCycle), "host.ac-cycle")
		nothingPublished(t, m, 1, "a refused AC cycle")
		mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
		if v := read(m.View(), gpuActive, hostBoot); v[gpuActive] != valid("2.0") || v[hostBoot] != valid(machine.BootNone) {
			t.Errorf("after the operator's AC cycle %+v, want the image realised and the host restarted", v)
		}
	})
	t.Run("an AC cycle mid power request ends it, and the host stays off", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			state map[machine.Key]machine.Value
			req   machine.Command
		}{{"a power-off", powered(), hostOff}, {"a power-on", standby(), hostOn}} {
			t.Run(c.name, func(t *testing.T) {
				m, clk := driven(t, rigOpts{state: c.state, delays: map[string]machine.Delays{"host": {On: time.Second,
					Off: time.Second, Resets: map[machine.ResetClass]time.Duration{machine.ACCycle: time.Second}}}})
				applied(t, m, stageImage("gpu1", "2.0"), c.req)
				refusedBy(t, m, reset(bmc, machine.ACCycle), "transition")
				mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
				seq := m.View().Seq()
				if c := rigClass(m.View()); c != "standby" {
					t.Errorf("the rig is %q after the AC cycle, want standby", c)
				}
				wantValue(t, m, gpuActive, "2.0", "the image realised")
				clk.Advance(time.Hour)
				nothingPublished(t, m, seq, "the ended request")
				restoresInto(t, m, rigOpts{}, "the state after the AC cycle does not restore")
			})
		}
	})
	t.Run("an AC cycle mid reset ends it, and the host comes back after the AC cycle's time", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{
			machine.DCCycle: time.Second, machine.ACCycle: 3 * time.Second}}}})
		applied(t, m, reset(bmc, machine.DCCycle), reset(operator, machine.ACCycle))
		seq := m.View().Seq()
		clk.Advance(3*time.Second - time.Nanosecond)
		nothingPublished(t, m, seq, "the ended DC cycle")
		clk.Advance(time.Nanosecond)
		b := since(t, m, seq)
		if len(b) != 1 || b[0].Cause != resetEnds(machine.ACCycle) || rigClass(m.View()) != "powered" {
			t.Errorf("after the AC cycle's time %+v, want it to end with the rig powered", b)
		}
	})
}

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
			mustDo(t, m, cmd(operator, machine.WriteSlot{Component: part, Firmware: fw, Slot: machine.Pending,
				Version: "new"}), machine.Applied)
		}
	}
	realised := func(m *machine.Core, imgs []string) []string {
		var out []string
		for _, img := range imgs {
			part, fw, _ := strings.Cut(img, ".")
			if v, ok := m.View().Value(machine.Slot(part, fw, machine.Active)); ok && v.Text == "new" {
				if _, still := m.View().Value(machine.Slot(part, fw, machine.Pending)); !still {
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
	t.Run("a reset of one computer leaves the images placed under another, or under both, or under none", func(t *testing.T) {
		hw := twinHardware()
		hw.Components = map[string]platform.Component{"ga": {Kind: "gpu", Firmware: []string{"fw"}},
			"gb": {Kind: "gpu", Firmware: []string{"fw"}}, "gc": {Kind: "gpu", Firmware: []string{"fw"}},
			"gd": {Kind: "gpu", Firmware: []string{"fw"}}}
		hw.FirmwareRules = map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: string(machine.HostReset)}}
		hw.Wiring = map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"ga", "gd"}},
			"armbmc": {Power: "arm", Flash: []string{"g[bd]"}}, "relay": {Flash: []string{"g*"}}}
		state := map[machine.Key]machine.Value{nodePower: valid(machine.Main), hostPower: valid(machine.PowerOn),
			armPower: valid(machine.PowerOn)}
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

// A state is refused unless a save could hold it.
func TestCoherentStates(t *testing.T) {
	_, dc := cycling(t, machine.DCCycle)
	tryRestore(t, dc)
	tryRestore(t, saved(t, build(t, rigOpts{state: dark()})))
	tryRestore(t, saved(t, build(t, rigOpts{state: standby()})))
	for name, s := range map[string]map[machine.Key]machine.Value{
		"AC off with the host on":     with(dark(), hostPower, machine.PowerOn),
		"AC off with a part on":       with(dark(), pw("fan1"), machine.PowerOn),
		"standby with the host on":    with(standby(), hostPower, machine.PowerOn),
		"a region not valid":          withValue(powered(), pw("nic1"), machine.Unpowered),
		"a slot not valid":            withValue(powered(), gpuActive, machine.Absent),
		"the node's region not valid": withValue(powered(), nodePower, machine.Failed),
		"boot progress not valid":     withValue(powered(), hostBoot, machine.NotSampled),
	} {
		t.Run(name, func(t *testing.T) {
			tryNew(t, name, machine.Config{SKU: "rig", Hardware: rigHardware(), State: s}, false)
			blob := mutate(t, calmBlob(t), func(v map[string]any) {
				for k, x := range s {
					stateOf(v)[k.String()] = map[string]any{"text": x.Text, "validity": string(x.Validity)}
				}
			})
			tryRestore(t, blob, machine.ErrSnapshot)
		})
	}
	t.Run("a quantity may be any validity", func(t *testing.T) {
		build(t, rigOpts{state: withValue(powered(), machine.Quantity("gpu1.temp0"), machine.Failed)})
	})
	t.Run("without AC nothing is pending", func(t *testing.T) {
		tryRestore(t, mutate(t, dc, func(v map[string]any) {
			for k, x := range stateOf(v) {
				if k == nodePower.String() {
					x.(map[string]any)["text"] = machine.ACOff
				} else if slices.ContainsFunc(mapPw(rigParts), func(p machine.Key) bool { return p.String() == k }) {
					x.(map[string]any)["text"] = machine.PowerOff
				}
			}
		}), machine.ErrSnapshot)
	})
	t.Run("on standby no computer is mid-transition", func(t *testing.T) {
		tryRestore(t, withText(t, dc, nodePower, machine.Standby),
			machine.ErrSnapshot)
	})
}

func with(s map[machine.Key]machine.Value, key machine.Key, text string) map[machine.Key]machine.Value {
	s[key] = valid(text)
	return s
}

func withValue(s map[machine.Key]machine.Value, key machine.Key, v machine.Validity) map[machine.Key]machine.Value {
	x := s[key]
	if x.Text == "" {
		x.Text = "1"
	}
	x.Validity = v
	s[key] = x
	return s
}

// Whatever the machine holds, a save of it restores to the same.
func TestSavesRestore(t *testing.T) {
	t.Run("a version is text a snapshot can hold", func(t *testing.T) {
		defer machine.SetLimits(1<<30, 1<<20, 64)()
		m := build(t, rigOpts{})
		mustDo(t, m, stageImage("gpu1", string(bytes.Repeat([]byte("v"), 64))), machine.Applied)
		mustDo(t, m, stageImage("gpu1", string(bytes.Repeat([]byte("v"), 65))), machine.Invalid)
		mustDo(t, m, stageImage("gpu1", "a\xffb"), machine.Invalid)
		restoresInto(t, m, rigOpts{}, "the save does not restore")
	})
	t.Run("a configuration a snapshot cannot hold is refused", func(t *testing.T) {
		defer machine.SetLimits(1<<30, 1<<20, 64)()
		long := string(bytes.Repeat([]byte("v"), 65))
		for name, c := range map[string]machine.Config{
			"a long text":         {SKU: "rig", State: with(powered(), gpuActive, long)},
			"a text not UTF-8":    {SKU: "rig", State: with(powered(), gpuActive, "a\xffb")},
			"a long key":          {SKU: "rig", State: with(powered(), machine.Quantity(long), "1")},
			"a key not UTF-8":     {SKU: "rig", State: with(powered(), machine.Quantity("a\xff"), "1")},
			"a long platform":     {SKU: long, State: powered()},
			"a platform not text": {SKU: "r\xffg", State: powered()},
		} {
			t.Run(name, func(t *testing.T) {
				c.Hardware = rigHardware()
				tryNew(t, name, c, false)
			})
		}
		build(t, rigOpts{state: with(powered(), gpuActive, string(bytes.Repeat([]byte("v"), 64)))})
	})
	t.Run("AC loss takes down a computer whose chart does not list it, and the save restores", func(t *testing.T) {
		hw := rigHardware()
		delete(hw.Statechart["host"].ParentEvents, "ac-loss")
		m, clk := driven(t, rigOpts{hw: hw, delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		applied(t, m, hostOff, feedOff)
		seq := m.View().Seq()
		if c, v := rigClass(m.View()), read(m.View(), hostBoot); c != "dark" || v[hostBoot] != valid(machine.BootNone) {
			t.Errorf("the rig is %q with boot progress %+v without AC, want dark and at its start", c, v)
		}
		clk.Advance(time.Hour)
		nothingPublished(t, m, seq, "the power-off AC loss ended")
		restoresInto(t, m, rigOpts{hw: hw}, "the save does not restore")
	})
}

func TestFeeds(t *testing.T) {
	t.Run("only an external feed is switched", func(t *testing.T) {
		hw := rigHardware()
		hw.Power.Sources["rail"] = platform.PowerSource{}
		m := build(t, rigOpts{hw: hw})
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "rail"}), machine.Invalid)
		mustDo(t, m, feedOff, machine.Applied)
	})
	t.Run("a computer that powers on with AC takes the node to main", func(t *testing.T) {
		hw := twinHardware()
		hw.Statechart["host"] = chart("", []string{machine.PowerRegion},
			map[string]string{"ac-loss": "propagate", "ac-restore": "power-on"}, nil)
		state := twinOff()
		state[nodePower] = valid(machine.ACOff)
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, feedOn, machine.Applied)
		if v := read(m.View(), nodePower, hostPower); v[nodePower] != valid(machine.Main) ||
			v[hostPower] != valid(machine.PowerOn) {
			t.Errorf("after AC restore %+v, want the host on and the node main", v)
		}
	})
}

// A guard may gate a power-off as well as a power-on.
func TestPowerOffGuard(t *testing.T) {
	hw := rigHardware()
	host := hw.Statechart["host"]
	host.Guards["power-off"] = "mirror(psu1.power) == on"
	hw.Statechart["host"] = host
	state := powered()
	state[pw("psu1")] = valid(machine.PowerOff)
	m := build(t, rigOpts{hw: hw, state: state})
	refusedBy(t, m, hostOff, "host.power-off")
	nothingPublished(t, m, 0, "a guarded power-off")
	mustDo(t, build(t, rigOpts{hw: hw}), hostOff, machine.Applied)
}

// Each refusal names what refused it.
func TestConstraintNames(t *testing.T) {
	slow := map[string]machine.Delays{"host": {Off: time.Second, Resets: map[machine.ResetClass]time.Duration{
		machine.DCCycle: time.Second}}}
	for _, c := range []struct {
		name  string
		state map[machine.Key]machine.Value
		first machine.Command
		then  machine.Command
		want  string
	}{
		{"a power request mid power-off", powered(), hostOff, hostOn, "transition"},
		{"a reset mid power-off", powered(), hostOff, reset(bmc, machine.HostReset), "transition"},
		{"a power request mid reset", powered(), reset(bmc, machine.DCCycle), hostOff, "transition"},
		{"an active slot from a controller", powered(), feedOn,
			cmd(bmc, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: machine.Active, Version: "2"}), "active-slot"},
		{"an operator's DC cycle mid power-off", powered(), hostOff, reset(operator, machine.DCCycle), "transition"},
		{"an operator's guarded DC cycle", with(powered(), pw("psu1"), machine.PowerOff), feedOn,
			reset(operator, machine.DCCycle), "host.dc-cycle"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, rigOpts{state: c.state, delays: slow})
			mustDo(t, m, c.first, machine.Applied)
			seq := m.View().Seq()
			refusedBy(t, m, c.then, c.want)
			nothingPublished(t, m, seq, "a refusal")
		})
	}
}

// The machine keeps what it was configured with, though the caller's maps change.
func TestConfigCopied(t *testing.T) {
	clk := clock.NewDriven(epoch)
	delays := map[string]machine.Delays{"host": {Off: time.Second, Resets: map[machine.ResetClass]time.Duration{
		machine.DCCycle: time.Second}}}
	m := build(t, rigOpts{clk: clk, delays: delays})
	delays["host"].Resets[machine.DCCycle] = 0
	delays["host"] = machine.Delays{}
	mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
	wantValue(t, m, hostPower, machine.PowerOff, "down for the DC cycle the machine was given")
	clk.Advance(time.Second)
	mustDo(t, m, hostOff, machine.Applied)
	wantValue(t, m, hostPower, machine.PoweringOff, "for the delay the machine was given")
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

// The node follows a computer that is down for a cycle as one that is still on.
func TestCycleKeepsMain(t *testing.T) {
	clk := clock.NewDriven(epoch)
	state := twinOff()
	state[nodePower], state[hostPower], state[armPower] = valid(machine.Main), valid(machine.PowerOn), valid(machine.PowerOn)
	m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: state,
		delays: map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{machine.DCCycle: time.Second}}}})
	applied(t, m, reset(bmc, machine.DCCycle), armOff)
	v := read(m.View(), nodePower, hostPower)
	if v[nodePower] != valid(machine.Main) || v[hostPower] != valid(machine.PowerOff) {
		t.Errorf("%+v with the host down for a DC cycle and the arm off, want the node on main", v)
	}
	clk.Advance(time.Second)
	mustDo(t, m, hostOff, machine.Applied)
	wantValue(t, m, nodePower, machine.Standby, "with both computers off")
}

func TestComputerSource(t *testing.T) {
	m := build(t, rigOpts{state: standby()})
	mustDo(t, m, cmd(machine.Source{Kind: machine.Computer, ID: "host"}, hostOn.Act), machine.Unreachable)
	nothingPublished(t, m, 0, "a computer's power request")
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
		state[machine.Slot(p, "fw", machine.Active)] = valid("1")
	}
	m := build(t, rigOpts{hw: hw, state: state})
	for _, p := range []string{"psu1", "pexport", "nic1"} {
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: p, Firmware: "fw", Slot: machine.Pending, Version: "2"}),
			machine.Applied)
	}
	mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
	for p, want := range map[string]string{"psu1": "1", "pexport": "2", "nic1": "2"} {
		k := machine.Slot(p, "fw", machine.Active)
		if v := read(m.View(), k); v[k] != valid(want) {
			t.Errorf("%s active %+v after the host's reset, want %s", p, v, want)
		}
	}
}

func TestTwoFeeds(t *testing.T) {
	hw := rigHardware()
	hw.Power.Sources["feed-b"] = platform.PowerSource{External: true}
	tryNew(t, "two external feeds", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
}

// A part may take a reset as an event of its own, apart from following the host's power.
func TestResetTransform(t *testing.T) {
	hw := rigHardware()
	sb := hw.Statechart["sbcard"]
	sb.ParentEvents["dc-cycle"] = "power-off"
	hw.Statechart["sbcard"] = sb
	for _, c := range []struct {
		class machine.ResetClass
		want  string
	}{{machine.HostReset, machine.PowerOn}, {machine.DCCycle, machine.PowerOff}} {
		m := build(t, rigOpts{hw: hw})
		mustDo(t, m, reset(bmc, c.class), machine.Applied)
		if v := read(m.View(), pw("sbcard")); v[pw("sbcard")] != valid(c.want) {
			t.Errorf("after a %s the standby card is %+v, want %s", c.class, v, c.want)
		}
	}
}

// Every key a machine can come to hold is one a snapshot can hold, not only those it starts with.
func TestKeysSavable(t *testing.T) {
	hw := twinHardware()
	const g = "gpu-with-a-long-id"
	hw.Components = map[string]platform.Component{g: {Kind: "gpu", Firmware: []string{"fw"}}}
	hw.FirmwareRules = map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: string(machine.ACCycle)}}
	state := with(twinOff(), machine.Slot(g, "fw", machine.Active), "1")
	cfg := machine.Config{SKU: "t", Hardware: hw, State: state, Clock: clock.NewDriven(epoch), History: 8}
	within := func(t *testing.T, limit int, ok bool) {
		t.Helper()
		defer machine.SetLimits(1<<30, 1<<20, limit)()
		tryNew(t, fmt.Sprintf("keys up to %d bytes", limit), cfg, ok)
	}
	t.Run("an applying slot", func(t *testing.T) {
		within(t, len(machine.Slot(g, "fw", machine.Applying)), true)
		within(t, len(machine.Slot(g, "fw", machine.Pending)), false)
	})
	t.Run("a computer's mailbox", func(t *testing.T) {
		hw.Components = nil
		cfg.State = twinOff()
		within(t, len(machine.Region("host", machine.BootConsumedNext)), true)
		within(t, len(machine.Region("host", machine.BootConsumedNext))-1, false)
	})
}

var (
	gpuSerial = machine.Serial("gpu1")
	gpuHold   = machine.Held("gpu1.temp")
	gpu1Gone  = cmd(operator, machine.Fault{Target: "gpu1", Name: machine.FaultAbsent})
)

// refusedAll requires each command to answer want and publish nothing.
func refusedAll(t *testing.T, m *machine.Core, want machine.Outcome, cs ...machine.Command) {
	t.Helper()
	seq := m.View().Seq()
	for _, c := range cs {
		if got := m.Do(c); got.Outcome != want {
			t.Errorf("Do(%+v) = %+v, want %s", c, got, want)
		}
	}
	nothingPublished(t, m, seq, "a refused act")
}

func TestReseat(t *testing.T) {
	reseat := cmd(operator, machine.Reseat{Component: "gpu1"})
	t.Run("a reseat puts back a part that was off the bus and realises what its loss of power realises", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, gpu1Gone, machine.Applied)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: machine.Pending,
			Version: "2.0"}), machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, reseat, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(reseat, epoch, machine.Change{Key: gpuAbsent, Gone: true},
			set(gpuActive, "2.0"), machine.Change{Key: gpuStaged, Gone: true}))
	})
	t.Run("a reseat of a part seated and with nothing pending changes nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, reseat, machine.Applied)
		nothingPublished(t, m, 0, "a moot reseat")
	})
	t.Run("a reseat of no part is invalid, and only the operator reseats", func(t *testing.T) {
		m := build(t, rigOpts{})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Reseat{Component: "gpu9"}),
			cmd(operator, machine.Reseat{}))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Reseat{Component: "gpu1"}),
			cmd(machine.Source{Kind: machine.Computer, ID: "host"}, machine.Reseat{Component: "gpu1"}))
	})
}

func TestReplace(t *testing.T) {
	replace := func(serial string) machine.Command {
		return cmd(operator, machine.Replace{Component: "gpu1", Serial: serial})
	}
	// serialed is the powered rig with the GPU's serial bound: a part whose serial the machine holds.
	serialed := func() rigOpts {
		s := powered()
		s[gpuSerial] = valid("SN-0000")
		return rigOpts{state: s}
	}
	t.Run("a replace gives the part its new serial and changes nothing else", func(t *testing.T) {
		m := build(t, serialed())
		applied(t, m, replace("SN-0001"), replace("SN-0002"))
		wantBatches(t, allBatches(t, m), batch(replace("SN-0001"), epoch, set(gpuSerial, "SN-0001")),
			batch(replace("SN-0002"), epoch, set(gpuSerial, "SN-0002")))
	})
	t.Run("a replace puts back a part that was off the bus, as a reseat does", func(t *testing.T) {
		m := build(t, serialed())
		mustDo(t, m, gpu1Gone, machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, replace("SN-0003"), machine.Applied)
		wantBatches(t, since(t, m, seq), batch(replace("SN-0003"), epoch, machine.Change{Key: gpuAbsent, Gone: true},
			set(gpuSerial, "SN-0003")))
	})
	t.Run("the new serial survives a snapshot", func(t *testing.T) {
		m := build(t, serialed())
		mustDo(t, m, replace("SN-0004"), machine.Applied)
		again := build(t, serialed())
		mustRestore(t, again, saved(t, m))
		if v := read(again.View(), gpuSerial); v[gpuSerial] != valid("SN-0004") {
			t.Errorf("restored serial %+v, want SN-0004", v)
		}
	})
	t.Run("a replace of no part, of one whose serial nothing binds, or with no serial is invalid, and only the "+
		"operator replaces", func(t *testing.T) {
		m := build(t, serialed())
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Replace{Component: "gpu9", Serial: "SN-1"}),
			cmd(operator, machine.Replace{Component: "bios", Serial: "SN-1"}),
			replace(""), replace(strings.Repeat("9", 5<<10)), replace("\xff"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Replace{Component: "gpu1", Serial: "SN-1"}))
	})
}

func TestSetSignal(t *testing.T) {
	hold := func(text string) machine.Command {
		return cmd(operator, machine.SetSignal{Quantity: "gpu1.temp", Text: text})
	}
	t.Run("a set signal reads its value at once and holds it at every tick; a signal reading it follows at the tick",
		func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(time.Second)
			ticked := read(m.View(), gpuMargin)
			seq := m.View().Seq()
			mustDo(t, m, hold("91"), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(hold("91"), clk.Now(), set(gpuHold, "91"), set(gpuTemp, "91")))
			if got := read(m.View(), gpuMargin); got[gpuMargin] != ticked[gpuMargin] {
				t.Errorf("the margin moved between ticks to %+v", got)
			}
			for range 3 {
				clk.Advance(time.Second)
				got := read(m.View(), gpuTemp, gpuMargin)
				if got[gpuTemp] != valid("91") || got[gpuMargin] != valid("6") {
					t.Fatalf("at a tick %+v, want 91 held and its margin 6", got)
				}
			}
		})
	t.Run("a signal a held value drives past the range a number is written in is not sampled", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, hold("999999999"), machine.Applied)
		clk.Advance(time.Second)
		got := read(m.View(), gpuMargin, psuDraw)
		if got[gpuMargin] != valid("999999914") || got[psuDraw] != (machine.Value{Text: "240",
			Validity: machine.NotSampled}) {
			t.Errorf("at the tick %+v, want the margin in range and the draw past it not sampled", got)
		}
	})
	t.Run("a released signal keeps its value to the next tick and is then sampled again", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91"), machine.Applied)
		clk.Advance(time.Second)
		seq := m.View().Seq()
		mustDo(t, m, hold(""), machine.Applied)
		wantBatches(t, since(t, m, seq), batch(hold(""), clk.Now(), machine.Change{Key: gpuHold, Gone: true}))
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
	})
	t.Run("releasing a signal not held changes nothing", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold(""), machine.Applied)
		nothingPublished(t, m, 0, "a release of nothing held")
	})
	t.Run("a held signal of a part that is not powered takes the value and stays unpowered", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{state: sigOff()})
		mustDo(t, m, hold("91"), machine.Applied)
		clk.Advance(time.Second)
		if v, _ := m.View().Value(gpuTemp); v != (machine.Value{Text: "91", Validity: machine.Unpowered}) {
			t.Errorf("the held signal of an unpowered part reads %+v", v)
		}
	})
	t.Run("a hold survives a snapshot", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91.5"), machine.Applied)
		again, clk := sigRig(t, rigOpts{})
		mustRestore(t, again, saved(t, m))
		clk.Advance(2 * time.Second)
		if v, _ := again.View().Value(gpuTemp); v != valid("91.5") {
			t.Errorf("after a restore and two ticks the signal reads %+v, want 91.5 held", v)
		}
	})
	t.Run("a restore refuses a hold that is not a number", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91"), machine.Applied)
		bad := regexp.MustCompile(`("f:gpu1\.temp\.hold":\{"text":)"91"`).ReplaceAll(saved(t, m), []byte(`$1"hot"`))
		again, _ := sigRig(t, rigOpts{})
		if err := again.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore of a hold of no number = %v, want ErrSnapshot", err)
		}
	})
	t.Run("no signal, no number, or another source is refused", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.SetSignal{Quantity: "gpu9.temp", Text: "1"}),
			cmd(operator, machine.SetSignal{Quantity: "host.power", Text: "1"}), hold("hot"), hold("4e1"),
			hold("1.1234567"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.SetSignal{Quantity: "gpu1.temp", Text: "1"}))
	})
}
