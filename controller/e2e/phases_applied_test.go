// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// A service whose Task is completed once the image is applied leaves the reset that activates it to the client: the run goes
// on to its end as any does, and nothing that befalls the image from then changes the Task.
func TestTaskCompletedAtApply(t *testing.T) {
	applied := func(t *testing.T) (f *flashed, loc string) {
		t.Helper()
		cfg := phased()
		cfg.Phases.TaskAtApply = true
		f = flashRigOf(t, cfg)
		loc, _, _, _ = taskOf(t, f.push(pushURI, imgGood))
		f.after(verifyFor)
		if st, pc, _ := f.task(t, loc); st != `"Running"` || pc != "50" {
			t.Fatalf("in its apply the Task is %s at %s, want it running", st, pc)
		}
		return f, loc
	}
	t.Run("T-UPDATE-003", func(t *testing.T) {
		for _, c := range []struct {
			name, state, phase string
			then               []machine.Change
		}{
			{"the reset activates it", update.RunCompleted, update.PhaseDone,
				[]machine.Change{dropped(gpuPend), holding(gpuAct, "v2")}},
			{"the image is lost before it", update.RunAbandoned, update.PhaseActivate, []machine.Change{dropped(gpuPend)}},
		} {
			t.Run(c.name, func(t *testing.T) {
				f, loc := applied(t)
				f.after(applyFor)
				f.applyDone("v2")
				f.settles(t, update.RunRunning, update.PhaseActivate)
				st, pc, msgs := f.task(t, loc)
				if st != `"Completed"` || pc != "100" || !slices.Equal(msgs, []string{"T.1", "V.1", "A.1", "W.1"}) {
					t.Errorf("once applied the Task is %s at %s with %v, want it completed", st, pc, msgs)
				}
				done := f.read(loc).Body
				f.after(verifyFor)
				f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, c.then...)
				f.settles(t, c.state, c.phase)
				if got := f.read(loc).Body; string(got) != string(done) {
					t.Errorf("the Task became %s, want it as it was completed: %s", got, done)
				}
			})
		}
	})
	t.Run("an apply that is cut ends the Task in its exception", func(t *testing.T) {
		f, loc := applied(t)
		f.cut(holding(gpuMark, "1"))
		f.settles(t, update.RunInterrupted, update.PhaseApply)
		if st, pc, _ := f.task(t, loc); st != `"Exception"` || pc != "50" {
			t.Errorf("the Task is %s at %s, want its exception in the apply", st, pc)
		}
	})
	t.Run("an apply that the machine refuses ends the Task in its exception", func(t *testing.T) {
		cfg := phased()
		cfg.Phases.TaskAtApply = true
		f := flashRigOf(t, cfg)
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
		f.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
			return machine.Result{Outcome: machine.Refused, Constraint: "dark"}, nil
		})
		f.after(verifyFor)
		f.wantRun(t, "after the refusal", update.RunRefused, update.PhaseApply)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("the Task is %s, want its exception", st)
		}
	})
	t.Run("a stall in the activation holds the Task running until it is over", func(t *testing.T) {
		for _, c := range []struct {
			name string
			end  func(t *testing.T, f *flashed, stall int) *wrig
		}{
			{"cleared", func(t *testing.T, f *flashed, stall int) *wrig {
				if err := f.cfg.Ledger.ClearStall(stall); err != nil {
					t.Fatal(err)
				}
				return f.wrig
			}},
			{"lost with the controller that held it", func(t *testing.T, f *flashed, _ int) *wrig {
				next := f.successor(t, f.cfg)
				next.sim.Continue(f.sim)
				return next
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := phased()
				cfg.Phases.TaskAtApply = true
				f := flashRigOf(t, cfg)
				stall := f.armed(t, update.Stalling{Phase: update.PhaseActivate})
				loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
				f.after(verifyFor)
				f.applyDone("v2")
				f.stalledAt(t, update.PhaseActivate)
				if st, pc, _ := f.task(t, loc); st != `"Running"` || pc != "75" {
					t.Errorf("stalled, the Task is %s at %s, want it running", st, pc)
				}
				f.wrig = c.end(t, f, stall)
				if st, pc, _ := f.task(t, loc); st != `"Completed"` || pc != "100" {
					t.Errorf("once the stall is over the Task is %s at %s, want it completed", st, pc)
				}
				f.wantRun(t, "once the stall is over", update.RunRunning, update.PhaseActivate)
			})
		}
	})
}
