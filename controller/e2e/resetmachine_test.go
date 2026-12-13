// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// TestResetReachesTheMachine pins that a controller's own reset is the machine's BMC reset for that controller, so
// firmware that a BMC reset realises activates on it, and that what is no reset of the controller issues none.
func TestResetReachesTheMachine(t *testing.T) {
	for _, c := range []struct {
		what string
		do   func(w *wrig)
	}{
		{"an operator's reset", func(w *wrig) { w.sim.Reset() }},
		{"an operator's factory default", func(w *wrig) { w.sim.FactoryDefault() }},
		{"the manager's reset action", func(w *wrig) {
			w.wantDone("the manager reset", w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`))
		}},
	} {
		t.Run(c.what+" is the controller's BMC reset", func(t *testing.T) {
			for _, f := range families {
				w := writeRigOn(t, f, tagged(), managing(t, managerAt))
				w.wantNoCommand("before")
				c.do(w)
				w.wantCommands(c.what, ownReset)
			}
		})
	}
	t.Run("a refused manager reset, a lockdown and a host reset issue no BMC reset", func(t *testing.T) {
		for _, f := range families {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			w.sim.Lockdown(true)
			w.sim.Lockdown(false)
			w.wantRefusal("a type no restart", w.write("POST", managerResetAt, `{"ResetType":"ForceOff"}`),
				f.forms.Unsupported)
			w.wantDone("a host reset", w.write("POST", reset1, resetBody("ForceRestart")))
			w.wantCommands("the host reset alone", machine.Reset{Target: "host", Class: machine.HostReset})
		}
	})
	t.Run("a controller that judges no writes has no identity to reset by", func(t *testing.T) {
		w := writeRigOn(t, families[0], tagged())
		sim, err := controller.New(tagged(), direct, w.m, w.clk)
		if err != nil {
			t.Fatal(err)
		}
		sim.Reset()
		if cs := w.m.Commands(); len(cs) != 0 {
			t.Errorf("a reset with no writes gave the machine %+v, want nothing", cs)
		}
	})
}

// TestResetOfAnUnwiredController pins that a machine refusing the controller's own reset, but for a node with no
// power, is a fault, and that one with no power is not.
func TestResetOfAnUnwiredController(t *testing.T) {
	for _, c := range []struct {
		what   string
		result machine.Result
		panics bool
	}{
		{"an unknown controller", machine.Result{Outcome: machine.Invalid}, true},
		{"another refusal", machine.Result{Outcome: machine.Refused, Constraint: "transition"}, true},
		{"a node with no power", machine.Result{Outcome: machine.Refused, Constraint: machine.ACOff}, false},
		{"applied", machine.Result{Outcome: machine.Applied}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := writeRigOn(t, families[0], tagged())
			w.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) { return c.result, nil })
			defer func() {
				if got := recover() != nil; got != c.panics {
					t.Errorf("a reset the machine answers %+v panicked: %v, want %v", c.result, got, c.panics)
				}
			}()
			w.sim.Reset()
		})
	}
}
