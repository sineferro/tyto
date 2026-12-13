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

func TestFirmwareStepsPhased(t *testing.T) {
	t.Run("T-MODEL-450", func(t *testing.T) {
		for _, c := range []struct {
			phase string
			ends  time.Duration // from the answer
			ran   []string      // the phases' messages the Task shows when it ends
		}{
			{"verify", verifyFor, []string{"T.1", "V.1"}},
			{"activate", verifyFor + applyFor, []string{"T.1", "V.1", "A.1"}},
		} {
			t.Run("a refusal in "+c.phase+" runs to its phase, flashing nothing", func(t *testing.T) {
				cfg := lockedRefusals()
				cfg.Refusals["blocked"] = controller.UpdateRefusal{Task: &controller.TaskEnd{Phase: c.phase,
					Messages: []string{"S.1"}}}
				cfg.Blocked = "blocked"
				cfg.Follows = func(machine.Instant, []machine.WriteSlot) bool { return false }
				f := flashRigOn(t, tagged(), cfg)
				loc, state, _, msgs := taskOf(t, f.push(pushURI, imgGood))
				if state != "Running" || !slices.Equal(msgs, []string{"T.1", "V.1"}) {
					t.Fatalf("at the answer the Task is %s with %v, want running in its verify", state, msgs)
				}
				f.after(c.ends - time.Second)
				if st, _, _ := f.task(t, loc); st != `"Running"` {
					t.Fatalf("a second before its instant the Task is %s, want running", st)
				}
				f.after(time.Second)
				st, _, msgs := f.task(t, loc)
				if want := append(slices.Clone(c.ran), "S.1"); st != `"Exception"` || !slices.Equal(msgs, want) {
					t.Errorf("at its instant the Task is %s with %v, want an exception with %v", st, msgs, want)
				}
				r := f.wantRun(t, "at its instant", controller.RunRefused, c.phase)
				if r.By != controller.ByStep || len(r.Sets) != 0 {
					t.Errorf("the run is by %q and set %v, want by steps and no version", r.By, r.Sets)
				}
				if got := f.flashes(); len(got) != 0 {
					t.Errorf("a refused update flashed %+v", got)
				}
			})
		}
		t.Run("the same update, allowed, is flashed after its verify", func(t *testing.T) {
			cfg := lockedRefusals()
			end := controller.TaskEnd{Phase: "verify", Messages: []string{"S.1"}}
			cfg.Refusals["blocked"] = controller.UpdateRefusal{Task: &end}
			cfg.Blocked = "blocked"
			cfg.Follows = func(machine.Instant, []machine.WriteSlot) bool { return true }
			f := flashRigOn(t, tagged(), cfg)
			taskOf(t, f.push(pushURI, imgGood))
			f.after(verifyFor)
			if got := f.flashes(); len(got) != 1 {
				t.Errorf("flashes %+v, want the one image", got)
			}
			if r := f.wantRun(t, "in its apply", controller.RunRunning, controller.PhaseApply); r.By != "" {
				t.Errorf("the run is by %q, want none", r.By)
			}
		})
	})
}
