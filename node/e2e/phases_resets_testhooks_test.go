// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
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

// An advance past the end of the flash has the reset made at that end, whatever else it goes past: so one seed gives one run.
// Where the reset has to wait, for a power-off or for a stall that an entry clears, it is made as soon as it may.
func TestUpdateRestartsInAdvance(t *testing.T) {
	const flashed = verifyTime + applyTime
	entry := func(t *testing.T, r *replay, after time.Duration, act, body string) {
		t.Helper()
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", fmt.Sprintf(`{"after":%q,"act":%q,"body":%s}`, after, act, body))
	}
	for _, c := range []struct {
		name          string
		with          []machines.Change
		before, after func(t *testing.T, r *replay) // the push
		want          time.Duration
	}{
		{"in one step", nil, nil, nil, flashed},
		{"past an entry", nil, nil, func(t *testing.T, r *replay) {
			entry(t, r, 10*time.Minute, "update-refuse", `{"form":"bad-image"}`)
		}, flashed},
		{"past a power-off", []machines.Change{powerTakes(time.Minute)}, nil, func(t *testing.T, r *replay) {
			entry(t, r, flashed-20*time.Second, "machine-button-hold", `{"computer":"host"}`)
		}, flashed + 40*time.Second},
		{"past a stall", nil, func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/update/stall", `{"phase":"activate"}`)
			entry(t, r, 10*time.Minute, "update-stall-clear", `{"all":true}`)
			entry(t, r, 20*time.Minute, "update-refuse", `{"form":"bad-image"}`)
		}, nil, 10 * time.Minute},
		{"past a stall of the apply, which then runs whole", nil, func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/update/stall", `{"phase":"apply"}`)
			entry(t, r, 10*time.Minute, "update-stall-clear", `{"all":true}`)
		}, nil, 10*time.Minute + applyTime},
		{"past a stall cleared just before it", nil, func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/update/stall", `{"phase":"activate"}`)
		}, func(t *testing.T, r *replay) {
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"10m"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", `{"all":true}`)
		}, 10 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			watchMoves(t)
			r := modelServed(t, levelRig(t, "uplevels", c.with...))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if c.before != nil {
				c.before(t, r)
			}
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Fatalf("push = %d, want 202", got.Status)
			}
			if c.after != nil {
				c.after(t, r)
			}
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
			var at []time.Duration
			batches, _, _ := r.n.Machine().Events(0)
			for _, b := range batches {
				if b.Cause.Act == (machine.Reset{Target: "bmc", Class: machine.ControllerReset}) {
					at = append(at, b.At.Sub(epoch))
				}
			}
			if !slices.Equal(at, []time.Duration{c.want}) {
				t.Errorf("the BMC reset itself %v after the update began, want it once, after %v", at, c.want)
			}
		})
	}
}

// The update that a move to another level takes along ends with its reset at the flash's end too.
func TestUpdateRestartsInAdvanceMoved(t *testing.T) {
	watchMoves(t)
	r := modelServed(t, levelRig(t, "uplevels"))
	atRestarts(t, r)
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"20s"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
	runOf(t, r, update.RunCompleted, update.PhaseDone)
	if ended := updatesOf(t, r).Runs[0].Ended; ended == nil || !ended.Equal(epoch.Add(verifyTime+applyTime)) {
		t.Errorf("the run ended at %v, want the end of the flash", ended)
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
