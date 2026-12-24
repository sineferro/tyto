// SPDX-License-Identifier: BSD-3-Clause

package clock

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Clock is the only source of time for every component, so tests can drive it. A Clock is safe for concurrent use.
// Timers are one-shot and cannot be reset, and a duration of zero or less is already due. To read a clock shifted, use
// Shifted: a wrapper that overrides Now alone arms the instant forms in the wrong reading.
type Clock interface {
	Now() time.Time
	// After is the channel of a NewTimer that nothing can stop.
	After(d time.Duration) <-chan time.Time
	NewTimer(d time.Duration) Timer
	// AfterFunc runs f once d has passed, on a goroutine of the clock's choosing. Its Timer's C is nil, as with
	// time.AfterFunc.
	AfterFunc(d time.Duration, f func()) Timer
	// NewTimerAt and AfterFuncAt arm at an instant, comparing it with the clock's time as they arm, so that an advance made
	// since the caller read the time does not put the timer off. A timer at an instant already reached is due at once.
	NewTimerAt(at time.Time) Timer
	// AfterFuncAt never runs f inside the call, even at an instant already reached, as the caller may hold what f takes:
	// there f runs on a goroutine of its own.
	AfterFuncAt(at time.Time, f func()) Timer
}

// Timer is a stoppable one-shot timer from a Clock. Its channel holds one value, so a fire never blocks the clock.
type Timer interface {
	C() <-chan time.Time
	// Stop reports whether it stopped the timer before it fired. A timer that has fired, or been stopped, reports false.
	Stop() bool
}

