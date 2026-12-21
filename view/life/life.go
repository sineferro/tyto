// SPDX-License-Identifier: BSD-3-Clause

// Package life is the life of one surface of a controller: the process that serves a protocol, which may be up, stuck,
// crashed, restarting or stale, apart from its controller and from every other surface, and the load ladder that an up
// surface climbs, slow, refusing and silent, to a last state. It knows no protocol. It holds the state, the timers that
// end it, the load triggers and the ladder that cause it and the copy a stale surface answers from, and it leaves what
// each state looks like to the listener that consults it.
//
// A state is a function of the node clock: each state is fixed when it is set, with the instants it ends and where it
// goes next, and every method first moves to the state the clock says. The timers it arms on the clock only signal that
// a state ended, so that a waiter wakes, and none is armed from inside another's firing.
package life

import (
	"context"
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
	// The steps of the load ladder below its last state, which an up surface climbs.
	Slow     State = "slow"
	Refusing State = "refusing"
	Silent   State = "silent"
)

// What began a state.
const (
	ByAct     = "act"
	ByTrigger = "trigger"
	ByLoad    = "load"
)

// Recovered is the reboot of a controller that recovered from its load by itself, which ends every state the load
// reached; Rebooted takes it with the clearing acts a ladder names.
const Recovered = "recovered"

// Ladder is the load ladder a surface climbs: the ladder, the seed its last state draws from, and what restarts the
// controller that recovers by itself. A draw that recovers puts the surface in restarting, by load and with no end, and
// asks Recover for the reboot that ends it, as any reboot does. Recover is called with the surface locked, so it must
// neither block nor call the surface.
type Ladder struct {
	Of      *platform.Ladder
	Seed    []byte
	Recover func()
}

// Cause is what began a chain of states: an act, or the trigger at index Trigger of the surface's list. A restart that
// follows a state keeps its cause.
type Cause struct {
	By      string
	Trigger int
}

// Status is a surface's state at the instant it is read. Until is when the state ends of itself, and zero where only an
// act or a reset will end it; Cause is zero while the surface is up. Restarts counts the times the surface entered
// crashed or restarting, each state of a chain the clock passed through included, so that what a process held when it
// read one count is gone where it reads another. Lost counts the times the process ended without saving what it held in
// memory: each crash, and each restart or reboot that killed it as it hung. Step is the ladder's step a slow, refusing
// or silent surface is on.
type Status struct {
	State    State
	Since    time.Time
	Until    time.Time
	Cause    Cause
	Restarts int
	Lost     int
	Step     *platform.LadderStep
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
	lost     int
	told     int         // the losses onLoss was last told of, and has returned from
	onLoss   func(n int) // set before the surface is used; nil for none
	changed  chan struct{}
	load     *ladder // nil where the surface climbs none
}

// New is a surface that is up, with the restart time and triggers of cfg, which platform has checked, on clk. freeze takes
// the copy a stale surface answers from, at the instant it goes stale, and may be nil; it runs with the surface locked, so
// it must not call the surface, nor take a lock that a caller of Set, Request or Connected may hold. Its config is one
// platform has checked. ld, where not nil, is the load ladder it climbs.
func New(clk clock.Clock, cfg platform.Surface, freeze func() any, ld *Ladder) *Surface {
	s := &Surface{clk: clk, restart: cfg.Restart, triggers: cfg.Triggers, freeze: freeze,
		chain: []phase{{at: clk.Now(), state: Up}}, windows: make([]window, len(cfg.Triggers)),
		changed: make(chan struct{})}
	if ld != nil {
		s.load = newLadder(*ld)
	}
	return s
}

// OnLoss has fn told the count, n, of each loss that Status.Lost counts, before any method that meets a state after the
// loss returns. fn runs with the surface unlocked, on the goroutine that made or met the loss and, where two do at once,
// on both, so it must take a count it was told, or one below it, as nothing new. It must not call the surface. OnLoss
// is called before the surface is used.
func (s *Surface) OnLoss(fn func(n int)) { s.onLoss = fn }

// release unlocks the surface, and returns once the losses until then are told.
func (s *Surface) release() {
	lost, told := s.lost, s.told
	s.mu.Unlock()
	if lost == told || s.onLoss == nil {
		return
	}
	s.onLoss(lost)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.told = lost
}

// Status is the surface's state now.
func (s *Surface) Status() Status {
	s.mu.Lock()
	defer s.release()
	s.settle(s.clk.Now())
	return s.status()
}

func (s *Surface) status() Status {
	st := Status{State: s.chain[0].state, Since: s.chain[0].at, Restarts: s.restarts, Lost: s.lost}
	if len(s.chain) > 1 {
		st.Until = s.chain[1].at
	}
	if st.State != Up {
		st.Cause = s.cause
		return st
	}
	if l := s.load; l != nil && l.level > 0 {
		st.State, st.Since, st.Cause, st.Step = l.names[l.level-1], l.rungs[0].at, Cause{By: ByLoad}, l.steps[l.level-1]
		if len(l.rungs) > 1 {
			st.Until = l.rungs[1].at
		}
	}
	return st
}

// Wait waits d on clk and reports false where ctx ended first.
func Wait(ctx context.Context, clk clock.Clock, d time.Duration) bool {
	t := clk.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return true
	case <-ctx.Done():
		return false
	}
}

// Wait waits d on the surface's clock, as a slow surface delays what it answers, and reports false where ctx ended first.
func (s *Surface) Wait(ctx context.Context, d time.Duration) bool { return Wait(ctx, s.clk, d) }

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
	defer s.release()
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
	defer s.release()
	now := s.clk.Now()
	s.settle(now)
	s.unload()
	s.begin(now, state, end, Cause{By: ByAct})
	return nil
}

