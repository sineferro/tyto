// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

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

func TestTwoFeeds(t *testing.T) {
	hw := rigHardware()
	hw.Power.Sources["feed-b"] = platform.PowerSource{External: true}
	tryNew(t, "two external feeds", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
}

func TestGuards(t *testing.T) {
	t.Run("a refused power-on undoes the node's move to main", func(t *testing.T) {
		state := standby()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{state: state})
		mustDo(t, m, stageImage("gpu1", "x"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		if got := m.Do(hostOn); got.Outcome != machine.Refused || got.Constraint != "host.power-on" {
			t.Errorf("power-on with the PSU off = %+v, want refused by host.power-on", got)
		}
		unchanged(t, m, before, seq)
	})
	t.Run("a guarded reset is refused, naming the guard, with nothing changed", func(t *testing.T) {
		state := powered()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{state: state})
		mustDo(t, m, stageImage("bios", "2.0"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		if got := m.Do(reset(bmc, machine.DCCycle)); got.Outcome != machine.Refused || got.Constraint != "host.dc-cycle" {
			t.Errorf("a DC cycle with the PSU off = %+v, want refused by host.dc-cycle", got)
		}
		unchanged(t, m, before, seq)
		mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
		wantValue(t, m, bioActive, "2.0", "an unguarded reset of the same host applies")
	})
	t.Run("a guard reads a value only while it is valid", func(t *testing.T) {
		const ok = "q:psu1.ok"
		for _, v := range []machine.Validity{machine.Valid, machine.Unpowered, machine.Absent} {
			hw, state := guarded()
			hw.Statechart["riser"] = chart("host", []string{machine.PowerRegion}, map[string]string{"power-on": "propagate"},
				map[string]string{"power-on": "mirror(" + ok + ") == 1"})
			state[ok] = machine.Value{Text: "1", Validity: v}
			m := build(t, rigOpts{hw: hw, state: state})
			mustDo(t, m, hostOn, machine.Applied)
			want := machine.PowerOff
			if v == machine.Valid {
				want = machine.PowerOn
			}
			if got := read(m.View(), pw("riser")); got[pw("riser")] != valid(want) {
				t.Errorf("with the quantity 1 but %s: riser %+v, want %s", v, got, want)
			}
		}
	})
}

// psuHardware is the rig with a second PSU on the standby rail, and the constraints given.
func psuHardware(constraints map[string]platform.Constraint) *platform.Hardware {
	hw := rigHardware()
	hw.Components["psu2"] = platform.Component{Kind: "psu"}
	hw.Statechart["psu2"] = chart("", []string{machine.PowerRegion},
		map[string]string{"ac-loss": "propagate", "ac-restore": "power-on"}, nil)
	hw.Power.Constraints = constraints
	return hw
}

var psuMin = platform.Constraint{When: "has(gpu1)", Require: "count(psu, healthy) >= 2", For: "power-on"}

// A request made of the hardware is refused, naming the constraint, when the hardware would not carry it out;
// the operator's hands are never refused.
func TestPowerConstraints(t *testing.T) {
	psu2 := pw("psu2")
	t.Run("a power-on with too few healthy PSUs", func(t *testing.T) {
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min")
		nothingPublished(t, m, 0, "a refused power-on")
		mustDo(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Button}), machine.Applied)
		nothingPublished(t, m, 0, "a button press the PSUs cannot carry")
	})
	t.Run("a PSU with no chart is healthy while the node has AC", func(t *testing.T) {
		hw := psuHardware(map[string]platform.Constraint{"psu-min": psuMin})
		hw.Components["psu3"] = platform.Component{Kind: "psu"}
		m := build(t, rigOpts{hw: hw, state: with(standby(), psu2, machine.PowerOff)})
		mustDo(t, m, hostOn, machine.Applied)
	})
	t.Run("an absent part is not healthy, and a condition on an absent part does not hold", func(t *testing.T) {
		absent := func(part string) machine.Command {
			return cmd(operator, machine.Fault{Target: part, Name: machine.FaultAbsent})
		}
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOn)})
		mustDo(t, m, absent("psu2"), machine.Applied)
		refusedBy(t, m, hostOn, "psu-min")
		applied(t, m, cmd(operator, machine.Fault{Target: "psu2", Name: machine.FaultAbsent, Clear: true}), hostOn)
		m = build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		applied(t, m, absent("gpu1"), hostOn)
	})
	t.Run("a constraint with no condition applies all the same", func(t *testing.T) {
		c := psuMin
		c.When = ""
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": c}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min")
	})
	t.Run("a constraint gates only the request it is for", func(t *testing.T) {
		c := psuMin
		c.For = string(machine.DCCycle)
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"dc-min": c}),
			state: with(powered(), psu2, machine.PowerOff)})
		refusedBy(t, m, reset(bmc, machine.DCCycle), "dc-min")
		nothingPublished(t, m, 0, "a refused DC cycle")
		applied(t, m, hostOff, reset(operator, machine.ACCycle))
	})
	t.Run("a constraint on AC cycles refuses a controller's, never the operator's", func(t *testing.T) {
		c := psuMin
		c.For = string(machine.ACCycle)
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"ac-min": c}),
			state: with(powered(), psu2, machine.PowerOff)})
		refusedBy(t, m, reset(bmc, machine.ACCycle), "ac-min")
		nothingPublished(t, m, 0, "a refused AC cycle")
		stageImage := cmd(operator, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: machine.Pending, Version: "2"})
		applied(t, m, stageImage, reset(operator, machine.ACCycle))
		wantValue(t, m, gpuActive, "2", "after the operator's AC cycle")
	})
	t.Run("of several that fail, the first by id names the refusal", func(t *testing.T) {
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min-b": psuMin, "psu-min-a": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min-a")
	})
	t.Run("a transition, a guard and AC loss are named before a constraint", func(t *testing.T) {
		cs := map[string]platform.Constraint{"psu-min": psuMin}
		m := build(t, rigOpts{hw: psuHardware(cs), state: with(with(standby(), psu2, machine.PowerOff), pw("psu1"),
			machine.PowerOff)})
		refusedBy(t, m, hostOn, "host.power-on")
		hw := twinHardware()
		hw.Components = map[string]platform.Component{"gpu1": {Kind: "gpu"}, "psu1": {Kind: "psu"}, "psu2": {Kind: "psu"}}
		hw.Power.Constraints = cs
		m = build(t, rigOpts{hw: hw, state: twinOff()})
		mustDo(t, m, feedOff, machine.Applied)
		refusedBy(t, m, hostOn, "ac-off")
		m = build(t, rigOpts{hw: psuHardware(cs), state: with(powered(), psu2, machine.PowerOff),
			delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		refusedBy(t, m, hostOn, "transition")
	})
	t.Run("the synthetic platform powers on under its own constraint", func(t *testing.T) {
		hw, state := modelledPlatform(t)
		if len(hw.Power.Constraints) == 0 {
			t.Fatal("the synthetic platform has no constraint, so this proves nothing")
		}
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Power{Computer: "host",
			Op: machine.Off}), machine.Applied)
		mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Power{Computer: "host",
			Op: machine.On}), machine.Applied)
	})
}