// Wait waits until d has passed on c, or until ctx ends, whose error it then gives.
func Wait(ctx context.Context, c Clock, d time.Duration) error {
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Real returns the wall clock.
func Real() Clock { return realClock{} }

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (realClock) NewTimer(d time.Duration) Timer         { return realTimer{time.NewTimer(d)} }

func (realClock) AfterFunc(d time.Duration, f func()) Timer {
	return realTimer{time.AfterFunc(d, f)}
}

func (realClock) NewTimerAt(at time.Time) Timer { return realTimer{time.NewTimer(time.Until(at))} }

func (realClock) AfterFuncAt(at time.Time, f func()) Timer {
	return realTimer{time.AfterFunc(time.Until(at), f)}
}

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time { return r.t.C }
func (r realTimer) Stop() bool          { return r.t.Stop() }

var _ Clock = (*Driven)(nil)

// Driven moves only when Advance is called, so time never passes while a test waits. It is safe for concurrent use. A
// timer fires with its own due time on its channel, which is buffered. A timer of zero or less duration is due at
// once: its channel holds the time already, and an AfterFunc runs f before AfterFunc returns.
type Driven struct {
	mu      sync.Mutex
	now     time.Time
	pending []*drivenTimer
	armed   chan struct{} // closed and replaced when a timer is armed; BlockUntil waits on it
}

type drivenTimer struct {
	d   *Driven
	due time.Time
	ch  chan time.Time
	fn  func() // set for AfterFunc timers, which have no channel
}

// NewDriven returns a driven clock reading epoch.
func NewDriven(epoch time.Time) *Driven {
	return &Driven{now: epoch, armed: make(chan struct{})}
}

// Now is the time the clock was last advanced to, or the epoch.
func (d *Driven) Now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

// After is NewTimer(dt).C().
func (d *Driven) After(dt time.Duration) <-chan time.Time { return d.NewTimer(dt).C() }

// NewTimer arms a timer that fires when an Advance reaches dt from Now. It counts as a waiter until it fires or stops.
func (d *Driven) NewTimer(dt time.Duration) Timer { return d.newTimer(in(dt)) }

// NewTimerAt arms a timer that fires when an Advance reaches at, at once where Now reads that or later.
func (d *Driven) NewTimerAt(at time.Time) Timer { return d.newTimer(on(at)) }

func (d *Driven) newTimer(due func(now time.Time) time.Time) Timer {
	t := &drivenTimer{d: d, ch: make(chan time.Time, 1)}
	d.arm(t, due)
	return t
}

// AfterFunc runs f inside the Advance that reaches its due time, on the goroutine that called Advance and after the
// clock's lock is released, so f may use the clock and its effect is complete when Advance returns.
func (d *Driven) AfterFunc(dt time.Duration, f func()) Timer {
	t := &drivenTimer{d: d, fn: f}
	if !d.arm(t, in(dt)) {
		f()
	}
	return t
}

// AfterFuncAt runs f inside the Advance that reaches at, as AfterFunc does, and on a goroutine of its own where Now
// already reads at or later.
func (d *Driven) AfterFuncAt(at time.Time, f func()) Timer {
	t := &drivenTimer{d: d, fn: f}
	if !d.arm(t, on(at)) {
		go f()
	}
	return t
}

// in and on give when a timer is due, of the time as it is armed.
func in(dt time.Duration) func(time.Time) time.Time {
	return func(now time.Time) time.Time { return now.Add(dt) }
}

func on(at time.Time) func(time.Time) time.Time { return func(time.Time) time.Time { return at } }

// arm holds t until it is due, and says whether it does: one due already has its channel, if any, filled instead.
func (d *Driven) arm(t *drivenTimer, due func(now time.Time) time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t.due = due(d.now); !t.due.After(d.now) {
		if t.ch != nil {
			t.ch <- d.now
		}
		return false
	}
	d.pending = append(d.pending, t)
	close(d.armed)
	d.armed = make(chan struct{})
	return true
}

func (t *drivenTimer) C() <-chan time.Time { return t.ch }

func (t *drivenTimer) Stop() bool {
	t.d.mu.Lock()
	defer t.d.mu.Unlock()
	i := slices.Index(t.d.pending, t)
	if i < 0 {
		return false
	}
	t.d.pending = slices.Delete(t.d.pending, i, i+1)
	return true
}

// Advance moves to Now()+dt, stopping at each due time it reaches on the way: there Now reads that time, and every timer
// due then fires, the AfterFunc functions in the order they were armed. A timer a function arms that falls due by
// Now()+dt fires in turn, inside the same Advance; it never blocks on a reader. A negative dt panics.
func (d *Driven) Advance(dt time.Duration) {
	if dt < 0 {
		panic("clock: Advance with a negative duration")
	}
	d.mu.Lock()
	target := d.now.Add(dt)
	for {
		next := -1
		for i, t := range d.pending {
			if !t.due.After(target) && (next < 0 || t.due.Before(d.pending[next].due)) {
				next = i
			}
		}
		if next < 0 {
			break
		}
		d.now = later(d.now, d.pending[next].due)
		var calls []*drivenTimer
		d.pending = slices.DeleteFunc(d.pending, func(t *drivenTimer) bool {
			due := !t.due.After(d.now)
			switch {
			case !due:
			case t.fn != nil:
				calls = append(calls, t)
			default:
				t.ch <- t.due
			}
			return due
		})
		d.mu.Unlock()
		for _, t := range calls {
			t.fn()
		}
		d.mu.Lock()
	}
	d.now = later(d.now, target)
	d.mu.Unlock()
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Waiters is the number of timers created and neither fired nor stopped, whichever component armed them.
func (d *Driven) Waiters() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending)
}

// BlockUntil returns once at least n timers are pending, so a test advances only after the code under test has armed
// its timer; n counts every pending timer on the clock, whoever armed it, and a Scaled on this clock holds one for each
// of its pending timers. It returns an error after timeout of wall time, which a test treats as the code never reaching its wait.
func (d *Driven) BlockUntil(n int, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		d.mu.Lock()
		have, armed := len(d.pending), d.armed
		d.mu.Unlock()
		if have >= n {
			return nil
		}
		select {
		case <-armed:
		case <-deadline.C:
			return errors.New("clock: timed out waiting for pending timers")
		}
	}
}
