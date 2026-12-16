// SPDX-License-Identifier: BSD-3-Clause

package life

import (
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/platform"
)

// ladder is where a surface stands on its load ladder. Like a surface's state, its level is a function of the clock: the
// instants at which it steps down by itself are fixed whenever what it counts changes, and its timers only wake waiters.
type ladder struct {
	of      *platform.Ladder
	steps   []*platform.LadderStep // the steps below the last that the ladder states, in its order
	names   []State
	seed    []byte
	recover func()

	level   int    // 0 below the first step, else steps[level-1]
	rungs   []rung // the level now and those it steps down to by itself; never empty
	recent  ring   // the instants of the requests counted, the newest last
	open    int
	draws   uint64 // the last states drawn so far, each a draw of its own
	timers  []clock.Timer
	stopped bool // the surface's timers were stopped, so no more are armed
}

// rung is a level from an instant.
type rung struct {
	at    time.Time
	level int
}

func newLadder(ld Ladder) *ladder {
	l := &ladder{of: ld.Of, seed: ld.Seed, recover: ld.Recover, rungs: []rung{{}}}
	steps, names := ld.Of.Steps()
	most := 0
	for i, st := range steps {
		if st.When.Requests != nil {
			most = max(most, *st.When.Requests+1)
		}
		if names[i] != "last" {
			l.steps, l.names = append(l.steps, st), append(l.names, State(names[i]))
		}
	}
	l.recent.at = make([]time.Time, 0, most)
	return l
}

// last is the ladder's last step, nil where it states none.
func (l *ladder) last() *platform.LadderStep { return l.of.Last }

// count counts a request at now.
func (l *ladder) count(now time.Time) { l.recent.add(now) }

// holds says whether w holds at t, as the ladder counted up to now, t being now or later.
func (l *ladder) holds(w *platform.SurfaceWhen, t time.Time) bool {
	if w.Connections != nil {
		return l.open > *w.Connections
	}
	at, ok := l.recent.newest(*w.Requests)
	return ok && t.Sub(at) < *w.Within
}

// fall is the instant the level that began at since stops holding by itself, and whether it ever does as the ladder
// counted: its time ending, or its requests falling past their window. A level whose connections no longer hold falls
// at once.
func (l *ladder) fall(level int, since, now time.Time) (time.Time, bool) {
	st := l.steps[level-1]
	var at time.Time
	ends := false
	if st.For != nil {
		at, ends = since.Add(*st.For), true
	}
	w := st.When
	switch {
	case w.Connections != nil:
		if !l.holds(w, now) {
			return now, true
		}
	default:
		oldest, ok := l.recent.newest(*w.Requests)
		if !ok {
			return now, true
		}
		if out := oldest.Add(*w.Within); !ends || out.Before(at) {
			at, ends = out, true
		}
	}
	return at, ends
}

// plan fixes the levels the ladder steps down to by itself from its level now, which began at since: a step at each
// fall, a level whose step no longer holds falling at the instant it is reached.
func (l *ladder) plan(since, now time.Time) {
	l.rungs = append(l.rungs[:0], rung{since, l.level})
	for level := l.level; level > 0; level-- {
		at, ok := l.fall(level, since, now)
		if !ok {
			break
		}
		since = later(at, since)
		l.rungs = append(l.rungs, rung{since, level - 1})
	}
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func (l *ladder) stop() {
	for _, t := range l.timers {
		t.Stop()
	}
	l.timers = l.timers[:0]
}

// recovers draws the outcome of the ladder's next last state from its seed: true where it recovers by itself.
func (l *ladder) recovers() bool {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], l.draws)
	l.draws++
	sum := sha256.Sum256(append(append([]byte("load\x00"), l.seed...), n[:]...))
	return float64(binary.BigEndian.Uint64(sum[:8])>>11)/(1<<53) < *l.last().Recovers
}

// climb raises an up surface's ladder a step where the next step's load holds now, the last state drawing its outcome.
// The surface is locked and settled.
func (s *Surface) climb(now time.Time) {
	l := s.load
	if l == nil {
		return
	}
	switch {
	case l.level < len(l.steps) && l.holds(l.steps[l.level].When, now):
		l.level++
		l.plan(now, now)
		s.armLoad(now)
		s.moved()
		return
	case l.level < len(l.steps) || l.last() == nil || !l.holds(l.last().When, now):
		s.reload(now)
		return
	}
	if l.recovers() {
		s.begin(now, Restarting, 0, Cause{By: ByLoad})
		l.recover()
		return
	}
	s.begin(now, Stuck, 0, Cause{By: ByLoad})
}

// reload fixes the ladder's falls again once what it counts has changed. The surface is locked and settled.
func (s *Surface) reload(now time.Time) {
	l := s.load
	if l == nil || l.level == 0 {
		return
	}
	l.plan(l.rungs[0].at, now)
	s.settle(now)
	s.armLoad(now)
}

// unload takes the ladder back below its first step, its count afresh. The surface is locked.
func (s *Surface) unload() {
	l := s.load
	if l == nil {
		return
	}
	l.stop()
	if l.level > 0 {
		s.moved()
	}
	l.level, l.rungs = 0, append(l.rungs[:0], rung{})
	l.recent.reset()
}

// armLoad arms a timer at each fall the ladder has fixed, in place of those it had. The surface is locked.
func (s *Surface) armLoad(now time.Time) {
	l := s.load
	l.stop()
	if l.stopped {
		return
	}
	for _, r := range l.rungs[1:] {
		if d := r.at.Sub(now); d > 0 { // a timer already due would run wake here, with the surface locked
			l.timers = append(l.timers, s.clk.AfterFunc(d, s.wake))
		}
	}
}

// ring is the instants of the most recent requests, at most its capacity, the newest last.
type ring struct {
	at   []time.Time
	next int // the oldest, once full
}

func (r *ring) add(t time.Time) {
	if cap(r.at) == 0 {
		return
	}
	if len(r.at) < cap(r.at) {
		r.at = append(r.at, t)
		return
	}
	r.at[r.next] = t
	r.next = (r.next + 1) % len(r.at)
}

// newest is the instant of the request k before the newest, if the ring holds one.
func (r *ring) newest(k int) (time.Time, bool) {
	if k >= len(r.at) {
		return time.Time{}, false
	}
	return r.at[(r.next+len(r.at)-1-k)%len(r.at)], true
}

func (r *ring) reset() { r.at, r.next = r.at[:0], 0 }
