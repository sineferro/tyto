// SPDX-License-Identifier: BSD-3-Clause

// Package clocktest holds what tests of clocks share: the checks that every clock that can be advanced must pass, and a
// clock read a fixed duration ahead of or behind another.
package clocktest

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
)

// Epoch is what the clocks under test read at first.
var Epoch = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

const failsafe = 2 * time.Second

// Fired is what a timer's channel holds, and whether it holds anything.
func Fired(c <-chan time.Time) (time.Time, bool) {
	select {
	case t := <-c:
		return t, true
	default:
		return time.Time{}, false
	}
}

// Within fails the test instead of hanging it when f blocks.
func Within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatalf("%s blocked", what)
	}
}

// Advance advances d by dt, and fails the test where that blocks.
func Advance(t *testing.T, d *clock.Driven, dt time.Duration) {
	t.Helper()
	Within(t, "Advance", func() { d.Advance(dt) })
}

// Steps checks that an advance of the clock made stops at each due time it reaches: a timer's function reads its
// own due time and may arm another, which fires in the same advance where it falls due within it, and not where it
// falls past it.
func Steps(t *testing.T, made func() (clock.Clock, func(time.Duration))) {
	t.Helper()
	type seen struct {
		name string
		at   time.Duration
	}
	t.Run("timers fire in due order, each reading its own due time, and the advance ends at its target", func(t *testing.T) {
		c, adv := made()
		var got []seen
		for _, name := range []string{"late", "early"} {
			dt := map[string]time.Duration{"early": time.Second, "late": 2 * time.Second}[name]
			c.AfterFunc(dt, func() { got = append(got, seen{name, c.Now().Sub(Epoch)}) })
		}
		adv(3 * time.Second)
		if want := []seen{{"early", time.Second}, {"late", 2 * time.Second}}; !slices.Equal(got, want) {
			t.Errorf("fired %v, want %v", got, want)
		}
		if now := c.Now(); !now.Equal(Epoch.Add(3 * time.Second)) {
			t.Errorf("Now() = %v after the advance, want its target", now.Sub(Epoch))
		}
	})
	t.Run("a timer a function arms within the advance fires in it, at its own due time", func(t *testing.T) {
		c, adv := made()
		var at time.Duration
		var next <-chan time.Time
		c.AfterFunc(time.Second, func() {
			next = c.After(time.Second)
			c.AfterFunc(time.Second, func() { at = c.Now().Sub(Epoch) })
		})
		adv(3 * time.Second)
		if v, ok := Fired(next); !ok || !v.Equal(Epoch.Add(2*time.Second)) || at != 2*time.Second {
			t.Errorf("the timers armed at 1s fired %v carrying %v and ran at %v, want both at 2s", ok, v.Sub(Epoch), at)
		}
	})
	t.Run("a timer a function arms past the advance waits for the next", func(t *testing.T) {
		c, adv := made()
		var at time.Duration
		c.AfterFunc(time.Second, func() { c.AfterFunc(5*time.Second, func() { at = c.Now().Sub(Epoch) }) })
		adv(3 * time.Second)
		if at != 0 {
			t.Fatalf("a timer due at 6s ran at %v in an advance to 3s", at)
		}
		adv(3 * time.Second)
		if at != 6*time.Second {
			t.Errorf("the timer due at 6s ran at %v", at)
		}
	})
}

// ArmsAt checks the timers armed at an instant: made gives a clock reading epoch and the advance that drives it.
func ArmsAt(t *testing.T, made func() (clock.Clock, func(time.Duration))) {
	t.Helper()
	t.Run("a timer armed at an instant is due there, however late it is armed", func(t *testing.T) {
		c, adv := made()
		adv(time.Second)
		tm := c.NewTimerAt(Epoch.Add(3 * time.Second))
		var ran []time.Duration
		c.AfterFuncAt(Epoch.Add(3*time.Second), func() { ran = append(ran, c.Now().Sub(Epoch)) })
		adv(2*time.Second - 1)
		if _, ok := Fired(tm.C()); ok || len(ran) != 0 {
			t.Fatalf("armed for 3s, fired %v and ran %v before it", ok, ran)
		}
		adv(1)
		if v, ok := Fired(tm.C()); !ok || !v.Equal(Epoch.Add(3*time.Second)) {
			t.Errorf("at 3s: fired %v carrying %v", ok, v.Sub(Epoch))
		}
		if want := []time.Duration{3 * time.Second}; !slices.Equal(ran, want) {
			t.Errorf("the function ran at %v, want %v", ran, want)
		}
	})
	t.Run("at an instant already reached a timer is due at once, and a function runs outside the call", func(t *testing.T) {
		c, adv := made()
		adv(time.Second)
		for _, at := range []time.Time{c.Now(), Epoch} {
			tm := c.NewTimerAt(at)
			if _, ok := Fired(tm.C()); !ok || tm.Stop() {
				t.Errorf("a timer at %v, armed at 1s, is not due at once", at.Sub(Epoch))
			}
			held, ran := make(chan struct{}), make(chan struct{})
			Within(t, "AfterFuncAt", func() { c.AfterFuncAt(at, func() { <-held; close(ran) }) })
			close(held)
			Within(t, "the function", func() { <-ran })
		}
	})
}
