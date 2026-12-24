// SPDX-License-Identifier: BSD-3-Clause

package clock

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var epoch = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

const failsafe = 2 * time.Second

func fired(c <-chan time.Time) (time.Time, bool) {
	select {
	case t := <-c:
		return t, true
	default:
		return time.Time{}, false
	}
}

// within fails the test instead of hanging it when f blocks.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatalf("%s blocked", what)
	}
}

func advance(t *testing.T, d *Driven, dt time.Duration) {
	t.Helper()
	within(t, "Advance", func() { d.Advance(dt) })
}

func blockUntil(t *testing.T, d *Driven, n int, timeout time.Duration) (err error) {
	t.Helper()
	within(t, "BlockUntil", func() { err = d.BlockUntil(n, timeout) })
	return err
}

// stepsThrough checks that an advance of the clock made stops at each due time it reaches: a timer's function reads its
// own due time and may arm another, which fires in the same advance where it falls due within it, and not where it
// falls past it.
func stepsThrough(t *testing.T, made func() (Clock, func(time.Duration))) {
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
			c.AfterFunc(dt, func() { got = append(got, seen{name, c.Now().Sub(epoch)}) })
		}
		adv(3 * time.Second)
		if want := []seen{{"early", time.Second}, {"late", 2 * time.Second}}; !slices.Equal(got, want) {
			t.Errorf("fired %v, want %v", got, want)
		}
		if now := c.Now(); !now.Equal(epoch.Add(3 * time.Second)) {
			t.Errorf("Now() = %v after the advance, want its target", now.Sub(epoch))
		}
	})
	t.Run("a timer a function arms within the advance fires in it, at its own due time", func(t *testing.T) {
		c, adv := made()
		var at time.Duration
		var next <-chan time.Time
		c.AfterFunc(time.Second, func() {
			next = c.After(time.Second)
			c.AfterFunc(time.Second, func() { at = c.Now().Sub(epoch) })
		})
		adv(3 * time.Second)
		if v, ok := fired(next); !ok || !v.Equal(epoch.Add(2*time.Second)) || at != 2*time.Second {
			t.Errorf("the timers armed at 1s fired %v carrying %v and ran at %v, want both at 2s", ok, v.Sub(epoch), at)
		}
	})
	t.Run("a timer a function arms past the advance waits for the next", func(t *testing.T) {
		c, adv := made()
		var at time.Duration
		c.AfterFunc(time.Second, func() { c.AfterFunc(5*time.Second, func() { at = c.Now().Sub(epoch) }) })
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

func TestDriven(t *testing.T) {
	armsAt(t, func() (Clock, func(time.Duration)) {
		d := NewDriven(epoch)
		return d, d.Advance
	})
	t.Run("Now starts at the epoch and moves exactly by Advance", func(t *testing.T) {
		d := NewDriven(epoch)
		if got := d.Now(); !got.Equal(epoch) {
			t.Fatalf("Now() = %v, want %v", got, epoch)
		}
		advance(t, d, 90*time.Second)
		advance(t, d, 1500*time.Millisecond)
		if got, want := d.Now(), epoch.Add(91500*time.Millisecond); !got.Equal(want) {
			t.Fatalf("Now() = %v, want %v", got, want)
		}
	})

	t.Run("a timer is due relative to Now when it is created", func(t *testing.T) {
		d := NewDriven(epoch)
		advance(t, d, 10*time.Second)
		c := d.After(5 * time.Second)
		advance(t, d, 4*time.Second)
		if _, ok := fired(c); ok {
			t.Fatal("After(5s) created at +10s fired at +14s")
		}
		advance(t, d, time.Second)
		if got, ok := fired(c); !ok || !got.Equal(epoch.Add(15*time.Second)) {
			t.Fatalf("at +15s: fired %v with %v, want true with +15s", ok, got)
		}
	})

	t.Run("a zero or negative duration fires at once and never waits", func(t *testing.T) {
		d := NewDriven(epoch)
		for _, dt := range []time.Duration{0, -time.Second} {
			if got, ok := fired(d.After(dt)); !ok || !got.Equal(epoch) {
				t.Fatalf("After(%v): fired %v with %v, want true with the epoch", dt, ok, got)
			}
		}
		if n := d.Waiters(); n != 0 {
			t.Fatalf("Waiters() = %d, want 0", n)
		}
	})

	t.Run("timers due in one Advance each fire with their own due time", func(t *testing.T) {
		d := NewDriven(epoch)
		late := d.NewTimer(20 * time.Second)
		early := d.NewTimer(10 * time.Second)
		advance(t, d, 25*time.Second)
		te, ok1 := fired(early.C())
		tl, ok2 := fired(late.C())
		if !ok1 || !ok2 || !te.Equal(epoch.Add(10*time.Second)) || !tl.Equal(epoch.Add(20*time.Second)) {
			t.Fatalf("early %v %v, late %v %v; want both, at +10s and +20s", ok1, te, ok2, tl)
		}
	})

	t.Run("a due timer fires though a later one was armed first", func(t *testing.T) {
		d := NewDriven(epoch)
		late := d.NewTimer(20 * time.Second)
		early := d.NewTimer(10 * time.Second)
		advance(t, d, 15*time.Second)
		if _, ok := fired(early.C()); !ok {
			t.Fatal("timer due at +10s did not fire at +15s")
		}
		if _, ok := fired(late.C()); ok {
			t.Fatal("timer due at +20s fired at +15s")
		}
	})

	t.Run("Advance(0) fires what is due now and nothing else", func(t *testing.T) {
		d := NewDriven(epoch)
		later := d.After(time.Nanosecond)
		advance(t, d, 0)
		if _, ok := fired(later); ok || !d.Now().Equal(epoch) {
			t.Fatalf("Advance(0) fired a future timer or moved Now to %v", d.Now())
		}
	})

	t.Run("a negative Advance panics", func(t *testing.T) {
		d := NewDriven(epoch)
		defer func() {
			if recover() == nil {
				t.Fatal("Advance(-1s) did not panic")
			}
			if !d.Now().Equal(epoch) {
				t.Fatalf("Now() = %v after the refused Advance, want the epoch", d.Now())
			}
		}()
		d.Advance(-time.Second)
	})

	t.Run("a timer fires once", func(t *testing.T) {
		d := NewDriven(epoch)
		c := d.After(time.Second)
		advance(t, d, time.Second)
		if _, ok := fired(c); !ok {
			t.Fatal("did not fire")
		}
		advance(t, d, time.Hour)
		if _, ok := fired(c); ok {
			t.Fatal("fired a second time")
		}
	})

	t.Run("Stop prevents a pending timer and reports a fired one", func(t *testing.T) {
		d := NewDriven(epoch)
		pending := d.NewTimer(5 * time.Second)
		if !pending.Stop() {
			t.Fatal("Stop() on a pending timer = false")
		}
		done := d.NewTimer(time.Second)
		advance(t, d, time.Minute)
		if _, ok := fired(pending.C()); ok {
			t.Fatal("stopped timer fired")
		}
		if done.Stop() {
			t.Fatal("Stop() on a fired timer = true")
		}
	})

	t.Run("Waiters counts armed timers only", func(t *testing.T) {
		d := NewDriven(epoch)
		d.After(time.Second)
		stopped := d.NewTimer(time.Minute)
		d.NewTimer(time.Hour)
		if got := d.Waiters(); got != 3 {
			t.Fatalf("Waiters() = %d after three timers, want 3", got)
		}
		stopped.Stop()
		advance(t, d, time.Second)
		if got := d.Waiters(); got != 1 {
			t.Fatalf("Waiters() = %d after one stop and one fire, want 1", got)
		}
	})

	t.Run("BlockUntil returns promptly once the timer is armed", func(t *testing.T) {
		d := NewDriven(epoch)
		arm := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(arm) }) }
		t.Cleanup(release)
		go func() {
			<-arm
			d.After(time.Second)
		}()
		returned := make(chan error, 1)
		// A minute's timeout, so an implementation that only wakes at its timeout misses failsafe.
		go func() { returned <- d.BlockUntil(1, time.Minute) }()
		select {
		case err := <-returned:
			t.Fatalf("BlockUntil(1) returned (%v) before any timer was armed", err)
		case <-time.After(50 * time.Millisecond): // a slow runner can only hide a bug here, never fail a correct clock
		}
		release()
		select {
		case err := <-returned:
			if err != nil {
				t.Fatalf("BlockUntil(1) = %v after a timer was armed", err)
			}
		case <-time.After(failsafe):
			t.Fatal("BlockUntil(1) did not return promptly after a timer was armed")
		}
	})

	t.Run("BlockUntil times out short of n pending timers", func(t *testing.T) {
		d := NewDriven(epoch)
		d.After(time.Second)
		d.NewTimer(time.Second).Stop()
		if err := blockUntil(t, d, 1, failsafe); err != nil {
			t.Fatalf("BlockUntil(1) with one pending = %v", err)
		}
		if err := blockUntil(t, d, 2, 100*time.Millisecond); err == nil {
			t.Fatal("BlockUntil(2) with one pending (one stopped) = nil")
		}
		d.After(time.Second)
		if err := blockUntil(t, d, 1, failsafe); err != nil {
			t.Fatalf("BlockUntil(1) with two pending = %v; it waits for at least n", err)
		}
		advance(t, d, time.Second)
		if err := blockUntil(t, d, 1, 100*time.Millisecond); err == nil {
			t.Fatal("BlockUntil(1) with every timer fired = nil")
		}
	})

	t.Run("AfterFunc runs its function inside the Advance that reaches it", func(t *testing.T) {
		d := NewDriven(epoch)
		var ran []string
		d.AfterFunc(20*time.Second, func() { ran = append(ran, "late") })
		d.AfterFunc(10*time.Second, func() { ran = append(ran, "early") })
		if d.Waiters() != 2 {
			t.Fatalf("Waiters() = %d, want 2", d.Waiters())
		}
		advance(t, d, 9*time.Second)
		if len(ran) != 0 {
			t.Fatalf("ran %v before either was due", ran)
		}
		advance(t, d, 15*time.Second)
		if strings.Join(ran, ",") != "early,late" {
			t.Fatalf("ran %v, want early,late by the time Advance returned", ran)
		}
	})

	t.Run("an Advance stops at each due time on its way", func(t *testing.T) {
		stepsThrough(t, func() (Clock, func(time.Duration)) {
			d := NewDriven(epoch)
			return d, func(dt time.Duration) { advance(t, d, dt) }
		})
	})

	t.Run("an AfterFunc due now runs at once and leaves nothing pending", func(t *testing.T) {
		d := NewDriven(epoch)
		for _, dt := range []time.Duration{0, -time.Second} {
			ran := false
			d.AfterFunc(dt, func() { ran = true })
			if !ran || d.Waiters() != 0 {
				t.Fatalf("AfterFunc(%v): ran = %v, Waiters() = %d", dt, ran, d.Waiters())
			}
		}
	})

	t.Run("AfterFuncs due together run in the order they were armed", func(t *testing.T) {
		d := NewDriven(epoch)
		var ran []string
		for _, name := range []string{"first", "second", "third"} {
			d.AfterFunc(time.Second, func() { ran = append(ran, name) })
		}
		advance(t, d, time.Second)
		if strings.Join(ran, ",") != "first,second,third" {
			t.Fatalf("ran %v", ran)
		}
	})

	t.Run("arming an AfterFunc wakes BlockUntil", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := NewDriven(epoch)
			returned := make(chan error, 1)
			go func() { returned <- d.BlockUntil(1, time.Minute) }()
			synctest.Wait() // BlockUntil is now parked on its wake-up, not on its timeout
			d.AfterFunc(time.Second, func() {})
			select {
			case err := <-returned:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(failsafe):
				t.Fatal("BlockUntil did not return when an AfterFunc was armed")
			}
		})
	})

	t.Run("a stopped AfterFunc never runs", func(t *testing.T) {
		d := NewDriven(epoch)
		ran := false
		tm := d.AfterFunc(time.Second, func() { ran = true })
		if tm.C() != nil {
			t.Fatal("an AfterFunc timer has a channel, want nil as with time.AfterFunc")
		}
		if !tm.Stop() {
			t.Fatal("Stop() on a pending AfterFunc = false")
		}
		advance(t, d, time.Hour)
		if ran || d.Waiters() != 0 {
			t.Fatalf("ran = %v, Waiters() = %d after Stop", ran, d.Waiters())
		}
		done := d.AfterFunc(time.Second, func() {})
		advance(t, d, time.Second)
		if done.Stop() {
			t.Fatal("Stop() after the function ran = true")
		}
	})

	t.Run("safe for concurrent use", func(t *testing.T) {
		// Only the race detector sees what this checks, so make race names this package.
		d := NewDriven(epoch)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for j := range 50 {
					_ = d.Now()
					d.After(time.Duration(j) * time.Millisecond)
					d.NewTimer(time.Hour).Stop()
					_ = d.Waiters()
				}
			})
		}
		for range 50 {
			advance(t, d, time.Millisecond)
		}
		within(t, "the arming goroutines", wg.Wait)
		if got, want := d.Now(), epoch.Add(50*time.Millisecond); !got.Equal(want) {
			t.Fatalf("Now() = %v, want %v", got, want)
		}
	})
}

