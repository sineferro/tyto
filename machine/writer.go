// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
)

var _ Machine = (*Core)(nil)

// Core is the machine of one node: one writer goroutine applies each command and each due transition whole.
//
// A snapshot Save writes, and Restore reads, is one JSON object:
//
//	{"format": 2, "sku": "<id>", "seed": <uint64>, "now": "<RFC 3339>",
//	 "state": {"<key>": {"text": "<text>", "validity": "<validity>"}},
//	 "scheduled": [{"due": "<RFC 3339>", "target": "<computer or component>", "event": "<what the transition ends>"}]}
//
// A transition ends a power request ("power-on", "power-off") or a reset ("host-reset", "dc-cycle", "ac-cycle"),
// moves a POST to its next state ("boot-progress"), or is an OS acting on a graceful request ("shutdown",
// "restart"); its target is the computer. One more ends a firmware apply ("apply-done"), and its target is the
// component, which then holds an applying slot, and no other does. Restore refuses a transition not due after the
// snapshot's instant: a save never holds one.
type Core struct {
	// What the machine is built from, which nothing changes once it is built.
	clk     clock.Clock
	id      string
	hw      *platform.Hardware
	pl      plan
	delays  map[string]Delays
	hosts   map[string]Host
	maxHist int
	seed    uint64

	w   writerLoop // writer.go
	pub published  // writer.go: all that readers see but what computers holds

	// The writer's step (writer.go): the state as of the last batch, which the next step builds on, the batches that readers
	// see once it ends, and the scratch of a committed txn, for the next to take: a tick may set every signal.
	head    *view
	unshown []unshownBatch
	spare   scratch
	samples samples // tick.go

	sched schedule // writer.go
	hooks hookSet  // writer.go
	sig   signals  // tick.go

	computers map[string]*computer // every one of the hardware's
	given     []hostOrder          // the orders of this step, which the backends get once readers see it
	again     []string             // the computers a restart powers on, once the commit that ended their power-off is done
	toTell    []askOf              // the waits of this step, which the BIOS get once readers see it
}

// computer is what the machine keeps of one computer beside its state.
type computer struct {
	att     *attachment // its backend, where one runs its host in place of the timers
	ordered bool        // whether its boot order was written since its last boot was given one
	bios    BIOS        // what its host's start waits for, if it waits
	asks    uint64      // how many such waits it has had
	open    uint64      // the number of the wait that is open, 0 for none
	typed   []byte      // what was typed to its console that its host has not read

	// What readers are shown of it, guarded by published.mu.
	out *output
	run *hostRun
}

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
	cur      atomic.Pointer[view] // the state as readers see it: as of the end of the writer's last step
	mu       sync.Mutex
	hist     []Batch
	events   int    // in hist
	bytes    int    // of the keys and texts in hist
	dropped  uint64 // the last sequence number dropped from hist
	clocks   ClockHistory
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

// pending is a scheduled transition: the end of the request named by Event, of one computer.
type pending struct {
	Due    time.Time
	Target string
	Event  string
}

type job struct {
	run  func()
	done chan struct{}
}

// New returns a machine running cfg.
func New(cfg Config) (*Core, error) {
	m, err := newCore(cfg)
	if err != nil {
		return nil, err
	}
	go m.loop()
	if m.ticking() {
		m.submit(m.armTick)
	}
	return m, nil
}

