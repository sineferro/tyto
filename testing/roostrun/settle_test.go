// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
)

// restless is a node that settles and unsettles when the test says, and wakes whoever waits on it each time. It tells
// the test each time it is read.
type restless struct {
	mu      sync.Mutex
	settled bool
	changed chan struct{}
	reads   chan struct{}
}

func newRestless(settled bool) *restless {
	return &restless{settled: settled, changed: make(chan struct{}), reads: make(chan struct{}, 64)}
}

func (r *restless) Settled() (bool, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.reads <- struct{}{}:
	default:
	}
	return r.settled, r.changed
}

func (r *restless) set(settled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = settled
	close(r.changed)
	r.changed = make(chan struct{})
}

// settling runs the wait of by on a node that is s, and gives what it returned once it does.
func settling(ctx context.Context, clk clock.Clock, s settler, by time.Duration) <-chan error {
	done := make(chan error, 1)
	go func() { done <- waitSettled(ctx, clk, s, by) }()
	return done
}

// returned requires the wait to have returned nil, in the time of a test, which no clock of the test's moves.
func returned(t *testing.T, done <-chan error, why string) {
	t.Helper()
	failsafe := time.NewTimer(5 * time.Second)
	defer failsafe.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the wait returned %v %s, want nil", err, why)
		}
	case <-failsafe.C:
		t.Fatalf("the wait had not returned %s", why)
	}
}

// reread requires the wait to read the node again, as it does after a change that does not end it, and not to return.
func reread(t *testing.T, r *restless, done <-chan error, why string) {
	t.Helper()
	failsafe := time.NewTimer(5 * time.Second)
	defer failsafe.Stop()
	select {
	case <-r.reads:
	case err := <-done:
		t.Fatalf("the wait returned (%v) %s", err, why)
	case <-failsafe.C:
		t.Fatalf("the wait did not read the node again %s", why)
	}
}

// stillWaiting requires the wait to still be waiting.
func stillWaiting(t *testing.T, done <-chan error, why string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the wait returned (%v) %s", err, why)
	default:
	}
}

// waitsForRest is the wait of a wait's advance on a node with a VM: for the machine to come to rest, for no longer than the
// step.
func waitsForRest(t *testing.T) {
	const by = 10 * time.Second
	start := time.Unix(1000, 0)
	t.Run("it returns when the machine settles, and not before, whatever time has passed", func(t *testing.T) {
		clk, node := clock.NewDriven(start), newRestless(false)
		done := settling(t.Context(), clk, node, by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		stillWaiting(t, done, "with the machine unsettled and no time passed")
		clk.Advance(by / 2)
		stillWaiting(t, done, "with the machine unsettled, half the step passed")
		if n := clk.Waiters(); n != 1 {
			t.Errorf("%d timers pending half way through the step, want the step's own", n)
		}
		node.set(true)
		returned(t, done, "once the machine settled")
		if got := clk.Now(); !got.Equal(start.Add(by / 2)) {
			t.Errorf("the clock reads %v, want it untouched by the wait", got)
		}
		if n := clk.Waiters(); n != 0 {
			t.Errorf("%d timers left armed, want the step's stopped", n)
		}
	})
	t.Run("a settled machine is waited on until it changes, whichever way, and not after the step", func(t *testing.T) {
		clk, node := clock.NewDriven(start), newRestless(true)
		done := settling(t.Context(), clk, node, by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		stillWaiting(t, done, "with the machine at rest and nothing changed")
		clk.Advance(by / 2)
		stillWaiting(t, done, "with the machine at rest, half the step passed")
		node.set(true)
		returned(t, done, "at a change of a machine that was at rest")
		if n := clk.Waiters(); n != 0 {
			t.Errorf("%d timers left armed, want the step's stopped", n)
		}
		unsettled := newRestless(true)
		left := settling(t.Context(), clk, unsettled, by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		unsettled.set(false)
		returned(t, left, "at a change that left a machine at rest unsettled")
		ended := settling(t.Context(), clk, newRestless(true), by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		clk.Advance(by)
		returned(t, ended, "at the step's length, the machine at rest all along")
	})
	t.Run("a machine that changes but does not settle is waited on until it does, or the step is over", func(t *testing.T) {
		clk, node := clock.NewDriven(start), newRestless(false)
		done := settling(t.Context(), clk, node, by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		<-node.reads
		node.set(false)
		reread(t, node, done, "at a change that left the machine unsettled")
		node.set(false)
		reread(t, node, done, "at a second change that left it unsettled")
		node.set(true)
		returned(t, done, "at the change that settled it")
	})
	t.Run("it returns at the step's length when the machine never settles, and not a moment before", func(t *testing.T) {
		clk, node := clock.NewDriven(start), newRestless(false)
		done := settling(t.Context(), clk, node, by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		clk.Advance(by - time.Nanosecond)
		stillWaiting(t, done, "a nanosecond short of the step")
		// A wait that gave up early has stopped or spent its timer, which a read of done may not show in time.
		if n := clk.Waiters(); n != 1 {
			t.Errorf("%d timers pending a nanosecond short of the step, want the step's own", n)
		}
		clk.Advance(time.Nanosecond)
		returned(t, done, "at the step's length")
		if n := clk.Waiters(); n != 0 {
			t.Errorf("%d timers left armed", n)
		}
	})
	t.Run("a step of no length returns at once, settled or not", func(t *testing.T) {
		clk := clock.NewDriven(start)
		returned(t, settling(t.Context(), clk, newRestless(false), 0), "of a step of no length")
	})
	t.Run("the end of the run's context ends the wait, with its error", func(t *testing.T) {
		clk := clock.NewDriven(start)
		ctx, cancel := context.WithCancel(t.Context())
		done := settling(ctx, clk, newRestless(false), by)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		cancel()
		failsafe := time.NewTimer(5 * time.Second)
		defer failsafe.Stop()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("the wait returned %v, want the context's error", err)
			}
		case <-failsafe.C:
			t.Fatal("the wait outlived its context")
		}
	})
}
