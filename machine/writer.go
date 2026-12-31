// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
)

// writerLoop is how work reaches the writer goroutine and how it is stopped.
type writerLoop struct {
	jobs chan *job
	quit chan struct{}
	done chan struct{}
	stop sync.Once
}

// published is what the writer has shown of the machine. mu guards the history and with it the publishing of a view, and
// the consoles' output and which hosts run.
type published struct {
	cur      atomic.Pointer[view]     // the state as readers see it: as of the end of the writer's last step
	first    atomic.Pointer[baseline] // and the baseline
	beyond   atomic.Uint64            // physics.go
	mu       sync.Mutex
	due      []pending // the schedule that goes with cur, which nothing changes
	hist     []Batch
	events   int    // in hist
	bytes    int    // of the keys and texts in hist
	dropped  uint64 // the last sequence number dropped from hist
	clocks   ClockHistory
	changed  map[statekey.Key]uint64 // the sequence number of each key's last event, as LastChange tells
	more     chan struct{}
	rest     bool          // whether the machine, as last shown, has come to rest
	restMore chan struct{} // closed at the next change shown or of rest, which may come with nothing shown
}

// schedule is the transitions and ticks to come, and the timers armed for them. The writer owns it.
type schedule struct {
	due    []pending // by due time, then computer
	timers []clock.Timer
	drains bool      // whether a drain runs, which arms the timers once it ends rather than as each commit reschedules
	stale  bool      // whether the schedule changed in the drain, since the timers were armed
	next   time.Time // the next tick, when the machine has anything to sample
	still  time.Time // the instant a machine at rest stands still at; zero while it runs
	ticker clock.Timer
}

// hookSet is the hooks that run beside the machine. The writer owns it.
type hookSet struct {
	by    map[string]Hook // by controller
	depth int             // how deep in a cascade of hooks' landings the writer is
}

// pending is a scheduled transition: the end of the request named by Event, of one computer. As is the reset that a power-on is
// to the choices of the parts, "" for a DC cycle.
type pending struct {
	Due    time.Time
	Target string
	Event  string
	As     string
}

type job struct {
	run  func()
	done chan struct{}
}

func (m *Core) Do(c Command) Result {
	var r Result
	c = owned(c)
	if !m.submit(func() { r = m.apply(c) }) {
		return stopped
	}
	return r
}

// DoSeen is Do for an order its caller decided on seen, the power it read of computer. Where the computer's power, once
// every transition due by now is applied, is no longer seen, it refuses c with the constraint Moved and changes nothing, so
// that the caller reads the machine again and decides anew; else it applies c at that same instant.
func (m *Core) DoSeen(c Command, computer, seen string) Result {
	r := stopped
	c = owned(c)
	m.submit(func() {
		now := m.now()
		m.drain(now)
		if m.head.text(statekey.Region(computer, statekey.PowerRegion)) != seen {
			r = refused(Moved)
			return
		}
		r = m.take(c, now)
	})
	return r
}

// Takes says whether the machine would apply c now. It applies what is already due, and nothing of c.
func (m *Core) Takes(c Command) bool {
	var ok bool
	c = owned(c)
	m.submit(func() {
		now := m.now()
		m.drain(now)
		if tx, _ := m.run(c, now); tx != nil {
			ok = true
			m.release(tx)
		}
	})
	return ok
}

// A Hook runs beside the machine for one controller, on its writer: it is asked before the machine takes a command of
// the controller's, told of every command and transition the machine took, and shown each step once readers see it. It
// never calls the machine, and applies a command only through what Took gives it, finitely many: a cascade of landings
// ends only once every hook stops applying.
type Hook interface {
	// Take says which of asked, by their places, the machine is to leave undone and answer as applied: the one command that
	// the controller gave, or each act of its Together in turn, all of which the machine would take. It only answers, and
	// changes nothing that the hook holds, for the machine may yet refuse what is left of a Together, and then does none of
	// it. commit does what the answer comes to for the hook, and may be nil. It is called once the command is taken, before
	// Took is told of any of it, and never where it is refused.
	Take(asked []Asked, at time.Time) (declined []int, commit func())
	// Took is told of each command and transition the machine took at at, a command that changed nothing included,
	// every key it set, which it may read until it returns, and the machine as it left it. A tick straight after another
	// sets only the signals that nothing but time changes. apply applies a command at once, as from its source and at the
	// same instant, before any other; no reader sees the machine between c and what apply lands. An act of a Together is
	// told of once all of them are done.
	Took(c Command, at time.Time, targets []statekey.Key, truth Instant, apply func(Command) Result)
	// Shown is told once readers see the machine as the writer's step left it, so that what the hook shows of what it
	// changed in the step is never seen apart from the machine.
	Shown()
}

