// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// The bounds of a node's schedule: the entries pending at once, and the finished ones it keeps for the operator to read.
const (
	maxPending = 256
	maxKept    = 256
)

var (
	errNoEntry = errors.New("node: no such schedule entry")
	errTooLate = operator.Invalid("too-late",
		errors.New("node: a schedule entry due past the last instant the node clock reaches"))
	errTooFar = operator.Invalid("too-late", errors.New("node: a schedule entry due further ahead than one may wait"))
)

// schedule is the operator's acts that a node holds ahead of time, each due a wait after it was added or at an instant,
// on the node clock. It belongs to the node, not to a life: a restart or a move to another level leaves it as it is, and a
// snapshot neither holds it nor changes it.
//
// An entry makes its act through the node's own operator API, so it is validated, serialised and answered as the same
// call from outside; a status outside 2xx fails the entry, and the entries after it still fire. Entries fall due in
// order of their due instant, equal ones in the order they were added, one at a time and outside every lock of the
// node, so that an act that takes them (a move to another level) waits as any other client of the operator does.
//
// It knows no more of the node than its scheduling says, and its lock is never held together with one of the node's.
type schedule struct {
	scheduling

	mu      sync.Mutex
	idle    *sync.Cond // signalled when an entry has answered or the firing ends
	next    int
	rows    []*entry // by id: those pending, those being fired and those finished
	pending int      // the rows that have not answered
	dropped int      // the finished entries given up for newer ones
	failed  int
	firing  bool // a goroutine is making the entries that fall due
	stopped bool

	// advancing is how many of the operator's advances of the clock are stepping it. A timer that fires inside one does
	// not fire its entry: the advance does, once the step has ended and its lock is let go.
	advancing atomic.Int32
	draining  atomic.Int32 // how many of them are firing what a step brought due
}

// scheduling is what a schedule asks of its node.
type scheduling struct {
	index int // the node's, for the test's hook
	// failure is told of each entry that failed, once the schedule counts it.
	failure func()
	clk     clock.Clock
	// make has the operator API do act with body: the status it answers, and the reason it gives with a refusal.
	make func(act string, body []byte) (status int, reason string)
	// refuses is why the node never takes act from a schedule, nil where it may.
	refuses func(act string) error
	// instant is the next one after now at which an update goes on, and follow has them go on as far as the machine now stands,
	// with the resets that a controller makes by itself for them.
	instant func(now time.Time) (time.Time, bool)
	follow  func()
	crashed func() // is told of a panic in a firing that a timer began
	log     func(format string, a ...any)
}

type entry struct {
	bodies.ScheduleEntry
	timer   clock.Timer
	running bool      // claimed to be fired, still pending until its act has answered
	at      time.Time // the node clock when it was claimed
}

func newSchedule(of scheduling) *schedule {
	s := &schedule{scheduling: of}
	s.idle = sync.NewCond(&s.mu)
	return s
}

// Add holds act with body for after, from now on the node clock. An entry of no wait has been made when it returns, so
// that what the operator asked for is done when the add answers; the schedule makes it as it makes any entry, one at a
// time, so the add waits for an entry being made before it, as for its own act.
func (s *schedule) Add(after time.Duration, act string, body []byte) (int, time.Time, error) {
	return s.add(func(time.Time) time.Duration { return after }, act, body)
}

// AddAt is Add for the wait until at, none where at has gone by: its entry is then due now.
func (s *schedule) AddAt(at time.Time, act string, body []byte) (int, time.Time, error) {
	if at.Sub(s.clk.Now()) > operator.MaxAfter {
		return 0, time.Time{}, errTooFar
	}
	return s.add(func(now time.Time) time.Duration { return max(at.Sub(now), 0) }, act, body)
}

func (s *schedule) add(wait func(now time.Time) time.Duration, act string, body []byte) (int, time.Time, error) {
	now := s.clk.Now()
	after := wait(now)
	e, err := s.hold(now, after, act, body)
	if err != nil {
		return 0, time.Time{}, err
	}
	if after == 0 {
		s.join(e)
	}
	return e.ID, e.Due, nil
}