// armsAt checks the timers armed at an instant: made gives a clock reading epoch and the advance that drives it.
func armsAt(t *testing.T, made func() (Clock, func(time.Duration))) {
	t.Helper()
	t.Run("a timer armed at an instant is due there, however late it is armed", func(t *testing.T) {
		c, adv := made()
		adv(time.Second)
		tm := c.NewTimerAt(epoch.Add(3 * time.Second))
		var ran []time.Duration
		c.AfterFuncAt(epoch.Add(3*time.Second), func() { ran = append(ran, c.Now().Sub(epoch)) })
		adv(2*time.Second - 1)
		if _, ok := fired(tm.C()); ok || len(ran) != 0 {
			t.Fatalf("armed for 3s, fired %v and ran %v before it", ok, ran)
		}
		adv(1)
		if v, ok := fired(tm.C()); !ok || !v.Equal(epoch.Add(3*time.Second)) {
			t.Errorf("at 3s: fired %v carrying %v", ok, v.Sub(epoch))
		}
		if want := []time.Duration{3 * time.Second}; !slices.Equal(ran, want) {
			t.Errorf("the function ran at %v, want %v", ran, want)
		}
	})
	t.Run("at an instant already reached a timer is due at once, and a function runs outside the call", func(t *testing.T) {
		c, adv := made()
		adv(time.Second)
		for _, at := range []time.Time{c.Now(), epoch} {
			tm := c.NewTimerAt(at)
			if _, ok := fired(tm.C()); !ok || tm.Stop() {
				t.Errorf("a timer at %v, armed at 1s, is not due at once", at.Sub(epoch))
			}
			held, ran := make(chan struct{}), make(chan struct{})
			within(t, "AfterFuncAt", func() { c.AfterFuncAt(at, func() { <-held; close(ran) }) })
			close(held)
			within(t, "the function", func() { <-ran })
		}
	})
}