// Asked is a command that a hook is asked of: what it would change, which the hook may keep, and every key it would set,
// changed or not, which it may read until Take returns, and no later.
type Asked struct {
	Command
	Changes []Change
	Targets []statekey.Key
}

// Hook has h run beside the machine for the controller id, before any command of the controller's it takes after.
func (m *Core) Hook(id string, h Hook) {
	m.submit(func() {
		if m.hooks.by == nil {
			m.hooks.by = map[string]Hook{}
		}
		m.hooks.by[id] = h
	})
}

// Events follows Machine; a batch read is a copy.
func (m *Core) Events(after uint64) ([]Batch, <-chan struct{}, bool) {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	i, _ := slices.BinarySearchFunc(m.pub.hist, after, func(b Batch, seq uint64) int {
		if b.Last() <= seq {
			return -1
		}
		return 1
	})
	out := slices.Clone(m.pub.hist[i:])
	for j := range out {
		out[j].Cause = owned(out[j].Cause)
		out[j].Events = slices.Clone(out[j].Events)
	}
	return out, m.pub.more, m.pub.dropped <= after
}

// ClockAt follows Machine.
func (m *Core) ClockAt(computer string, at time.Time) time.Duration {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	return m.pub.clocks.At(computer, at, stamped{view: m.pub.cur.Load()})
}

// LastChange follows Machine.
func (m *Core) LastChange(key statekey.Key) uint64 {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	return m.pub.changed[key]
}

// Stop stops the writer: every later command and restore is refused, no transition is applied, no host runs, every
// channel Events, Output, Running and Settled handed out is closed, and they hand out none.
func (m *Core) Stop() {
	m.w.stop.Do(func() { close(m.w.quit) })
	<-m.w.done
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	if m.pub.more != nil {
		close(m.pub.more)
		close(m.pub.restMore)
		m.pub.more, m.pub.restMore = nil, nil
		for _, c := range m.computers {
			close(c.out.more)
			close(c.run.changed)
			c.out.more, c.run.on, c.run.changed = nil, false, nil
		}
	}
}

func weight(b Batch) int {
	n := 0
	for _, e := range b.Events {
		n += len(e.Key) + len(e.Value.Text)
	}
	return n
}

// submit queues f for the writer and waits for it. A false answer means the writer has stopped and f did not
// run: once the writer takes f it always finishes it.
func (m *Core) submit(f func()) bool {
	j := &job{run: f, done: make(chan struct{})}
	select {
	case m.w.jobs <- j:
		<-j.done
		return true
	case <-m.w.quit:
		return false
	}
}

func (m *Core) loop() {
	defer close(m.w.done)
	for {
		select {
		case j := <-m.w.jobs:
			j.run()
			m.flush()
			close(j.done)
		case <-m.w.quit:
			m.disarm()
			if m.sched.ticker != nil {
				m.sched.ticker.Stop()
			}
			return
		}
	}
}

// savable says whether a snapshot can hold text: Restore reads no longer text, nor any not UTF-8.
func savable(text string) bool { return len(text) <= maxText && utf8.ValidString(text) }

// now is the machine's instant: the clock's, or the one it stands still at while at rest.
func (m *Core) now() time.Time {
	if !m.sched.still.IsZero() {
		return m.sched.still
	}
	return m.clk.Now()
}

// fire is every timer's callback. At rest it does nothing, since what ends the rest catches up.
func (m *Core) fire() {
	m.submit(func() {
		if m.sched.still.IsZero() {
			m.catchUp()
		}
	})
}

// catchUp applies every transition and tick due by now, then arms the timers again, so one that fired early is not lost.
func (m *Core) catchUp() {
	m.sched.stale = true
	m.drain(m.clk.Now())
	if m.ticking() {
		m.armTick()
	}
}

// Resume ends the rest SaveAtRest left m in, for a machine that nothing replaced after all: what fell due meanwhile is
// applied now, each at its own instant. A machine that is not at rest goes on as it was.
func (m *Core) Resume() {
	m.submit(func() {
		m.sched.still = time.Time{}
		m.catchUp()
	})
}

func (m *Core) disarm() {
	for _, t := range m.sched.timers {
		t.Stop()
	}
	m.sched.timers = nil
}

// arm replaces the timers with one per scheduled transition. It runs on the writer, so fire must never run inside the
// arming, even for a transition already due: it would wait on the writer from the writer.
func (m *Core) arm() {
	m.disarm()
	for _, p := range m.sched.due {
		m.sched.timers = append(m.sched.timers, m.clk.AfterFuncAt(p.Due, m.fire))
	}
}

