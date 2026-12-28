// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
)

func TestRunnerHold(t *testing.T) {
	stopped := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	t.Run("a reset ends the fetches held in the life it ends, and not one let go", func(t *testing.T) {
		u := New(Controller{}, nil)
		held, stopHeld := stopped()
		let, stopLet := stopped()
		u.Hold(0, stopHeld)
		u.Hold(0, stopLet)()
		u.Reset()
		if held.Err() == nil {
			t.Error("a reset left a fetch it overtook to go on")
		}
		if let.Err() != nil {
			t.Error("a reset ended a fetch that was done")
		}
	})
	t.Run("a reset that panics lets go of the controller", func(t *testing.T) {
		u := New(Controller{}, nil)
		u.Hold(0, func() { panic("a fetch torn") })
		func() {
			defer func() { _ = recover() }()
			u.Reset()
		}()
		if !u.mu.TryLock() {
			t.Error("a reset that panicked left the controller held")
		}
	})
	t.Run("a fetch begun in a life a reset ended is ended at once", func(t *testing.T) {
		u := New(Controller{}, nil)
		u.Reset()
		late, stop := stopped()
		u.Hold(0, stop)
		if late.Err() == nil {
			t.Error("a fetch begun after the reset that overtook its update was let go on")
		}
		later, stopLater := stopped()
		u.Hold(1, stopLater)
		if later.Err() != nil {
			t.Error("a fetch of the controller's current life was ended")
		}
	})
}

// A reset between the claim of an update and its fetch in the background has none begin.
func TestRunnerFetchOvertaken(t *testing.T) {
	l := NewLedger()
	r := New(Controller{Clock: clock.NewDriven(time.Unix(0, 0))}, &Config{Ledger: l})
	id := r.Begin("simple-update", time.Unix(0, 0))
	epoch, _ := r.Claim(id)
	r.Reset()
	if _, begun := r.Fetch(id, epoch, nil, nil, time.Unix(0, 0)); begun || len(r.tasks) != 0 || len(r.flying) != 0 {
		t.Errorf("a fetch overtaken by a reset began %v, with %d Tasks and %d flights", begun, len(r.tasks), len(r.flying))
	}
}

func TestRunnerClaim(t *testing.T) {
	t.Run("a run lets go only of the claim it holds", func(t *testing.T) {
		u := New(Controller{}, nil)
		u.Claim(1)
		u.Release(1)
		if _, ok := u.Claim(2); !ok {
			t.Fatal("a claim let go of was still held")
		}
		u.Release(1)
		if _, ok := u.Claim(3); ok {
			t.Error("a run let go of a claim another run holds")
		}
	})
}

// A controller holds sixteen Tasks, and drops the oldest that has ended, or the oldest where all run.
func TestRunnerTasks(t *testing.T) {
	const most = 16
	for _, c := range []struct {
		name    string
		running func(id int) bool
		dropped int
	}{
		{"the oldest has ended", func(int) bool { return false }, 1},
		{"the oldest runs", func(id int) bool { return id < 3 }, 3},
		{"all run", func(int) bool { return true }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := New(Controller{}, nil)
			var want []int
			for id := range most + 1 {
				r.add(0, Task{ID: id + 1, Running: c.running(id + 1)})
				if id == most-1 && len(r.Tasks()) != most {
					t.Fatalf("it holds %d Tasks of %d", len(r.Tasks()), most)
				}
				if id+1 != c.dropped {
					want = append(want, id+1)
				}
			}
			var got []int
			for _, task := range r.Tasks() {
				got = append(got, task.ID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("it holds the Tasks %v, want %v", got, want)
			}
		})
	}
}

// broken is a machine in which each call is a bug.
type broken struct{ machine.Machine }

func (broken) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) { panic("a bug in the machine") }

