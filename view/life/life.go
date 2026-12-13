// SPDX-License-Identifier: BSD-3-Clause

// Package life is the life of one surface of a controller: the process that serves a protocol, which may be up, stuck,
// crashed, restarting or stale, apart from its controller and from every other surface. It knows no protocol. It holds
// the state, the timers that end it, the load triggers that cause it and the copy a stale surface answers from, and it
// leaves what each state looks like to the listener that consults it.
//
// A state is a function of the node clock: each state is fixed when it is set, with the instants it ends and where it
// goes next, and every method first moves to the state the clock says. The timers it arms on the clock only signal that
// a state ended, so that a waiter wakes, and none is armed from inside another's firing.
package life

import (
	"errors"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/platform"
)

// State is what a surface is doing.
type State string

// The states of a surface.
const (
	Up         State = "up"
	Stuck      State = "stuck"
	Crashed    State = "crashed"
	Restarting State = "restarting"
	Stale      State = "stale"
)

// What began a state.
const (
	ByAct     = "act"
	ByTrigger = "trigger"
)

// Cause is what began a chain of states: an act, or the trigger at index Trigger of the surface's list. A restart that
// follows a state keeps its cause.
type Cause struct {
	By      string
	Trigger int
}

// Status is a surface's state at the instant it is read. Until is when the state ends of itself, and zero where only an
// act or a reset will end it; Cause is zero while the surface is up. Restarts counts the times the surface entered
// crashed or restarting, each state of a chain the clock passed through included, so that what a process held when it
// read one count is gone where it reads another.
type Status struct {
	State    State
	Since    time.Time
	Until    time.Time
	Cause    Cause
	Restarts int
}

// ErrSet is a state set that is none of the states, or an end that ends nothing or is out of bounds.
var ErrSet = errors.New("life: a state or an end that cannot be set")

// phase is a state from an instant.
type phase struct {
	at    time.Time
	state State
}

// Surface is one surface's life. It is safe for concurrent use.
type Surface struct {
	clk      clock.Clock
	restart  time.Duration
	triggers []platform.SurfaceTrigger
	freeze   func() any

	mu       sync.Mutex
	chain    []phase // the current state and those that follow it by themselves; never empty
	cause    Cause
	timers   []clock.Timer
	windows  []window // one per trigger, counting requests; used only by a trigger of that kind
	copy     any
	restarts int
	changed  chan struct{}
}

// New is a surface that is up, with the restart time and triggers of cfg, which platform has checked, on clk. freeze takes
// the copy a stale surface answers from, at the instant it goes stale, and may be nil; it runs with the surface locked, so
// it must not call the surface, nor take a lock that a caller of Set, Request or Connected may hold. Its config is one
// platform has checked: a restart over zero.
func New(clk clock.Clock, cfg platform.Surface, freeze func() any) *Surface {
	return &Surface{clk: clk, restart: cfg.Restart, triggers: cfg.Triggers, freeze: freeze,
		chain: []phase{{at: clk.Now(), state: Up}}, windows: make([]window, len(cfg.Triggers)),
		changed: make(chan struct{})}
}

// Status is the surface's state now.
func (s *Surface) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle(s.clk.Now())
	return s.status()
}

func (s *Surface) status() Status {
	st := Status{State: s.chain[0].state, Since: s.chain[0].at, Restarts: s.restarts}
	if len(s.chain) > 1 {
		st.Until = s.chain[1].at
	}
	if st.State != Up {
		st.Cause = s.cause
	}
	return st
}

// Changed is closed when the state is next set, caused, ended by the clock or reset, whatever it was set from. A waiter
// takes it before it reads Status, or a change between the two is missed.
func (s *Surface) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Copy is the copy taken when the surface went stale, while it is stale.
func (s *Surface) Copy() (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle(s.clk.Now())
	return s.copy, s.chain[0].state == Stale
}

// Set is the operator's act: the surface goes to state at once, replacing any state, and for ends it after the given
// time, a stuck or crashed one going on to restart; zero is no end. Up takes no end, and restarting is ended by the
// restart time alone.
func (s *Surface) Set(state State, end time.Duration) error {
	if end < 0 || end > platform.MaxSurfaceFor || end > 0 && (state == Up || state == Restarting) {
		return ErrSet
	}
	switch state {
	case Up, Stuck, Crashed, Restarting, Stale:
	default:
		return ErrSet
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	s.settle(now)
	s.begin(now, state, end, Cause{By: ByAct})
	return nil
}

// Reset ends any state at once and counts the triggers afresh, as the controller's own reset does.
func (s *Surface) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	s.settle(now)
	s.begin(now, Up, 0, Cause{})
	clear(s.windows)
}

