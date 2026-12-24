// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

// countedHardware is the signal rig with a counter on the GPU and the reset table rows given.
func countedHardware(rows map[string]platform.CounterRow) *platform.Hardware {
	hw := sigHardware()
	hw.Signals["gpu1.errors"] = platform.Signal{From: "counter(1)"}
	hw.Counters = rows
	return hw
}

func TestCounterTable(t *testing.T) {
	for _, c := range []struct {
		name string
		row  platform.CounterRow
		ok   bool
	}{
		{"a counter reset by an event its part takes", platform.CounterRow{Signals: []string{"gpu1.errors"},
			Lives: platform.InMachine, ResetOn: []string{"power-off"}}, true},
		{"a counter living in a controller", platform.CounterRow{Signals: []string{"gpu1.errors"}, Lives: "bmc"}, true},
		{"a counter reset by a loss of AC, which reaches every part", platform.CounterRow{Signals: []string{"gpu1.errors"},
			Lives: platform.InMachine, ResetOn: []string{"ac-loss"}}, true},
		{"a counter reset by a reseat", platform.CounterRow{Signals: []string{"gpu1.errors"}, Lives: platform.InMachine,
			ResetOn: []string{"reseat"}}, true},
		{"a row holding a signal that is not a counter", platform.CounterRow{Signals: []string{"gpu1.*"},
			Lives: platform.InMachine}, false},
		{"an event the machine has none of", platform.CounterRow{Signals: []string{"gpu1.errors"}, Lives: platform.InMachine,
			ResetOn: []string{"brownout"}}, false},
		{"a counter living in no controller the machine wires", platform.CounterRow{Signals: []string{"gpu1.errors"},
			Lives: "satellite"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := countedHardware(map[string]platform.CounterRow{"x": c.row})
			tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: hw, State: sigOn()}, c.ok)
		})
	}
}

// errorsAt is the rig with the GPU's error count at text.
func errorsAt(state map[machine.Key]machine.Value, text string) map[machine.Key]machine.Value {
	state[gpuErrors] = valid(text)
	return state
}

var gpuErrors = machine.Quantity("gpu1.errors")

