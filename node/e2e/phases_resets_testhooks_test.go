// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// A client's update has the BMC restart by itself, with no reset of anyone's: it answers nothing for as long as it boots, and
// comes back at the level of its new image, with the BIOS image active too by the reset it made of the computer.
func TestUpdateRestartsBMC(t *testing.T) {
	watchMoves(t)
	w, s, release := watched(t, "", "itself")
	defer release()
	defer s.LetAll()
	r := modelServed(t, levelRig(t, "uplevels", bootStated,
		machines.Replace("platforms/uplevels/controllers/bmc/L1.yaml", "    mismatch: unknown-image\n",
			"    mismatch: unknown-image\n    phases:\n      verify: {for: 10s}\n      apply: {for: 90s}\n"+
				"      activate: {resets: [host-reset, controller-reset]}\n")))
	if got := r.version(t); got != imageL1 {
		t.Fatalf("the BMC starts at %s, want L1", got)
	}
	pushed := pushImage(t, r, imageGood)
	if loc, _ := wire.Get(pushed.Headers, "Location"); pushed.Status != 202 || loc == "" {
		t.Fatalf("push = %d at %q, want 202 and a Task", pushed.Status, loc)
	}
	r.clk.Advance(verifyTime)
	runOf(t, r, update.RunRunning, update.PhaseApply)
	if got := r.version(t); got != imageL1 {
		t.Errorf("as it applies the BMC shows %s, want L1", got)
	}
	r.clk.Advance(applyTime)
	nodetest.Within(t, s.At["itself"])
	s.LetAll()
	runOf(t, r, update.RunCompleted, update.PhaseDone)
	for r.n.Bundle() != "b2" {
		nodetest.Within(t, w.decided)
	}
	r.wantDropped(t, "GET", activeAt)
	r.clk.Advance(bmcBoot)
	if got := r.version(t); got != imageL2 {
		t.Errorf("once back the BMC shows %s, want L2", got)
	}
	if got := activeOf(r.n, "bios", "fw"); got != "3.1" {
		t.Errorf("the BIOS runs %s, want the image's 3.1", got)
	}
}

// atRestarts moves r to the level whose controller restarts by itself after its update, and has it take one.
func atRestarts(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if got := pushImage(t, r, imageGood); got.Status != 202 {
		t.Fatalf("push = %d, want 202", got.Status)
	}
}

// An advance past the end of the flash holds the reset off, but where it stops for an entry of the schedule.
func TestUpdateRestartsAfterAdvance(t *testing.T) {
	const entry = 10 * time.Minute
	for name, may := range map[string][]time.Duration{"in one step": {time.Hour}, "past an entry": {entry, time.Hour}} {
		t.Run(name, func(t *testing.T) {
			watchMoves(t)
			r := modelServed(t, levelRig(t, "uplevels"))
			atRestarts(t, r)
			if len(may) > 1 {
				adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", fmt.Sprintf(
					`{"after":%q,"act":"update-refuse","body":{"form":"bad-image"}}`, entry))
			}
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
			runOf(t, r, update.RunCompleted, update.PhaseDone)
			var at []time.Duration
			batches, _, _ := r.n.Machine().Events(0)
			for _, b := range batches {
				if b.Cause.Act == (machine.Reset{Target: "bmc", Class: machine.ControllerReset}) {
					at = append(at, b.At.Sub(epoch))
				}
			}
			if len(at) != 1 || !slices.Contains(may, at[0]) {
				t.Errorf("the BMC reset itself %v after the update began, want it once, after one of %v", at, may)
			}
		})
	}
}

// A power-off under way as the flash ends is waited for, with the BMC up and busy. It leaves the computer off, where no reset
// makes the BIOS image active: the BMC's own comes all the same, and the BIOS's waits for the computer to be turned on.
func TestUpdateRestartsPastPowerOff(t *testing.T) {
	watchMoves(t)
	_, s, release := watched(t, "", "itself")
	defer release()
	r := modelServed(t, levelRig(t, "uplevels", powerTakes(time.Minute)))
	atRestarts(t, r)
	r.clk.Advance(verifyTime)
	runOf(t, r, update.RunRunning, update.PhaseApply)
	r.clk.Advance(applyTime - time.Second)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
	r.clk.Advance(time.Second)
	nodetest.Within(t, s.At["itself"])
	timers := r.clk.Waiters()
	s.LetAll()
	testkit.Must(t, r.clk.BlockUntil(timers+1, failsafe)) // the time to ask again
	if got := pushImage(t, r, imageGood); got.Status == 202 {
		t.Error("an update was taken before the reset that the BMC has still to make")
	}
	if got := r.Fetch(t, "GET", activeAt); got.Status != 200 {
		t.Errorf("a read as the BMC waits = %d, want 200", got.Status)
	}
	r.clk.Advance(time.Minute)
	untilActive(t, r, "bmc", "image")
	r.wantDropped(t, "GET", activeAt)
	r.clk.Advance(bootTimeOf(t))
	bios := statekey.Slot("bios", "fw", statekey.Pending)
	if v, held := r.n.Machine().View().Value(bios); !held || v.Text != "3.1" {
		t.Errorf("with the computer off the BIOS image waiting is %q, want the update's 3.1", v.Text)
	}
	runOf(t, r, update.RunRunning, update.PhaseActivate)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
	r.clk.Advance(time.Minute)
	runOf(t, r, update.RunCompleted, update.PhaseDone)
}

// A node that ends with a reset still to make ends as any other, and leaves nothing of the update running.
func TestShutdownBeforeRestart(t *testing.T) {
	for name, held := range map[string]bool{"as the reset has its turn": true, "as the computer changes its power": false} {
		t.Run(name, func(t *testing.T) {
			watchMoves(t)
			_, s, release := watched(t, "", "itself", "shutdown")
			defer release()
			clk := clock.NewDriven(epoch)
			r, stop := stoppable(t, levelRig(t, "uplevels", powerTakes(time.Hour)), clk)
			atRestarts(t, r)
			clk.Advance(verifyTime)
			runOf(t, r, update.RunRunning, update.PhaseApply)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			clk.Advance(applyTime)
			nodetest.Within(t, s.At["itself"])
			if !held {
				timers := clk.Waiters()
				s.Let["itself"]()
				testkit.Must(t, clk.BlockUntil(timers+1, failsafe)) // the time to ask again
			}
			over := make(chan struct{})
			go func() {
				defer close(over)
				stop()
				update.Unwatched()
			}()
			nodetest.Within(t, s.At["shutdown"])
			s.LetAll()
			nodetest.Within(t, over)
			if f := r.n.Validity().Failures; len(f) != 0 {
				t.Errorf("the node lists %+v, want nothing failed", f)
			}
		})
	}
}

// untilActive waits until no image of the part's firmware is pending.
func untilActive(t *testing.T, r *replay, part, firmware string) {
	t.Helper()
	m := r.n.Machine()
	for {
		view := m.View()
		if _, held := view.Value(statekey.Slot(part, firmware, statekey.Pending)); !held {
			return
		}
		if batches, more, _ := m.Events(view.Seq()); len(batches) == 0 {
			nodetest.Within(t, more)
		}
	}
}

// powerTakes has the computer of the uplevels machine take d to power on or off.
func powerTakes(d time.Duration) machines.Change {
	return machines.Replace("platforms/uplevels/hardware.yaml", "statechart:\n", "hosts:\n  host: {powerTime: "+d.String()+
		"}\nstatechart:\n")
}