// newCore is the machine of cfg, with no writer goroutine started.
func newCore(cfg Config) (*Core, error) {
	if cfg.Hardware == nil || cfg.Clock == nil || cfg.History <= 0 {
		return nil, ErrConfig
	}
	if err := checkWords(cfg.Hardware); err != nil {
		return nil, err
	}
	delays := make(map[string]Delays, len(cfg.Delays))
	for id, d := range cfg.Delays {
		d.Resets = maps.Clone(d.Resets)
		delays[id] = d
	}
	hosts := make(map[string]Host, len(cfg.Hosts))
	for id, h := range cfg.Hosts {
		h.Post = slices.Clone(h.Post)
		hosts[id] = h
	}
	m := &Core{clk: cfg.Clock, id: cfg.SKU, hw: cfg.Hardware, delays: delays, hosts: hosts, maxHist: cfg.History,
		seed:      cfg.Seed,
		w:         writerLoop{jobs: make(chan *job), quit: make(chan struct{}), done: make(chan struct{})},
		pub:       published{more: make(chan struct{}), restMore: make(chan struct{})},
		computers: map[string]*computer{}}
	if !m.build() || !savable(cfg.SKU) {
		return nil, ErrConfig
	}
	for id := range m.hw.Computers {
		m.computers[id] = &computer{out: &output{more: make(chan struct{})}}
	}
	for _, id := range cfg.Supplied {
		if _, known := m.hw.Components[id]; !known {
			return nil, ErrConfig
		}
		m.pl.known[Region(id, Supplies)] = struct{}{}
	}
	for k := range m.pl.known {
		if !savable(string(k)) {
			return nil, ErrConfig
		}
	}
	vals := maps.Clone(cfg.State)
	if vals == nil {
		vals = map[Key]Value{}
	}
	for _, k := range m.pl.regions {
		if _, ok := vals[k]; !ok && k != UnitPower {
			vals[k] = m.pl.start[k]
		}
	}
	// A start that gives a link no set width takes the width it shows as set, as a capture shows it, or else its width.
	for id, l := range m.pl.links {
		set, shown := Region(id, LinkSet), Region(id, LinkWidth)
		if _, ok := vals[set]; !ok {
			vals[set] = Value{Text: strconv.Itoa(l.width), Validity: Valid}
			if v, ok := vals[shown]; ok {
				vals[set] = v
			}
		}
		if _, ok := vals[shown]; !ok {
			vals[shown] = Value{Text: m.shown(func(k Key) (Value, bool) { v, ok := vals[k]; return v, ok }, id),
				Validity: Valid}
		}
	}
	if !m.signals(vals) {
		return nil, ErrConfig
	}
	if err := m.counters(); err != nil {
		return nil, err
	}
	if err := m.clearings(vals); err != nil {
		return nil, err
	}
	quantities := 0
	for k, v := range vals {
		p := k.parts()
		if p.class == 0 || !savable(v.Text) || p.class == FaultKey && (p.name == FaultDark || p.name == FaultFallback) {
			return nil, ErrConfig
		}
		if p.class == QuantityKey {
			quantities++
			m.pl.known[k] = struct{}{}
		}
	}
	if quantities > maxQuantities || len(vals)+len(m.hw.Computers) > maxEntries || !m.check(vals, nil) ||
		!m.steady(vals, nil, nil) || !m.flashing(vals, nil) {
		return nil, ErrConfig
	}
	if !m.replaceable(vals) {
		return nil, fmt.Errorf("%w: %w", ErrConfig, ErrUnreplaceable)
	}
	m.head = m.sig.lay.view(0, vals)
	m.pub.cur.Store(m.head)
	m.pub.rest = m.atRest()
	for id, c := range m.computers {
		c.run = &hostRun{m.running(id), make(chan struct{})}
	}
	return m, nil
}

// stamped is a view read at one instant of the clock.
type stamped struct {
	*view
	now time.Time
}

func (s stamped) Now() time.Time { return s.now }

// View is the machine now: the current view, dated by the clock at this read and not by its last batch.
func (m *Core) View() Instant { return stamped{m.pub.cur.Load(), m.clk.Now()} }

// State is the machine now, as View is, and every key it holds, in order.
func (m *Core) State() (Instant, []Change) {
	now := stamped{m.pub.cur.Load(), m.clk.Now()}
	var held []Change
	for k, v := range now.all() {
		held = append(held, Change{Key: k, Value: v})
	}
	slices.SortFunc(held, func(a, b Change) int { return cmp.Compare(a.Key, b.Key) })
	return now, held
}

func (m *Core) Do(c Command) Result {
	var r Result
	c = owned(c)
	if !m.submit(func() { r = m.apply(c) }) {
		return Result{Outcome: Invalid}
	}
	return r
}

