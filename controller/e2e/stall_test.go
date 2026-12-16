// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// armed arms s on the rig's ledger, and gives its id.
func (f *flashed) armed(t *testing.T, s controller.Stalling) int {
	t.Helper()
	id, err := f.cfg.Ledger.Stall(s, f.clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// stalledAt waits until the first run is stalled in phase.
func (f *flashed) stalledAt(t *testing.T, phase string) {
	t.Helper()
	for {
		if r := f.run(t); r.Stalled && r.Phase == phase {
			return
		}
		select {
		case <-f.moved:
		case <-time.After(30 * time.Second):
			t.Fatalf("the update did not stall in %s, the run is %+v", phase, f.run(t))
		}
	}
}

// activating is a rig whose first update of the good image waits for its activation, held there by a stall.
func activating(t *testing.T) *flashed {
	t.Helper()
	f := flashRigOf(t, phased())
	f.armed(t, controller.Stalling{Phase: controller.PhaseActivate})
	taskOf(t, f.push(pushURI, imgGood))
	f.after(verifyFor)
	f.applyDone("v2")
	f.stalledAt(t, controller.PhaseActivate)
	return f
}

func TestUpdateStallRig(t *testing.T) {
	t.Run("an apply stall cleared before the apply leaves a refused flash's Task as with no stall armed", func(t *testing.T) {
		refusedFlash := func(t *testing.T, stall bool) []string {
			f := flashRigOf(t, phased())
			id := f.armed(t, controller.Stalling{Phase: controller.PhaseApply})
			if !stall {
				if err := f.cfg.Ledger.ClearStall(id); err != nil {
					t.Fatal(err)
				}
			}
			loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
			if stall {
				if err := f.cfg.Ledger.ClearStall(id); err != nil {
					t.Fatal(err)
				}
			}
			f.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
				return machine.Result{Outcome: machine.Refused, Constraint: "dark"}, nil
			})
			f.after(verifyFor)
			f.wantRun(t, "after the refusal", controller.RunRefused, controller.PhaseApply)
			_, _, msgs := f.task(t, loc)
			return msgs
		}
		if got, want := refusedFlash(t, true), refusedFlash(t, false); !slices.Equal(got, want) {
			t.Errorf("the Task holds %v, want %v as with the stall cleared before the update", got, want)
		}
	})
	t.Run("a stall scoped to the controller or a component the update sets holds it; one scoped elsewhere does not",
		func(t *testing.T) {
			for _, c := range []struct {
				name  string
				stall controller.Stalling
				image []byte
				holds bool
			}{
				{"the controller", controller.Stalling{Phase: controller.PhaseVerify, Controller: "bmc"}, imgGood, true},
				{"another controller", controller.Stalling{Phase: controller.PhaseVerify, Controller: "other"}, imgGood, false},
				{"a component it sets", controller.Stalling{Phase: controller.PhaseVerify, Component: "board1"}, imgTwo, true},
				{"a component it does not set", controller.Stalling{Phase: controller.PhaseVerify, Component: "board1"},
					imgGood, false},
			} {
				t.Run(c.name, func(t *testing.T) {
					f := flashRigOf(t, phased())
					f.armed(t, c.stall)
					taskOf(t, f.push(pushURI, c.image))
					if c.holds {
						f.stalledAt(t, controller.PhaseVerify)
						f.after(time.Hour)
						f.wantRun(t, "in the stall", controller.RunRunning, controller.PhaseVerify)
						return
					}
					f.after(verifyFor)
					if r := f.wantRun(t, "past the verify", controller.RunRunning, controller.PhaseApply); r.Stalled {
						t.Errorf("the run is %+v, want it not stalled", r)
					}
				})
			}
		})
	t.Run("a count of one holds one of two updates that each took the stall before either reached its phase", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.armed(t, controller.Stalling{Phase: controller.PhaseApply, Count: 1})
		next := f.successor(t, phased())
		taskOf(t, f.push(pushURI, imgGood))
		taskOf(t, next.push(pushURI, imgGood))
		f.after(verifyFor)
		for {
			rs := f.cfg.Ledger.Report().Runs
			if len(rs) == 2 && rs[0].Phase == controller.PhaseApply && rs[1].Phase == controller.PhaseApply {
				if rs[0].Stalled == rs[1].Stalled {
					t.Errorf("the runs are %+v, want one of them stalled", rs)
				}
				break
			}
			select {
			case <-f.moved:
			case <-time.After(30 * time.Second):
				t.Fatalf("the updates did not both reach their apply, the runs are %+v", rs)
			}
		}
	})
	t.Run("a window selects the updates a stall holds", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.armed(t, controller.Stalling{Phase: controller.PhaseVerify, After: time.Hour})
		taskOf(t, f.push(pushURI, imgGood))
		f.after(verifyFor)
		if r := f.wantRun(t, "before the window", controller.RunRunning, controller.PhaseApply); r.Stalled {
			t.Errorf("an update before the window is %+v, want it not stalled", r)
		}
	})
	t.Run("a window does not bound the hold of an update it selected", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.armed(t, controller.Stalling{Phase: controller.PhaseVerify, For: time.Minute})
		taskOf(t, f.push(pushURI, imgGood))
		f.stalledAt(t, controller.PhaseVerify)
		f.after(time.Hour)
		if r := f.wantRun(t, "past the window", controller.RunRunning, controller.PhaseVerify); !r.Stalled {
			t.Errorf("an update stalled in the window is %+v past it, want it still stalled", r)
		}
	})
	t.Run("a controller that replaces another abandons an update stalled before its flash", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.armed(t, controller.Stalling{Phase: controller.PhaseVerify})
		taskOf(t, f.push(pushURI, imgGood))
		f.stalledAt(t, controller.PhaseVerify)
		next := f.successor(t, phased())
		next.sim.Continue(f.sim)
		if r := f.wantRun(t, "after the move", controller.RunAbandoned, controller.PhaseVerify); r.Stalled || r.Ended == nil {
			t.Errorf("the run is %+v, want it ended and no longer stalled", r)
		}
		f.after(verifyFor + applyFor)
		if len(f.flashes()) != 0 {
			t.Errorf("flashes %+v after the move, want none", f.flashes())
		}
	})
	t.Run("a controller that replaces another ends the stall of an update awaiting its activation, which goes on",
		func(t *testing.T) {
			f := activating(t)
			next := f.successor(t, phased())
			next.sim.Continue(f.sim)
			if r := f.wantRun(t, "after the move", controller.RunRunning, controller.PhaseActivate); r.Stalled {
				t.Errorf("the run is %+v, want it no longer stalled", r)
			}
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
			f.settles(t, controller.RunCompleted, controller.PhaseDone)
		})
	t.Run("a reset that ends an activation stall once every image is realised completes the update", func(t *testing.T) {
		f := activating(t)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
		f.after(time.Hour)
		f.wantRun(t, "realised in the stall", controller.RunRunning, controller.PhaseActivate)
		f.sim.Reset()
		f.settles(t, controller.RunCompleted, controller.PhaseDone)
	})
}