func (s *schedule) hold(now time.Time, after time.Duration, act string, body []byte) (*entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refuses(act); err != nil {
		return nil, err
	}
	due := now.Add(after)
	switch {
	case s.stopped:
		return nil, operator.ErrUnavailable
	case due.After(clock.Last):
		return nil, errTooLate
	case s.pending >= maxPending:
		return nil, operator.Conflict("schedule-full")
	}
	s.next++
	e := &entry{ScheduleEntry: bodies.ScheduleEntry{ID: s.next, Act: act, Body: slices.Clone(body), Due: due,
		State: nodeapi.Pending}}
	e.timer = s.clk.AfterFuncAt(due, s.wake)
	s.rows = append(s.rows, e)
	s.pending++
	return e, nil
}

// join waits for e, an entry of no wait, to have answered or the schedule to stop: its timer has begun the firing, or
// the advance stepping the clock fires it once its step ends.
func (s *schedule) join(e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for e.State == nodeapi.Pending && !s.stopped {
		s.idle.Wait()
	}
}

// Cancel clears the entry id, which must be pending and not being fired.
func (s *schedule) Cancel(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.rows, func(e *entry) bool { return e.ID == id })
	switch {
	case i < 0:
		return notHeld(errNoEntry)
	case s.rows[i].State != nodeapi.Pending || s.rows[i].running:
		return operator.Conflict("not-pending")
	}
	s.cancel(s.rows[i])
	s.trim()
	return nil
}

// CancelAll clears every entry that is pending and not being fired.
func (s *schedule) CancelAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.rows {
		if e.State == nodeapi.Pending && !e.running {
			s.cancel(e)
		}
	}
	s.trim()
}

func (s *schedule) cancel(e *entry) {
	e.timer.Stop()
	e.State = nodeapi.Cancelled
	s.pending--
}

// trim gives up the oldest finished entries beyond what the schedule keeps. It requires s.mu held.
func (s *schedule) trim() {
	for finished := len(s.rows) - s.pending; finished > maxKept; finished-- {
		i := slices.IndexFunc(s.rows, func(e *entry) bool { return e.State != nodeapi.Pending })
		s.rows = slices.Delete(s.rows, i, i+1)
		s.dropped++
	}
}

// List is the schedule by due, then id.
func (s *schedule) List() bodies.Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := bodies.Schedule{Now: s.clk.Now(), Entries: make([]bodies.ScheduleEntry, len(s.rows)), Dropped: s.dropped}
	for i, e := range s.rows {
		out.Entries[i] = e.ScheduleEntry
	}
	slices.SortStableFunc(out.Entries, func(a, b bodies.ScheduleEntry) int { return a.Due.Compare(b.Due) })
	return out
}

// failures is how many entries have failed, those given up included.
func (s *schedule) failures() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// after is the earliest instant past now that an entry waiting to be fired falls due.
func (s *schedule) after(now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due time.Time
	found := false
	if !s.stopped {
		for _, e := range s.rows {
			if e.State == nodeapi.Pending && !e.running && e.Due.After(now) && (!found || e.Due.Before(due)) {
				due, found = e.Due, true
			}
		}
	}
	return due, found
}

// wake is what the clock calls when an entry falls due: of itself, by the base clock reaching it, or inside an advance's step.
// It takes no lock, since the step holds the operator's.
func (s *schedule) wake() {
	if s.advancing.Load() == 0 {
		go func() {
			defer caught(s.crashed)
			s.fire()
		}()
	}
}

// fire makes every entry that is due, in order, unless another goroutine is making them already: that one takes
// whatever has fallen due by the time it looks again.
func (s *schedule) fire() {
	s.mu.Lock()
	if s.firing {
		s.mu.Unlock()
		return
	}
	s.firing = true
	s.mu.Unlock()
	// A panic between entries must not leave the firing claimed, or nothing fires again and a stop never returns. The
	// claim that finds nothing due ends it under the same lock, so that an entry falling due meanwhile is never missed.
	ended := false
	defer func() {
		if !ended {
			s.mu.Lock()
			s.done()
			s.mu.Unlock()
		}
	}()
	for e := s.claim(); e != nil; e = s.claim() {
		status, reason := s.make(e.Act, e.Body)
		s.finish(e, status, reason)
	}
	ended = true
}

