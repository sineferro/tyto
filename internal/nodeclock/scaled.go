// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"errors"
	"math"
	"sync"
	"time"

	"github.com/sineferro/roost/clock"
)

var _ clock.Clock = (*Scaled)(nil)

// Scaled is a node's clock: its base clock run at a scale, plus every step the operator advanced it by. Its timers
// fire on node time; a timer whose due time an Advance reaches fires before that Advance returns, in due order on the
// goroutine that called it, and one the base time reaches fires when the base clock wakes it. Timers that one Advance
// or SetScale finds due together fire in the order they were armed; those the base clock wakes fire one at a time as it
// wakes them, and a function already due as it is armed runs on a goroutine of its own, unordered against
// anything. Each pending timer holds a timer of the base clock, which a Driven base counts as a waiter. A Scaled is
// safe for concurrent use; a timer's function may use the Scaled.
type Scaled struct {
	base clock.Clock

	mu       sync.Mutex
	scale    float64
	from     time.Time // node time when the scale was last set or the clock last advanced
	baseFrom time.Time // base time then
	pending  map[*scaledTimer]struct{}
	armed    uint64 // timers armed so far, which orders those due together
}

type scaledTimer struct {
	n    *Scaled
	due  time.Time
	ch   chan time.Time
	fn   func()
	seq  uint64      // its place in the order timers were armed
	wait clock.Timer // the base timer that wakes it to look again
}

// NewScaled returns a node clock reading base's time in UTC, at scale 1, with no step added.
func NewScaled(base clock.Clock) *Scaled {
	now := base.Now().UTC()
	return &Scaled{base: base, scale: 1, from: now, baseFrom: now, pending: map[*scaledTimer]struct{}{}}
}

// The scales a node clock accepts, beside 0, at which it stands.
const (
	minScale = 1e-3
	maxScale = 1e3
)

// Last is the last a node clock may be advanced to: the last second a timestamp's four-digit year can write.
var Last = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

var (
	errScale   = errors.New("clock: a scale out of range")
	errAdvance = errors.New("clock: an advance that is not a forward step within year 9999")
)

// scaled is base duration d as node time at scale s, held within a Duration.
func scaled(d time.Duration, s float64) time.Duration {
	return saturated(float64(d) * s)
}

func saturated(f float64) time.Duration {
	if f >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(f)
}

// now requires n.mu held.
func (n *Scaled) now() time.Time { return n.at(n.base.Now()) }

// at is node time when the base reads b. It requires n.mu held.
func (n *Scaled) at(b time.Time) time.Time { return n.from.Add(scaled(b.Sub(n.baseFrom), n.scale)) }

// anchor restarts node time's count at the base's present reading. It requires n.mu held.
func (n *Scaled) anchor() {
	b := n.base.Now()
	n.from, n.baseFrom = n.at(b), b
}

// Now is the base clock's time at the scale, plus the steps advanced.
func (n *Scaled) Now() time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.now()
}

// Scale is how many node seconds pass per base second.
func (n *Scaled) Scale() float64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.scale
}

// SetScale sets how many node seconds pass per base second from now on, leaving the time it reads as it is. At 0 node
// time stands, and only an Advance moves it. It returns an error, and changes nothing, for any other scale that is not
// from 0.001 to 1000, which a NaN is not.
func (n *Scaled) SetScale(f float64) error {
	if f != 0 && !(f >= minScale && f <= maxScale) {
		return errScale
	}
	if f == 0 {
		f = 0 // a negative zero would wait on the base for -Inf, which re-arms every nanosecond
	}
	n.mu.Lock()
	n.anchor()
	n.scale = f
	due := n.rearm()
	n.mu.Unlock()
	fire(due)
	return nil
}

// Advance steps node time forward by d, stopping at each due time it reaches on the way: there node time reads that
// time, and every timer due then fires, in the order they were armed, on the goroutine that called it. A timer a
// function arms that falls due within the step fires in turn, inside the same Advance, and so does one the base clock
// brought due while the step ran. It returns an error, and changes nothing, for a d
// of zero or less, or a step that would take node time past the last second of the year 9999.
func (n *Scaled) Advance(d time.Duration) error {
	if d <= 0 {
		return errAdvance
	}
	n.mu.Lock()
	n.anchor()
	target := n.from.Add(d)
	if !target.After(n.from) || target.After(Last) {
		n.mu.Unlock()
		return errAdvance
	}
	for {
		var next *scaledTimer
		for t := range n.pending {
			if !t.due.After(target) && (next == nil || t.due.Before(next.due)) {
				next = t
			}
		}
		if next == nil {
			break
		}
		n.anchor()
		if next.due.After(n.from) {
			n.from = next.due
		}
		var due []*scaledTimer
		now := n.now()
		for t := range n.pending {
			if !t.due.After(now) {
				t.wait.Stop()
				delete(n.pending, t)
				due = append(due, t)
			}
		}
		n.mu.Unlock()
		fire(due)
		n.mu.Lock()
	}
	n.anchor()
	if target.After(n.from) {
		n.from = target
	}
	due := n.rearm()
	n.mu.Unlock()
	fire(due)
	return nil
}