func TestRealAfterFunc(t *testing.T) {
	ran := make(chan struct{})
	Real().AfterFunc(time.Millisecond, func() { close(ran) })
	select {
	case <-ran:
	case <-time.After(failsafe):
		t.Fatal("the function never ran")
	}

	stopped := make(chan struct{})
	if !Real().AfterFunc(time.Hour, func() { close(stopped) }).Stop() {
		t.Fatal("Stop() before the function ran = false")
	}
}

func TestRealAt(t *testing.T) {
	c := Real()
	for _, past := range []time.Time{c.Now(), c.Now().Add(-time.Hour)} {
		ran := make(chan struct{})
		c.AfterFuncAt(past, func() { close(ran) })
		within(t, "the function", func() { <-ran })
		within(t, "the timer", func() { <-c.NewTimerAt(past).C() })
	}
	later := c.Now().Add(time.Hour)
	if tm, fn := c.NewTimerAt(later), c.AfterFuncAt(later, func() {}); !tm.Stop() || !fn.Stop() {
		t.Error("a timer an hour ahead was due already")
	}
}

func TestWait(t *testing.T) {
	c := NewDriven(epoch)
	ctx, cancel := context.WithCancel(t.Context())
	got := make(chan error)
	wait := func() {
		go func() { got <- Wait(ctx, c, time.Second) }()
		if err := c.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
	}
	wait()
	c.Advance(time.Second)
	if err := <-got; err != nil {
		t.Errorf("a wait that passed: %v", err)
	}
	wait()
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) || c.Waiters() != 0 {
		t.Errorf("a wait cut short: %v, with %d timers left", err, c.Waiters())
	}
}