func TestCounterResets(t *testing.T) {
	on := func(id string, resetOn ...string) *platform.Hardware {
		hw := rigHardware()
		hw.Signals = map[string]platform.Signal{id: {From: "counter(1)"}}
		hw.Counters = map[string]platform.CounterRow{"x": {Signals: []string{id}, Lives: platform.InMachine, ResetOn: resetOn}}
		return hw
	}
	rig := func(resetOn ...string) *platform.Hardware { return on("gpu1.errors", resetOn...) }
	for _, c := range []struct {
		name    string
		id      string
		resetOn string
		state   map[machine.Key]machine.Value
		act     machine.Command
		want    string
	}{
		{"a loss of AC takes the part's power", "gpu1.errors", "power-off", powered(), cutAC(), "0"},
		{"a loss of AC is a loss of AC", "gpu1.errors", "ac-loss", powered(), cutAC(), "0"},
		{"an AC cycle is a loss of AC", "gpu1.errors", "ac-loss", powered(),
			cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle}), "0"},
		{"AC coming back is an AC cycle", "gpu1.errors", "ac-cycle", dark(), acBack, "0"},
		{"a reset of the controller flashing the part", "gpu1.errors", "controller-reset", powered(),
			cmd(operator, machine.Reset{Target: "bmc", Class: machine.ControllerReset}), "0"},
		{"a power-off the part takes", "gpu1.errors", "power-off", powered(),
			cmd(operator, machine.Power{Computer: "host", Op: machine.Off}), "0"},
		{"a host reset the part does not take", "gpu1.errors", "power-off", powered(),
			cmd(operator, machine.Reset{Target: "host", Class: machine.HostReset}), "5"},
		{"a reset of the controller resets no counter it does not flash", "gpu1.errors", "ac-loss", powered(),
			cmd(operator, machine.Reset{Target: "bmc", Class: machine.ControllerReset}), "5"},
		{"a computer's own power-on", "host.boots", "power-on", standby(),
			cmd(operator, machine.Power{Computer: "host", Op: machine.On}), "0"},
		{"a computer's own power-off", "host.boots", "power-off", powered(),
			cmd(operator, machine.Power{Computer: "host", Op: machine.Off}), "0"},
		{"a computer's own DC cycle ends in its power-on", "host.boots", "power-on", powered(),
			cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}), "0"},
		{"a computer's own host reset", "host.boots", "host-reset", powered(),
			cmd(operator, machine.Reset{Target: "host", Class: machine.HostReset}), "0"},
		{"a host reset is no power-on of the computer", "host.boots", "power-on", powered(),
			cmd(operator, machine.Reset{Target: "host", Class: machine.HostReset}), "5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.state[machine.Quantity(c.id)] = valid("5")
			m := build(t, rigOpts{hw: on(c.id, c.resetOn), state: c.state})
			applied(t, m, c.act)
			if got := read(m.View(), machine.Quantity(c.id))[machine.Quantity(c.id)].Text; got != c.want {
				t.Errorf("reset on %s, the count reads %q, want %q", c.resetOn, got, c.want)
			}
		})
	}
	t.Run("an event a chart turns the node's into", func(t *testing.T) {
		psu := machine.Quantity("psu1.uptime")
		state := dark()
		state[psu] = valid("5")
		m := build(t, rigOpts{hw: on("psu1.uptime", "power-on"), state: state})
		applied(t, m, acBack)
		if got := read(m.View(), psu)[psu].Text; got != "0" {
			t.Errorf("reset on the power-on AC's return becomes, the count reads %q, want 0", got)
		}
	})
	t.Run("a standby its chart turns a power-off into takes its power", func(t *testing.T) {
		nic := machine.Quantity("nic1.errors")
		hw := on("nic1.errors", "power-off")
		chart := hw.Statechart["nic1"]
		chart.ParentEvents = map[string]string{"ac-loss": "propagate", "power-on": "propagate", "power-off": "standby"}
		hw.Statechart["nic1"] = chart
		state := powered()
		state[nic] = valid("5")
		m := build(t, rigOpts{hw: hw, state: state})
		applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
		if got := read(m.View(), nic)[nic].Text; got != "0" {
			t.Errorf("the count reads %q, want 0", got)
		}
	})
	t.Run("an event a chart turns its computer's AC cycle into", func(t *testing.T) {
		hw := on("pex1.errors", "host-reset")
		hw.Statechart["pex1"].ParentEvents["ac-cycle"] = "host-reset"
		tryNew(t, "host-reset from an AC cycle", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, true)
	})
	t.Run("a held count stays at its hold through a reset", func(t *testing.T) {
		bmcReset := cmd(operator, machine.Reset{Target: "bmc", Class: machine.ControllerReset})
		for _, act := range []machine.Command{cutAC(), bmcReset} {
			m := build(t, rigOpts{hw: rig("ac-loss", "controller-reset"), state: errorsAt(powered(), "5")})
			applied(t, m, cmd(operator, machine.SetSignal{Quantity: "gpu1.errors", Text: "9"}), act)
			if got := read(m.View(), gpuErrors)[gpuErrors].Text; got != "9" {
				t.Errorf("after %+v, the held count reads %q, want 9", act.Act, got)
			}
		}
	})
	t.Run("a reset on an event its part never goes through is refused", func(t *testing.T) {
		for _, ev := range []string{"host-reset", "standby", "ac-loss "} {
			_, err := machine.New(machine.Config{SKU: "rig", Hardware: rig(ev), State: powered(), Clock: clock.NewDriven(epoch),
				History: 8})
			if !errors.Is(err, machine.ErrConfig) || ev != "ac-loss " && !errors.Is(err, machine.ErrNeverReset) {
				t.Errorf("reset on %q: New = %v; want ErrNeverReset", ev, err)
			}
		}
		for _, ev := range []string{"perst", "power-on", "reseat", "ac-restore"} {
			tryNew(t, ev, machine.Config{SKU: "rig", Hardware: rig(ev), State: powered()}, true)
		}
	})
}

// A count the counter cannot count from reads as it was captured, valid, tick after tick.
func TestCounterUncountable(t *testing.T) {
	for _, start := range []string{"18446744073709551615", "1.5e3", "9223372036854775808"} {
		clk := clock.NewDriven(epoch)
		m := build(t, rigOpts{hw: countedHardware(nil), state: errorsAt(sigOn(), start), clk: clk})
		for range 3 {
			clk.Advance(time.Second)
			if got := read(m.View(), gpuErrors)[gpuErrors]; got != valid(start) {
				t.Fatalf("from %s, the count reads %+v; want it valid as captured", start, got)
			}
		}
	}
}