// DoSeen is Do for an order its caller decided on seen, the power it read of computer. Where the computer's power, once
// every transition due by now is applied, is no longer seen, it refuses c with the constraint Moved and changes nothing, so
// that the caller reads the machine again and decides anew; else it applies c at that same instant.
func (m *Core) DoSeen(c Command, computer, seen string) Result {
	r := Result{Outcome: Invalid}
	c = owned(c)
	m.submit(func() {
		now := m.now()
		m.drain(now)
		if m.head.text(Region(computer, PowerRegion)) != seen {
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
	// Take says whether the machine commits c, a command of the controller's that it would take: changes are what it
	// would change and targets every key it would set, changed or not. False answers c as applied and commits nothing.
	// Take and Took may read targets until they return, and no later.
	Take(c Command, changes []Change, targets []Key, at time.Time) bool
	// Took is told of each command and transition the machine took at at, a command that changed nothing included,
	// every key it set, and the machine as it left it. A tick straight after another sets only the signals that nothing
	// but time changes. apply applies a command at once, as from its source and at the same instant, before any other; no
	// reader sees the machine between c and what apply lands.
	Took(c Command, at time.Time, targets []Key, truth Instant, apply func(Command) Result)
	// Shown is told once readers see the machine as the writer's step left it, so that what the hook shows of what it
	// changed in the step is never seen apart from the machine.
	Shown()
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
		if lastSeq(b) <= seq {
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

func lastSeq(b Batch) uint64 { return b.Events[len(b.Events)-1].Seq }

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
		case "power-off":
			m.end(tx, p.Due, p.Target, p.Event)
			cause.Act = Power{Computer: p.Target, Op: Off}
		case string(HostReset), string(DCCycle), string(ACCycle):
			m.end(tx, p.Due, p.Target, p.Event)
			cause.Act = Reset{Target: p.Target, Class: ResetClass(p.Event)}
		default:
			m.end(tx, p.Due, p.Target, p.Event)
		}
		m.commit(tx, cause, p.Due, now)
	}
}

// commit publishes what tx changed as one batch, if it changed anything, and takes its schedule. What tx
// changed may change which signals are valid, so their validity is taken again inside the same batch.
func (m *Core) commit(tx *txn, cause Command, at, now time.Time) {
	if tx.cause.Act != nil {
		cause = tx.cause
	}
	_, m.samples.same = cause.Act.(Tick)
	old := m.head
	changes, slots := m.diff(tx, old, tx.changes, tx.slotted)
	tx.changes, tx.slotted = changes[:0], slots[:0]
	if len(changes) > 0 {
		events := make([]Event, len(changes))
		for i, c := range changes {
			events[i] = Event{Seq: old.seq + uint64(i) + 1, Change: c}
		}
		m.publish(Batch{Cause: cause, At: at, Events: events}, old.next(old.seq+uint64(len(changes)), changes, slots))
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
				m.commit(tx, c, at, now)
			}
			return r
		}
		m.hooks.depth++
		for _, id := range slices.Sorted(maps.Keys(m.hooks.by)) {
			m.hooks.by[id].Took(cause, at, tx.order, stamped{m.head, at}, apply)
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

// release keeps tx's scratch, its slot cells cleared, for the next txn: tx is done with once committed.
func (m *Core) release(tx *txn) {
	for _, s := range tx.place {
		if s >= 0 {
			tx.slots[s] = slotCell{}
		}
	}
	tx.order, tx.place = tx.order[:0], tx.place[:0]
	m.spare, tx.scratch = tx.scratch, scratch{}
}

// diff appends to changes what tx changes of the view old, in the order it set the keys, once the validity of the signals
// is taken again for what it changed, and to slots the slot of each change, or -1 for a key outside them.
func (m *Core) diff(tx *txn, old *view, changes []Change, slots []int) ([]Change, []int) {
	if !tx.again {
		m.revalidate(tx)
	}
	for i := range tx.order {
		if c, ok := tx.change(i, old); ok {
			changes, slots = append(changes, c), append(slots, tx.place[i])
		}
	}
	return changes, slots
}

// change is what the i-th key tx set changes of old, if anything.
func (t *txn) change(i int, old *view) (Change, bool) {
	k := t.order[i]
	var c cell
	var was Value
	var had bool
	if s := t.place[i]; s >= 0 {
		c = t.slots[s].cell
		was, had = old.slot(s)
	} else {
		c = t.over[k]
		was, had = old.vals[k]
	}
	if c.gone {
		return Change{Key: k, Gone: true}, had
	}
	return Change{Key: k, Value: c.v}, !had || was != c.v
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
	return p.Due.Equal(o.Due) && p.Target == o.Target && p.Event == o.Event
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
			m.pub.dropped = lastSeq(m.pub.hist[n-1])
			clear(m.pub.hist[:n])
			m.pub.hist = m.pub.hist[n:]
		}
	}
	clear(m.unshown)
	m.unshown = m.unshown[:0]
	m.pub.cur.Store(m.head)
	m.pub.rest = m.atRest()
	close(m.pub.more)
	close(m.pub.restMore)
	m.pub.more, m.pub.restMore = make(chan struct{}), make(chan struct{})
}

// txn is one command's working copy: nothing reaches the machine until it commits.
type txn struct {
	scratch
	at    time.Time // the instant the command or transition applies at
	base  *view
	over  map[Key]cell // what it sets outside the slots
	again bool         // whether it is a tick straight after another, which leaves the validity of every signal as it sets it
	sched []pending

	wrote    ConsoleWrite // what a host writes to its console
	unread   []string     // the computers whose hosts lose what was typed to them
	orders   []hostOrder  // what the backends of computers are told, once it commits
	ordered  []string     // the computers whose boot order it writes, other than by their guests' word
	ending   string       // the computer whose power-off request ends in it, while it does
	asking   []string     // the computers whose start it holds for a BIOS
	answered []string     // the computers whose hold it ends
	cause    Command      // what the batch is caused by in place of the command that made it, when that has one
}

// scratch is what a txn uses that the next can use again, so nothing keeps any of it past the txn.
type scratch struct {
	slots []slotCell // what it sets in the slots, by slot, once it sets any
	order []Key
	place []int // by place in order, the key's slot, or -1 for one outside them

	changes    []Change // what diff makes, for commit alone
	slotted    []int
	own, valid []Validity // what validities makes
}

type cell struct {
	v    Value
	gone bool
}

type slotCell struct {
	cell
	set bool
}

func (m *Core) begin(at time.Time) *txn {
	tx := &txn{at: at, base: m.head, scratch: m.spare, sched: slices.Clone(m.sched.due)}
	m.spare = scratch{}
	return tx
}

func (t *txn) get(k Key) (Value, bool) {
	if i, ok := t.base.lay.ix[k]; ok {
		return t.slot(i)
	}
	if c, ok := t.over[k]; ok {
		return c.v, !c.gone
	}
	v, ok := t.base.vals[k]
	return v, ok
}

func (t *txn) slot(i int) (Value, bool) {
	if t.slots != nil && t.slots[i].set {
		return t.slots[i].v, !t.slots[i].gone
	}
	return t.base.slot(i)
}

func (t *txn) text(k Key) string {
	v, _ := t.get(k)
	return v.Text
}

func (t *txn) set(k Key, c cell) {
	if i, ok := t.base.lay.ix[k]; ok {
		t.setSlot(i, c)
		return
	}
	if _, ok := t.over[k]; !ok {
		t.order, t.place = append(t.order, k), append(t.place, -1)
	}
	if t.over == nil {
		t.over = map[Key]cell{}
	}
	t.over[k] = c
}

func (t *txn) setSlot(i int, c cell) {
	if t.slots == nil {
		t.slots = make([]slotCell, len(t.base.lay.keys))
	}
	if !t.slots[i].set {
		t.order, t.place = append(t.order, t.base.lay.keys[i]), append(t.place, i)
	}
	t.slots[i] = slotCell{c, true}
}

func (t *txn) put(k Key, text string) { t.set(k, cell{v: Value{Text: text, Validity: Valid}}) }

func (t *txn) drop(k Key) { t.set(k, cell{gone: true}) }

// putOrDrop has k hold text, or nothing where that is empty.
func (t *txn) putOrDrop(k Key, text string) {
	if text == "" {
		t.drop(k)
	} else {
		t.put(k, text)
	}
}

// clear drops k where it is held: a key dropped is one that the transaction set, whether it was held or not.
func (t *txn) clear(k Key) {
	if _, ok := t.get(k); ok {
		t.drop(k)
	}
}

// scheduled is where the transition ev of target is in the schedule, -1 where it has none.
func (t *txn) scheduled(target, ev string) int {
	return slices.IndexFunc(t.sched, func(p pending) bool { return p.Target == target && p.Event == ev })
}

// cancel takes the transition ev of target off the schedule.
func (t *txn) cancel(target, ev string) {
	t.sched = slices.DeleteFunc(t.sched, func(p pending) bool { return p.Target == target && p.Event == ev })
}

// keys are the keys of one class that owner holds, sorted.
func (t *txn) keys(class KeyClass, owner string) []Key {
	var out []Key
	of := func(k Key) bool {
		p := k.parts()
		return p.class == class && p.owner == owner
	}
	// Every caller lists a class before it sets any key of it, but a key the txn has set must still come from what it
	// set, once, and not at all once dropped, or keys would answer differently by where in a command it is called.
	for k := range t.base.all() {
		if of(k) && !slices.Contains(t.order, k) {
			out = append(out, k)
		}
	}
	for _, k := range t.order {
		if _, ok := t.get(k); ok && of(k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// Save writes the machine as a snapshot, between commands, once every transition due by now is applied. with, if
// given, runs between the same commands, so that what it reads of the hooks is of the same instant.
func (m *Core) Save(w io.Writer, with func()) error { return m.save(w, with, false) }

// SaveAtRest is Save for a machine that another is to replace, and leaves m at rest, whether or not it fails: time stands
// still for it at the snapshot's instant, so that no transition or tick falls due on it that the snapshot holds, and each
// happens once, on the machine that goes on. At rest m answers reads and takes commands as ever, as of that instant; what a
// command changes then is lost with m, or kept where Resume ends the rest. TakeBackends leaves m at rest for good.
func (m *Core) SaveAtRest(w io.Writer, with func()) error { return m.save(w, with, true) }

func (m *Core) save(w io.Writer, with func(), rest bool) error {
	var b []byte
	var err error
	if !m.submit(func() {
		now := m.now()
		m.drain(now)
		if rest {
			m.sched.still = now
		}
		b, err = m.encode(now)
		if with != nil {
			with()
		}
	}) {
		return ErrStopped
	}
	if err != nil {
		return err
	}
	n, err := w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	return err
}