// drain applies, one batch each, every transition and tick due by now, by due time and then computer; a
// transition due at a tick's instant applies first, so the tick samples what it left. It arms the timers for the
// schedule it leaves as it returns, so none is ever armed for a transition it applies itself.
func (m *Core) drain(now time.Time) {
	next, drains := m.sched.next, m.sched.drains
	m.sched.drains = true
	defer func() {
		m.sched.drains = drains
		if !drains && m.sched.stale {
			m.sched.stale = false
			m.arm()
		}
		if !m.sched.next.Equal(next) {
			m.armTick()
		}
	}()
	for {
		due := len(m.sched.due) > 0 && !m.sched.due[0].Due.After(now)
		if m.ticking() && !m.sched.next.After(now) && (!due || m.sched.next.Before(m.sched.due[0].Due)) {
			m.tick(m.sched.next, now)
			m.sched.next = m.sched.next.Add(time.Second)
			continue
		}
		if !due {
			return
		}
		p := m.sched.due[0]
		tx := m.begin(p.Due)
		tx.sched = slices.Clone(m.sched.due[1:])
		cause := Command{From: Source{Kind: Scheduler}, Act: Power{Computer: p.Target, Op: On}}
		guest := Source{Kind: Computer, ID: p.Target}
		switch p.Event {
		case evProgress:
			cause = Command{From: guest, Act: Progress{Computer: p.Target, State: m.step(tx, p.Due, p.Target)}}
		case evShutdown, evRestart:
			cause = m.requestDue(tx, p.Due, p.Target, p.Event)
		case evAsk: // the BIOS's own act: it boots with no request
			m.unasked(tx, p.Due, p.Target)
			cause = Command{From: guest, Act: Boot{Computer: p.Target}}
		case evApplyDone:
			m.flashed(tx, p.Target)
			cause.Act = Flash{Images: []FlashImage{{Component: p.Target}}}
		case evAlarm:
			tx.raise(statekey.Key(p.Target))
			cause.Act = AlarmDue{statekey.Key(p.Target).Owner()}
		case evInstall:
			m.installed(tx, p.Due, p.Target)
			cause = Command{From: guest, Act: Reset{Target: p.Target, Class: HostReset}}
		case "power-off":
			m.end(tx, p.Due, p.Target, p.Event)
			cause.Act = Power{Computer: p.Target, Op: Off}
		case string(HostReset), string(DCCycle), string(ACCycle):
			m.end(tx, p.Due, p.Target, p.Event)
			cause.Act = Reset{Target: p.Target, Class: ResetClass(p.Event)}
		default:
			tx.as = p.As
			m.end(tx, p.Due, p.Target, p.Event)
		}
		m.relink(tx)
		m.commit(tx, cause, p.Due, now)
	}
}

// commit finishes tx, all of which cause did.
func (m *Core) commit(tx *txn, cause Command, at, now time.Time) {
	m.did(tx, cause)
	tx.changes = tx.done[0].changes[:0] // which no one keeps
	m.finish(tx, at, now)
}

// finish publishes what each command that tx did changed as one batch, if it changed anything, and takes its schedule.
func (m *Core) finish(tx *txn, at, now time.Time) {
	for _, d := range tx.done {
		_, ticked := d.cause.Act.(Tick)
		m.samples.same = ticked && !d.crossed // the next tick has readings that go by what is past a limit
		if len(d.changes) == 0 {
			continue
		}
		events := make([]Event, len(d.changes))
		for i, c := range d.changes {
			events[i] = Event{Seq: m.head.seq + uint64(i) + 1, Change: c}
		}
		m.publish(Batch{Cause: d.cause, At: at, Events: events, Crosses: d.left.crosses}, d.left)
	}
	m.lostFeeds, m.first = tx.lostFeeds, tx.first
	if tx.told != nil {
		m.retold(tx.told)
	}
	if m.metal != nil && tx.renewed != nil {
		m.renewMetal(tx.renewed)
	}
	m.reschedule(tx.sched)
	m.console(tx)
	m.number(tx)
	m.numberAsks(tx)
	if len(m.hooks.by) > 0 {
		apply := func(c Command) Result {
			c = owned(c)
			tx, r := m.run(c, at)
			if tx != nil {
				m.finish(tx, at, now)
			}
			return r
		}
		m.hooks.depth++
		for _, d := range tx.done {
			for _, id := range slices.Sorted(maps.Keys(m.hooks.by)) {
				m.hooks.by[id].Took(d.cause, at, d.targets, stamped{m.head, at}, apply)
			}
		}
		m.hooks.depth--
	}
	for len(m.again) > 0 {
		c := m.again[0]
		m.again = m.again[1:]
		m.restart(c, at, now)
	}
	// Readers see a commit once what lands at it has landed, and no later: a step of many commits is held no longer.
	if m.hooks.depth == 0 {
		m.flush()
	}
	m.release(tx)
}