// drain makes every entry that is due, and returns once each has answered: an entry that another goroutine's firing
// takes is made on that goroutine's time, which drain waits for. An entry being made already as drain begins is not
// waited for: what brought it due waits for it.
func (s *schedule) drain() {
	s.fire()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	due := slices.DeleteFunc(slices.Clone(s.rows), func(e *entry) bool {
		return e.State != nodeapi.Pending || e.running || e.Due.After(now)
	})
	for !s.stopped && slices.ContainsFunc(due, func(e *entry) bool { return e.State == nodeapi.Pending }) {
		s.idle.Wait()
	}
}

// advance steps the clock by d as step does, which takes the operator's lock for it.
//
// One past the due instant of an entry is made in steps, each ending at the next instant an entry falls due, where that lock
// has been let go of and what is due is fired, waiting for what another goroutine's firing makes of it: so the act sees the
// clock at its entry's instant, what it starts counts from there, and the advance answers once every entry it brought due
// has answered. It ends a step too where an update goes on, since a reset that a controller makes by itself for one waits for
// that lock, and is made before what is due fires. With nothing due in the advance it is one step. stepped is called after each
// step.
func (s *schedule) advance(d time.Duration, step func(time.Duration) error, stepped func()) error {
	s.follow() // what an act just before the advance left to make
	for {
		by := d
		now := s.clk.Now()
		// One past the last instant is refused whole, by a single step, before it moves the clock or fires an entry.
		if !now.Add(d).After(clock.Last) {
			for _, next := range []func(time.Time) (time.Time, bool){s.after, s.instant} {
				if due, ok := next(now); ok {
					by = min(by, due.Sub(now))
				}
			}
		}
		err := s.step(by, step)
		stepped()
		s.follow()
		// Fired on a refused step too: the base clock may have reached an entry while the step waited.
		s.draining.Add(1)
		s.drain()
		s.draining.Add(-1)
		if err != nil {
			return err
		}
		if d -= by; d <= 0 {
			return nil
		}
	}
}

func (s *schedule) step(d time.Duration, step func(time.Duration) error) error {
	s.advancing.Add(1)
	defer s.advancing.Add(-1)
	return step(d)
}

// inAdvance says whether an advance is firing what it brought due, whose acts it settles.
func (s *schedule) inAdvance() bool { return s.draining.Load() > 0 }

// done ends the firing. It requires s.mu held.
func (s *schedule) done() {
	s.firing = false
	s.idle.Broadcast()
}

// claim is the entry next due, which is now being fired, or none, which ends the firing.
func (s *schedule) claim() *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	var next *entry
	if !s.stopped {
		for _, e := range s.rows {
			if e.State == nodeapi.Pending && !e.running && !e.Due.After(now) && (next == nil || e.Due.Before(next.Due)) {
				next = e
			}
		}
	}
	if next == nil {
		s.done()
		return nil
	}
	next.running, next.at = true, now
	next.timer.Stop()
	return next
}

func (s *schedule) finish(e *entry, status int, reason string) {
	// Logged before the failure is published, so that whoever reads it finds the line; and outside the lock, as the log
	// may block.
	if status/100 != 2 {
		said := reason
		if said != "" {
			said = " " + said
		}
		s.log("schedule entry %d: the act %s answered %d%s", e.ID, e.Act, status, said)
	}
	s.mu.Lock()
	e.running = false
	at := e.at
	e.At, e.Status, e.Reason, e.State = &at, status, reason, nodeapi.Fired
	if status/100 != 2 {
		e.State = nodeapi.Failed
		s.failed++
	}
	s.pending--
	s.trim()
	s.idle.Broadcast()
	s.mu.Unlock()
	if status/100 != 2 && s.failure != nil {
		s.failure()
	}
	crashPoint(s.index, "scheduled")
}

// stop ends the schedule: no entry falls due again, and the one being fired has answered when it returns.
func (s *schedule) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for _, e := range s.rows {
		if e.State == nodeapi.Pending {
			e.timer.Stop()
		}
	}
	for s.firing {
		s.idle.Wait()
	}
}