// Request counts a request the surface met, and is the state it meets: a request that fires a trigger meets the state
// the trigger sets. Only an up surface counts.
func (s *Surface) Request() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	s.settle(now)
	if s.chain[0].state != Up {
		return s.chain[0].state
	}
	for i, t := range s.triggers {
		if w := t.When; w.Requests != nil && s.windows[i].hit(now, *w.Requests, *w.Within) {
			s.fire(now, i)
			break
		}
	}
	return s.chain[0].state
}

// Connected counts a connection the surface accepted, with open connections now open counting it, and is the state it
// meets. Only an up surface counts.
func (s *Surface) Connected(open int) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	s.settle(now)
	if s.chain[0].state != Up {
		return s.chain[0].state
	}
	for i, t := range s.triggers {
		if t.When.Connections != nil && open > *t.When.Connections {
			s.fire(now, i)
			break
		}
	}
	return s.chain[0].state
}

// fire puts the surface in the state of trigger i. The surface is locked and up.
func (s *Surface) fire(now time.Time, i int) {
	t := s.triggers[i]
	var end time.Duration
	if t.For != nil {
		end = *t.For
	}
	s.begin(now, State(t.State), end, Cause{By: ByTrigger, Trigger: i})
}

// settle moves to the state the clock says, dropping the copy of a stale surface that has caught up. The surface is
// locked.
func (s *Surface) settle(now time.Time) {
	was := s.chain[0].state
	for len(s.chain) > 1 && !s.chain[1].at.After(now) {
		s.chain = s.chain[1:]
		s.count()
	}
	if s.chain[0].state != was {
		s.entered(was)
	}
}

// begin replaces the current state with state, which lasts end, and arms the timers of its chain. The surface is
// locked and settled. A trigger counts afresh once the surface is up again, so the windows are cleared on leaving up.
func (s *Surface) begin(now time.Time, state State, end time.Duration, cause Cause) {
	if s.chain[0].state == Up && state == Up {
		return
	}
	for _, t := range s.timers {
		t.Stop()
	}
	s.timers = s.timers[:0]
	was := s.chain[0].state
	chain := []phase{{now, state}}
	switch {
	case state == Restarting:
		chain = append(chain, phase{now.Add(s.restart), Up})
	case end > 0 && state == Stale:
		chain = append(chain, phase{now.Add(end), Up})
	case end > 0 && state != Up:
		chain = append(chain, phase{now.Add(end), Restarting}, phase{now.Add(end + s.restart), Up})
	}
	s.chain, s.cause = chain, cause
	s.count()
	for _, p := range chain[1:] {
		if d := p.at.Sub(now); d > 0 { // a timer already due would run wake here, with the surface locked
			s.timers = append(s.timers, s.clk.AfterFunc(d, s.wake))
		}
	}
	s.entered(was)
}

// entered runs as the state changes from was: the copy is taken as the surface goes stale and dropped as it leaves, the
// triggers count afresh as it leaves up, and waiters wake.
func (s *Surface) entered(was State) {
	switch now := s.chain[0].state; {
	case now == Stale && was != Stale:
		if s.freeze != nil {
			s.copy = s.freeze()
		}
	case now != Stale && was == Stale:
		s.copy = nil
	}
	if was == Up {
		clear(s.windows)
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

// count raises the restarts where the surface has just entered a state its process does not survive. The surface is
// locked.
func (s *Surface) count() {
	if st := s.chain[0].state; st == Crashed || st == Restarting {
		s.restarts++
	}
}

// Stop stops the timers of the surface, which no listener follows any more, leaving its state to the clock alone.
func (s *Surface) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.timers {
		t.Stop()
	}
	s.timers = nil
}

// wake is what a timer runs when a state of the chain is due.
func (s *Surface) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle(s.clk.Now())
}

// window is the last n requests before the one being counted, the oldest first.
type window struct {
	at   []time.Time
	next int // the oldest, once full
}

// hit counts a request at now and says whether it is the one that makes more than n within the trailing d: that is so
// when the n requests before it are all newer than d.
func (w *window) hit(now time.Time, n int, d time.Duration) bool {
	if len(w.at) < n {
		w.at = append(w.at, now)
		return false
	}
	fires := now.Sub(w.at[w.next]) < d
	w.at[w.next] = now
	w.next = (w.next + 1) % n
	return fires
}