func (m *Core) reschedule(sched []pending) {
	slices.SortFunc(sched, pending.compare)
	if !slices.EqualFunc(m.sched.due, sched, pending.same) {
		m.sched.due = sched
		if m.sched.drains {
			m.sched.stale = true // a timer for a transition the drain goes on to apply would fire off it
		} else {
			m.arm()
		}
	}
}

// compare orders transitions by due time, then computer, then a fixed rank of their events: a POST step, then a
// power request or reset, then the OS acting on a graceful request.
func (p pending) compare(o pending) int {
	return cmp.Or(p.Due.Compare(o.Due), strings.Compare(p.Target, o.Target), rank(p.Event)-rank(o.Event))
}

func rank(ev string) int {
	switch ev {
	case evProgress:
		return 0
	case evShutdown, evRestart:
		return 2
	}
	return 1
}

func (p pending) same(o pending) bool {
	return p.Due.Equal(o.Due) && p.Target == o.Target && p.Event == o.Event && p.As == o.As
}

// unshownBatch is a batch of a step and the machine before it, which the clock history takes the batch against.
type unshownBatch struct {
	Batch
	before *view
}

// publish makes v the machine's state and b its last batch, for the writer alone; flush shows both to readers.
func (m *Core) publish(b Batch, v *view) {
	m.unshown = append(m.unshown, unshownBatch{b, m.head})
	m.head = v
}

// flush shows readers what the writer published and which hosts run, then the hooks what they hold of it, and then gives
// the backends their orders, so that one which reads the machine sees what its order came of.
func (m *Core) flush() {
	if m.metal != nil {
		m.pub.beyond.Store(m.metal.beyond)
	}
	if len(m.unshown) == 0 {
		m.pub.first.Store(m.first) // which show does together with the state it goes with
		m.pub.mu.Lock()
		m.pub.due = m.sched.due
		m.pub.mu.Unlock()
	}
	if len(m.unshown) > 0 {
		m.show()
	} else if rest := m.atRest(); rest != m.pub.rest {
		// A rest that begins or ends with nothing to show is still the change Settled promised its waiters, though no
		// reader of the events is told of it.
		m.pub.mu.Lock()
		m.pub.rest = rest
		close(m.pub.restMore)
		m.pub.restMore = make(chan struct{})
		m.pub.mu.Unlock()
	}
	m.turned()
	for _, id := range slices.Sorted(maps.Keys(m.hooks.by)) {
		m.hooks.by[id].Shown()
	}
	m.dispatch()
}

// show appends the held batches to the history and makes the writer's state the machine's, together, before waking its
// watchers: a reader sees an event and what lands at it never apart. The history drops its oldest batches while it is
// over a limit, but always keeps the last.
func (m *Core) show() {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	for _, h := range m.unshown {
		b := h.Batch
		m.pub.clocks.Take(b, stamped{view: h.before})
		for _, e := range b.Events {
			if e.Gone && e.Key.Class() != statekey.QuantityKey { // the names of settings that come and go have no bound
				delete(m.pub.changed, e.Key)
				continue
			}
			m.pub.changed[e.Key] = e.Seq
		}
		m.pub.hist = append(m.pub.hist, b)
		m.pub.events, m.pub.bytes = m.pub.events+len(b.Events), m.pub.bytes+weight(b)
		n := 0
		over := func() bool {
			return len(m.pub.hist)-n > m.maxHist || m.pub.events > maxHistEvents || m.pub.bytes > maxHistBytes
		}
		for ; n < len(m.pub.hist)-1 && over(); n++ {
			m.pub.events, m.pub.bytes = m.pub.events-len(m.pub.hist[n].Events), m.pub.bytes-weight(m.pub.hist[n])
		}
		if n > 0 {
			m.pub.dropped = m.pub.hist[n-1].Last()
			clear(m.pub.hist[:n])
			m.pub.hist = m.pub.hist[n:]
		}
	}
	clear(m.unshown)
	m.unshown = m.unshown[:0]
	m.pub.first.Store(m.first)
	m.pub.cur.Store(m.head)
	m.pub.due = m.sched.due
	m.pub.rest = m.atRest()
	close(m.pub.more)
	close(m.pub.restMore)
	m.pub.more, m.pub.restMore = make(chan struct{}), make(chan struct{})
}
