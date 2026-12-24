// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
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

// shown is the time of a controller whose clock is the node's.
func shown(at time.Time) time.Time { return at }
