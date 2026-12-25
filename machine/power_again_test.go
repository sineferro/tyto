// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// A client that sends its request again, as one does that polls, is asking for what is under way already.
func TestPowerRequestAgain(t *testing.T) {
	settle := func(t *testing.T, m machine.Machine, c machine.Command) {
		seq := m.View().Seq()
		applied(t, m, c)
		nothingPublished(t, m, seq, "the request again")
	}
	t.Run("a power-on", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(4 * time.Second)
		settle(t, m, hostOn)
		clk.Advance(time.Second)
		wantValue(t, m, hostPower, statekey.PowerOn, "at the end of the first request's time")
		applied(t, m, hostOp(bmc, machine.NMI))
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
	})
	for _, again := range []machine.Command{hostOff, shutdown} {
		t.Run("a power-off, then "+string(again.Act.(machine.Power).Op), func(t *testing.T) {
			m, clk, _ := backed(t, slow)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hostOff)
			clk.Advance(2 * time.Second)
			settle(t, m, again)
			clk.Advance(time.Second)
			wantValue(t, m, hostPower, statekey.PowerOff, "at the end of the first request's time")
		})
	}
	t.Run("a reset of the same class", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		clk.Advance(time.Second)
		settle(t, m, hostCycle(bmc, machine.HostReset))
		want := machine.Result{Outcome: machine.Applied, Constraint: machine.InTransition}
		if got := m.Do(hostCycle(bmc, machine.HostReset)); got != want {
			t.Errorf("the reset again = %+v, want %+v", got, want)
		}
		clk.Advance(slow["host"].Resets[machine.HostReset] - time.Second)
		applied(t, m, hostOp(bmc, machine.NMI))
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.NMI, 1, 1))
	})
}

// A guest that was asked to restart turns itself off first: a power-off then is for good.
func TestPowerOffEndsRestart(t *testing.T) {
	for _, off := range []machine.Command{hostOff, shutdown} {
		t.Run(string(off.Act.(machine.Power).Op), func(t *testing.T) {
			m, clk, b := backed(t, slow)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, handed(1), restart, turnedOff(1))
			clk.Advance(time.Second)
			applied(t, m, off)
			clk.Advance(time.Hour)
			wantValue(t, m, hostPower, statekey.PowerOff, "long after the power-off")
			wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Press, 1), anOrder(backend.Kill, 1))
		})
	}
}

// A power-off cuts the power of a computer that is starting, which then never starts.
func TestPowerOffEndsStart(t *testing.T) {
	m, clk, b := backed(t, slow)
	applied(t, m, hostOn)
	clk.Advance(2 * time.Second)
	applied(t, m, hostOff)
	wantValue(t, m, hostPower, statekey.PowerOff, "at once, as it never came up")
	clk.Advance(time.Hour)
	wantValue(t, m, hostPower, statekey.PowerOff, "long after")
	applied(t, m, hostOn)
	clk.Advance(time.Hour)
	applied(t, m, hostOp(bmc, machine.NMI))
	wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
}

// A power-off cuts the power of a computer in a reset, which does not come back.
func TestPowerOffEndsReset(t *testing.T) {
	for _, class := range []machine.ResetClass{machine.HostReset, machine.DCCycle, machine.ACCycle} {
		t.Run(string(class), func(t *testing.T) {
			m, clk, _ := backed(t, map[string]machine.Delays{"host": {Off: 3 * time.Second,
				Resets: map[machine.ResetClass]time.Duration{class: 10 * time.Second}}})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hostCycle(bmc, class))
			clk.Advance(time.Second)
			refusedBy(t, m, hostOn, "transition")
			applied(t, m, hostOff)
			clk.Advance(3 * time.Second)
			wantValue(t, m, hostPower, statekey.PowerOff, "at the end of the power-off's time")
			clk.Advance(time.Hour)
			wantValue(t, m, hostPower, statekey.PowerOff, "long after")
			wantValue(t, m, statekey.UnitPower, statekey.Standby, "with no computer on")
			applied(t, m, hostOn)
			wantValue(t, m, hostPower, statekey.PowerOn, "turned on again")
		})
	}
}

// What would undo or replace the act under way is refused.
func TestPowerRequestAgainst(t *testing.T) {
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	for _, c := range []struct {
		what    string
		under   machine.Command
		refused []machine.Command
	}{
		{"a start", hostOn, []machine.Command{shutdown, reset, cycle}},
		{"a power-off", hostOff, []machine.Command{hostOn, reset, hostOp(bmc, machine.Restart), hostOp(bmc, machine.Button)}},
		{"a reset", reset, []machine.Command{hostOn, shutdown, cycle}},
	} {
		t.Run(c.what, func(t *testing.T) {
			m, clk, _ := backed(t, slow)
			if c.under != hostOn {
				applied(t, m, hostOn)
				clk.Advance(time.Hour)
			}
			applied(t, m, c.under)
			for _, r := range c.refused {
				refusedBy(t, m, r, "transition")
			}
		})
	}
}