// A panic in what a Runner runs of itself comes to its guard, by when it does not hold its lock: whoever replaces the
// controller takes it to read its state.
func TestRunnerGuard(t *testing.T) {
	for name, run := range map[string]func(r *Runner){
		"the watch of an update": func(r *Runner) {
			f := &flight{run: 1}
			r.begin(f, Task{ID: 1})
			r.goWatch(f)
		},
		"a refused update's end": func(r *Runner) {
			f := &flight{run: 1, cfg: &Config{}, refusal: &TaskEnd{}}
			r.begin(f, Task{ID: 1})
			r.refuseAfter(f, time.Second, false)
		},
		"a refused update's apply": func(r *Runner) {
			f := &flight{run: 1, cfg: &Config{Phases: &Phases{}}, refusal: &TaskEnd{}}
			r.begin(f, Task{ID: 1})
			r.refuseAfter(f, time.Second, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			caught := make(chan any, 1)
			guard := func(f func()) {
				defer func() { caught <- recover() }()
				f()
			}
			base := clock.NewDriven(time.Unix(0, 0))
			r := New(Controller{Machine: broken{}, Clock: nodeclock.Guarded(base, guard), Tell: shown, Guard: guard}, nil)
			run(r)
			base.Advance(time.Second)
			select {
			case p := <-caught:
				if p == nil {
					t.Error("the guard ran it with no panic")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no panic came to the guard")
			}
			if !r.mu.TryLock() {
				t.Error("the Runner holds its lock past the panic")
			}
		})
	}
}

// cutting is a machine whose one batch cuts the flash of a part, which falls back.
type cutting struct{ machine.Machine }

func (cutting) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) {
	return []machine.Batch{{Events: []machine.Event{{Seq: 1, Change: machine.Change{Gone: true,
		Key: statekey.Slot("bios", "fw", statekey.Applying)}},
		{Seq: 2, Change: machine.Change{Key: statekey.Faulted("bios", statekey.FaultFallback)}}}}}, nil, true
}

// An update that the machine has cut is told as cut before the rest is discarded, though no watcher has seen it, and one that
// the machine knows nothing of is discarded.
func TestRunnerCatchUp(t *testing.T) {
	l := NewLedger()
	cfg := &Config{Ledger: l, Phases: &Phases{}, Rule: func(string, string) FlashRule { return FlashRule{} }}
	r := New(Controller{Machine: cutting{}, Clock: clock.NewDriven(time.Unix(0, 0)), Tell: shown}, cfg)
	flash, verify := r.Begin("push", time.Unix(0, 0)), r.Begin("push", time.Unix(0, 0))
	slots := []slotRun{{component: "bios", firmware: "fw", version: "2", state: slotApplying}}
	r.flying[flash] = &flight{run: flash, cfg: cfg, phase: PhaseApply, slots: slots, seen: map[statekey.Key]machine.Value{
		statekey.Slot("bios", "fw", statekey.Applying): {Text: "2"}}}
	r.flying[verify] = &flight{run: verify, cfg: cfg, phase: PhaseVerify, slots: slices.Clone(slots)}
	r.CatchUp()
	r.Discard()
	got := map[int]Run{}
	for _, run := range l.Report().Runs {
		got[run.ID] = run
	}
	if cut := got[flash]; cut.State != RunInterrupted || cut.Outcome == nil || cut.Outcome.Result != "fallback" {
		t.Errorf("the cut update is told as %+v", cut)
	}
	if other := got[verify]; other.State != RunAbandoned {
		t.Errorf("the other is told as %+v", other)
	}
}

// shown is the time of a controller whose clock is the node's.
func shown(at time.Time) time.Time { return at }

// A request is kept for the Task of its update alone: no longer than until there is one, or the update ends with none.
func TestRequestKeptForItsTask(t *testing.T) {
	r := New(Controller{ID: "bmc", Clock: clock.NewDriven(time.Unix(0, 0)), Tell: shown}, &Config{Ledger: NewLedger()})
	p := PayloadOf("POST", "/push", nil, "")
	for _, refused := range []bool{false, true} {
		run := r.Begin("push", time.Unix(0, 0))
		r.Show(run, p)
		if refused {
			r.End(run, func(*Run) {})
		} else if got := r.FinishedTask(run, false, nil, time.Unix(0, 0)); got.Payload != p {
			t.Errorf("the Task holds %v, want the request", got.Payload)
		}
		if len(r.asked) != 0 {
			t.Errorf("refused %t: %d requests are kept", refused, len(r.asked))
		}
	}
}