// A constraint the machine cannot read is a configuration it cannot run.
func TestConstraintForms(t *testing.T) {
	for _, c := range []struct {
		name string
		c    platform.Constraint
		ok   bool
	}{
		{"the documented form", psuMin, true},
		{"no condition", platform.Constraint{Require: "count(psu, healthy) >= 0", For: "power-on"}, true},
		{"a condition not a has", platform.Constraint{When: "is(gpu1)", Require: psuMin.Require, For: "power-on"}, false},
		{"a has naming no component", platform.Constraint{When: "has(gpu9)", Require: psuMin.Require, For: "power-on"},
			false},
		{"a count of a kind no component has", platform.Constraint{Require: "count(tpm, healthy) >= 1", For: "power-on"},
			false},
		{"a has unclosed", platform.Constraint{When: "has(gpu1", Require: psuMin.Require, For: "power-on"}, false},
		{"no requirement", platform.Constraint{When: psuMin.When, For: "power-on"}, false},
		{"a count of something but health", platform.Constraint{Require: "count(psu, warm) >= 2", For: "power-on"}, false},
		{"a comparison but at least", platform.Constraint{Require: "count(psu, healthy) > 2", For: "power-on"}, false},
		{"a count not a number", platform.Constraint{Require: "count(psu, healthy) >= two", For: "power-on"}, false},
		{"a count too large to read", platform.Constraint{Require: "count(psu, healthy) >= 99999999999999999999",
			For: "power-on"}, false},
		{"a negative count", platform.Constraint{Require: "count(psu, healthy) >= -1", For: "power-on"}, false},
		{"a request no computer makes", platform.Constraint{Require: psuMin.Require, For: "perst"}, false},
		{"no request", platform.Constraint{Require: psuMin.Require}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: psuHardware(map[string]platform.Constraint{"x": c.c}),
				State: powered()}, c.ok)
		})
	}
}

func TestPowerRequests(t *testing.T) {
	t.Run("with no delay a power-on applies whole in its own batch", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		mustDo(t, m, hostOn, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(hostOn, epoch, set(nodePower, machine.Main), set(hostPower, machine.PowerOn),
			set(pw("gpu1"), machine.PowerOn), set(pw("nic1"), machine.PowerOn), set(pw("nicport"), machine.PowerOn),
			set(pw("pex1"), machine.PowerOn), set(pw("pexport"), machine.PowerOn)))
	})
	t.Run("a power request that cannot change the power state is applied with nothing published", func(t *testing.T) {
		for _, c := range []struct {
			state map[machine.Key]machine.Value
			c     machine.Command
		}{{powered(), hostOn}, {standby(), hostOff}} {
			m := build(t, rigOpts{state: c.state})
			applied(t, m, stageImage("gpu1", "x"), c.c)
			if b := allBatches(t, m); len(b) != 1 {
				t.Errorf("%+v published %+v", c.c.Act, b[1:])
			}
		}
	})
	t.Run("the scheduler issues no commands", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		mustDo(t, m, cmd(bmc, hostOn.Act), machine.Applied)
		mustDo(t, m, cmd(sched, hostOff.Act), machine.Invalid)
		if b := allBatches(t, m); len(b) != 1 {
			t.Errorf("batches %+v, want only the controller's", b)
		}
	})
	t.Run("a controller reaches only the computer it is wired to", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff()})
		mustDo(t, m, armOn, machine.Applied)
		mustDo(t, m, cmd(bmc, machine.Power{Computer: "arm", Op: machine.Off}), machine.Unreachable)
		wantValue(t, m, armPower, machine.PowerOn, "its own controller reaches it")
	})
}
