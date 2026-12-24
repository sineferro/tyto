// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"io"
	"sync/atomic"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// A restore gives the state saved, which holds no update and no Task: whatever phase an update is in, it is abandoned
// there, it flashes nothing more, and the controller is free.
func TestUpdateRestored(t *testing.T) {
	pushed := func(t *testing.T, f *flashed) { taskOf(t, f.push(pushURI, imgGood)) }
	heldIn := func(phase string) func(*testing.T, *flashed) {
		return func(t *testing.T, f *flashed) {
			f.armed(t, update.Stalling{Phase: phase, Count: 1})
			pushed(t, f)
			f.after(verifyFor)
			if phase == update.PhaseActivate {
				f.applyDone("v2")
			}
			f.stalledAt(t, phase)
		}
	}
	refusedIn := func(phase string) func(*update.Config) {
		return func(u *update.Config) {
			u.Refusals["bad-image"] = update.Refusal{Task: &update.TaskEnd{Phase: phase, Messages: []string{"R.1"}}}
		}
	}
	for _, c := range []struct {
		name  string
		cfg   func(*update.Config)
		to    func(*testing.T, *flashed)
		phase string
		asked int // the flashes asked for before the restore
	}{
		{"held in its transfer", nil, heldIn(update.PhaseTransfer), update.PhaseTransfer, 0},
		{"in its verify", nil, pushed, update.PhaseVerify, 0},
		{"held in its verify", nil, heldIn(update.PhaseVerify), update.PhaseVerify, 0},
		{"held before its flash", nil, heldIn(update.PhaseApply), update.PhaseApply, 0},
		{"in its apply", nil, func(t *testing.T, f *flashed) { pushed(t, f); f.after(verifyFor) }, update.PhaseApply, 1},
		{"awaiting its activation", nil, func(t *testing.T, f *flashed) {
			pushed(t, f)
			f.after(verifyFor)
			f.applyDone("v2")
			f.settles(t, update.RunRunning, update.PhaseActivate)
		}, update.PhaseActivate, 1},
		{"held as it awaits its activation", nil, heldIn(update.PhaseActivate), update.PhaseActivate, 1},
		{"to be refused in its verify", refusedIn(update.PhaseVerify),
			func(t *testing.T, f *flashed) { taskOf(t, f.push(pushURI, imgBad)) }, update.PhaseVerify, 0},
		{"to be refused in its activate", refusedIn(update.PhaseActivate), func(t *testing.T, f *flashed) {
			taskOf(t, f.push(pushURI, imgBad))
			f.after(verifyFor)
		}, update.PhaseApply, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := phased()
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			f := flashRigOf(t, cfg)
			saved := f.sim.Save()
			c.to(t, f)
			f.wantRun(t, "before the restore", update.RunRunning, c.phase)
			testkit.Must(t, f.sim.Restore(saved))
			if r := f.wantRun(t, "restored", update.RunAbandoned, c.phase); r.Ended == nil || r.Stalled {
				t.Errorf("the run is %+v, want it ended and not stalled", r)
			}
			if n, _ := valueAt(t, f.read(tasks), "/Members@odata.count"); n != "0" {
				t.Errorf("the restored controller lists %s Tasks, want none", n)
			}
			f.cfg.Ledger.ClearStalls()
			f.after(verifyFor + applyFor)
			if got := f.flashes(); len(got) != c.asked {
				t.Errorf("flashes %+v, want the %d asked before the restore", got, c.asked)
			}
			loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
			if loc != tasks+"/2" {
				t.Errorf("the next update's Task is %s, want one of an id not given yet", loc)
			}
			f.after(verifyFor)
			if got := f.flashes(); len(got) != c.asked+1 {
				t.Errorf("flashes %+v, want the next update's one more", got)
			}
		})
	}
	t.Run("one that has ended has no Task, and its run stays as it ended", func(t *testing.T) {
		f := flashRigOf(t, updated())
		saved := f.sim.Save()
		pushed(t, f)
		testkit.Must(t, f.sim.Restore(saved))
		f.wantRun(t, "restored", update.RunCompleted, update.PhaseDone)
		if n, _ := valueAt(t, f.read(tasks), "/Members@odata.count"); n != "0" {
			t.Errorf("the restored controller lists %s Tasks, want none", n)
		}
	})
	t.Run("one a controller that takes none follows for the one it replaced", func(t *testing.T) {
		f := flashRigOf(t, phased())
		pushed(t, f)
		f.after(verifyFor)
		next := f.successorOn(t, f.m, nil)
		next.sim.Continue(f.sim)
		testkit.Must(t, next.sim.Restore(next.sim.Save()))
		f.wantRun(t, "restored", update.RunAbandoned, update.PhaseApply)
	})
	t.Run("one whose image is being fetched", func(t *testing.T) {
		srv := serve(t, true, stalled(served(imgGood)))
		cfg := phased()
		cfg.Fetch = fetching(t, new(atomic.Int32))().Fetch
		f := flashRigOf(t, cfg)
		saved := f.sim.Save()
		first := later(t, func() controller.Answer { return f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
		arrived(t, srv.entered)
		testkit.Must(t, f.sim.Restore(saved))
		if a := wait(t, "the abandoned fetch", first); !a.Unanswered {
			t.Errorf("a fetch the restore overtook answered %+v, want none", a)
		}
		f.wantRun(t, "restored", update.RunAbandoned, update.PhaseTransfer)
		taskOf(t, f.push(pushURI, imgGood))
	})
	t.Run("one whose image is still being sent", func(t *testing.T) {
		f := flashRigOf(t, phased())
		saved := f.sim.Save()
		body, sent := io.Pipe()
		first := later(t, func() controller.Answer { return f.stream(pushURI, body, int64(len(imgGood))) })
		_, err := sent.Write(imgGood[:1])
		testkit.Must(t, err)
		testkit.Must(t, f.sim.Restore(saved))
		_, err = io.Copy(sent, bytes.NewReader(imgGood[1:]))
		testkit.Must(t, err)
		testkit.Must(t, sent.Close())
		if a := wait(t, "the abandoned push", first); !a.Unanswered {
			t.Errorf("a push the restore overtook answered %+v, want none", a)
		}
		f.wantRun(t, "restored", update.RunAbandoned, update.PhaseTransfer)
		f.after(verifyFor)
		if got := f.flashes(); len(got) != 0 {
			t.Errorf("flashes %+v, want none", got)
		}
	})
}

// Once a restore has begun, the machine that it is about to put its state in is asked for nothing by an update, and what the
// machine then does is no end of one.
func TestUpdateRestoring(t *testing.T) {
	f := flashRigOf(t, phased())
	taskOf(t, f.push(pushURI, imgGood))
	f.sim.Restoring()
	f.after(verifyFor)
	if got := f.flashes(); len(got) != 0 {
		t.Errorf("flashes %+v, want none", got)
	}
	f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(gpuAct, "v2"))
	f.wantRun(t, "restoring", update.RunAbandoned, update.PhaseVerify)
}