// rearm takes out every timer now due and waits afresh on the rest. It requires n.mu held.
func (n *Scaled) rearm() []*scaledTimer {
	var due []*scaledTimer
	b := n.base.Now()
	now := n.at(b)
	for t := range n.pending {
		t.wait.Stop()
		if !t.due.After(now) {
			delete(n.pending, t)
			due = append(due, t)
			continue
		}
		n.wait(t, b)
	}
	return due
}

// wait has the base clock wake t when node time should have reached its due time, or at the end of what a Duration
// holds while node time stands, b being the base's reading that t was found not yet due at. It requires n.mu held.
func (n *Scaled) wait(t *scaledTimer, b time.Time) {
	at := n.baseFrom.Add(saturated(math.Ceil(float64(t.due.Sub(n.from)) / n.scale)))
	// Past b, or rounding that left node time short of the due time would wake t over and over while the base stands. A
	// second reading of the base could see an advance that reached the due time, and wait a nanosecond past it for a
	// base that may stand there; AfterFuncAt catches one made after b instead.
	if least := b.Add(1); at.Before(least) {
		at = least
	}
	t.wait = n.base.AfterFuncAt(at, func() { n.woken(t) })
}

func (n *Scaled) woken(t *scaledTimer) {
	n.mu.Lock()
	if _, ok := n.pending[t]; !ok {
		n.mu.Unlock()
		return
	}
	b := n.base.Now()
	if t.due.After(n.at(b)) {
		n.wait(t, b)
		n.mu.Unlock()
		return
	}
	delete(n.pending, t)
	n.mu.Unlock()
	fire([]*scaledTimer{t})
}

// fire runs each timer in the order they fall due, those due together in the order they were armed, outside the lock,
// so a function may use the clock.
func fire(ts []*scaledTimer) {
	for len(ts) > 0 {
		first := 0
		for i, t := range ts {
			if t.due.Before(ts[first].due) || t.due.Equal(ts[first].due) && t.seq < ts[first].seq {
				first = i
			}
		}
		t := ts[first]
		ts = append(ts[:first], ts[first+1:]...)
		if t.fn != nil {
			t.fn()
		} else {
			t.ch <- t.due
		}
	}
}

// arm adds a timer due at what due gives of the node time it is armed at, with no step between the two. One due at once
// has its channel filled inside the call, or runs its function on a goroutine of its own.
func (n *Scaled) arm(due func(now time.Time) time.Time, fn func()) *scaledTimer {
	n.mu.Lock()
	b := n.base.Now()
	now := n.at(b)
	n.armed++
	t := &scaledTimer{n: n, due: due(now), fn: fn, seq: n.armed}
	if fn == nil {
		t.ch = make(chan time.Time, 1)
	}
	if !t.due.After(now) {
		n.mu.Unlock()
		if fn != nil {
			go fn()
		} else {
			t.ch <- t.due
		}
		return t
	}
	n.pending[t] = struct{}{}
	n.wait(t, b)
	n.mu.Unlock()
	return t
}

// After is NewTimer(d).C().
func (n *Scaled) After(d time.Duration) <-chan time.Time { return n.NewTimer(d).C() }

// NewTimer arms a timer that fires when node time has run d. A d of zero or less fires at once.
func (n *Scaled) NewTimer(d time.Duration) clock.Timer { return n.arm(after(d), nil) }

// NewTimerAt arms a timer that fires when node time reads at, at once where it reads that or later.
func (n *Scaled) NewTimerAt(at time.Time) clock.Timer { return n.arm(instant(at), nil) }

// AfterFunc runs f once node time has run d, inside the Advance that reaches it when one does, and on a goroutine of its
// own where d is zero or less.
func (n *Scaled) AfterFunc(d time.Duration, f func()) clock.Timer { return n.arm(after(d), f) }

// AfterFuncAt runs f once node time reads at, inside the Advance that reaches it when one does, and on a goroutine of its
// own where node time already reads at or later.
func (n *Scaled) AfterFuncAt(at time.Time, f func()) clock.Timer { return n.arm(instant(at), f) }

func instant(at time.Time) func(time.Time) time.Time {
	return func(time.Time) time.Time { return at }
}

// after is the instant d past now.
func after(d time.Duration) func(time.Time) time.Time {
	return func(now time.Time) time.Time { return now.Add(d) }
}

func (t *scaledTimer) C() <-chan time.Time { return t.ch }

func (t *scaledTimer) Stop() bool {
	t.n.mu.Lock()
	defer t.n.mu.Unlock()
	if _, ok := t.n.pending[t]; !ok {
		return false
	}
	delete(t.n.pending, t)
	t.wait.Stop()
	return true
}