// Reset ends any state at once and counts the triggers and the load afresh, as a restored controller does. No process
// ends, so a stuck one loses nothing.
func (s *Surface) Reset() {
	s.mu.Lock()
	defer s.release()
	s.reset(Recovered)
}

// Rebooted ends the states the controller's reboot by act ends, and counts the triggers afresh: every state an act or a
// trigger set, and those the load reached where its ladder names act among its clearing acts, or act is Recovered. A
// reset of the controller also ends a stuck last state scoped to the surface, which other surfaces leave to take it.
// Whatever it ends, it kills a stuck process.
func (s *Surface) Rebooted(act string) {
	s.mu.Lock()
	defer s.release()
	s.settle(s.clk.Now())
	if s.chain[0].state == Stuck {
		s.lost++
	}
	s.reset(act)
}

// reset is the end of the states that a reboot by act ends. The surface is locked.
func (s *Surface) reset(act string) {
	now := s.clk.Now()
	s.settle(now)
	clears := s.load == nil || act == Recovered || s.load.of.Clearing(act)
	stuck := s.chain[0].state == Stuck && s.cause.By == ByLoad
	if !stuck || clears || act == platform.ClearController && s.load.of.Scope != platform.ScopeController {
		s.begin(now, Up, 0, Cause{})
	}
	if clears {
		s.unload()
	}
	clear(s.windows)
}

// Request counts a request read by the process that had counted restarts, and is the status it meets: a request that
// fires a trigger meets the state the trigger sets. Only an up surface counts, and only a request of the process up now:
// one whose process has died since was never read by this one, however soon the surface came up again.
func (s *Surface) Request(restarts int) Status {
	s.mu.Lock()
	defer s.release()
	now := s.clk.Now()
	s.settle(now)
	if s.chain[0].state != Up || s.restarts != restarts {
		return s.status()
	}
	for i, t := range s.triggers {
		if w := t.When; w.Requests != nil && s.windows[i].hit(now, *w.Requests, *w.Within) {
			s.fire(now, i)
			break
		}
	}
	return s.status()
}

// Connected counts a connection the surface accepted, or a session it opened where it holds sessions instead, with open
// those its process holds now, this one included, and is the state it meets: one that fires a trigger meets the trigger's
// state, and climbs nothing. Only an up surface counts.
func (s *Surface) Connected(open int) State {
	s.mu.Lock()
	defer s.release()
	now := s.clk.Now()
	s.settle(now)
	if s.load != nil {
		s.load.open = open
	}
	if s.chain[0].state != Up {
		return s.chain[0].state
	}
	for i, t := range s.triggers {
		if n := t.When.Open(); n != nil && open > *n {
			s.fire(now, i)
			return s.chain[0].state
		}
	}
	s.climb(now)
	return s.status().State
}

// Closed counts a connection the surface held ending, with open the connections its process still holds.
func (s *Surface) Closed(open int) {
	if s.load == nil {
		return
	}
	s.mu.Lock()
	defer s.release()
	now := s.clk.Now()
	s.settle(now)
	s.load.open = open
	s.reload(now)
}

// Answered counts a request the controller answered, or the surface refused in its place, where its ladder counts it:
// one the controller served, or any where the ladder counts the unserved too. Only an up surface counts.
func (s *Surface) Answered(served bool) {
	if s.load == nil || !served && s.load.of.ServedOnly {
		return
	}
	s.mu.Lock()
	defer s.release()
	now := s.clk.Now()
	s.settle(now)
	if s.chain[0].state != Up {
		return
	}
	s.load.count(now)
	s.climb(now)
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
		s.count(was)
	}
	if s.chain[0].state != was {
		s.entered(was)
	}
	if l := s.load; l != nil && len(l.rungs) > 1 && !l.rungs[1].at.After(now) {
		for len(l.rungs) > 1 && !l.rungs[1].at.After(now) {
			l.rungs = l.rungs[1:]
		}
		l.level = l.rungs[0].level
		s.moved()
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
	if state != Up {
		s.unload()
	}
	was := s.chain[0].state
	chain := []phase{{now, state}}
	switch {
	case state == Restarting && cause.By == ByLoad: // the reboot the draw asked for ends it
	case state == Restarting:
		chain = append(chain, phase{now.Add(s.restart), Up})
	case end > 0 && state == Stale:
		chain = append(chain, phase{now.Add(end), Up})
	case end > 0 && state != Up:
		chain = append(chain, phase{now.Add(end), Restarting}, phase{now.Add(end + s.restart), Up})
	}
	s.chain, s.cause = chain, cause
	s.count(was)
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
	s.moved()
}

// moved wakes the waiters on a change. The surface is locked.
func (s *Surface) moved() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// count raises the restarts where the surface has just entered, going on from was, a state its process does not survive, whose
// connections go with it, and the losses where that process did not end cleanly: it crashed, hung until it was killed,
// or went down with a controller its load had hung. The surface is locked.
func (s *Surface) count(was State) {
	st := s.chain[0].state
	if st != Crashed && st != Restarting {
		return
	}
	s.restarts++
	if st == Crashed || was == Stuck || s.cause.By == ByLoad {
		s.lost++
	}
	if s.load != nil {
		s.load.open = 0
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
	if s.load != nil {
		s.load.stop()
		s.load.stopped = true
	}
}

// wake is what a timer runs when a state of the chain is due.
func (s *Surface) wake() {
	s.mu.Lock()
	defer s.release()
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
