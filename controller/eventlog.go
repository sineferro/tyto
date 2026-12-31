// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// EventLog is a log the controller grows: Name is its model's, Service its LogService and Entries the collection of
// its entries, as the capture holds them.
type EventLog struct {
	Name, Service, Entries string
	Model                  platform.LogModel
}

// ErrLog is a log or an entry the controller's model does not state, or a log the controller cannot grow.
var ErrLog = errors.New("controller: a log or an entry its model does not state")

// ErrLogEntry is an entry that the model of the log it is for does not state, or that is written from a change of the machine,
// of which an act has none.
var ErrLogEntry = errors.New("controller: an entry that the log does not state, or that only a change of the machine can fill")

// ErrNotLogged is an entry a log did not append: it is full and stops, or its controller is down.
var ErrNotLogged = errors.New("controller: the log appended nothing")

// AppendedEntry is one entry a log appended: its id, the entry of the model it is, or the Record that a client of IPMI gave in
// place of one, and when, on the controller's clock. Of is what it says of an alarm, nil for one that
// says the same whatever appends it.
type AppendedEntry struct {
	ID     int
	Entry  string
	At     time.Time
	Record *sel.Record
	Of     *AlarmEntry
}

// SavedLog is one log as a snapshot keeps it: how many of its captured entries it still holds, the newest of them, the
// id it appends next, and the entries it appended, oldest first; and of the system event log of IPMI what Get SEL Info
// tells beside them.
type SavedLog struct {
	Name     string
	Captured int
	Next     int
	Entries  []AppendedEntry
	History  *LogHistory
}

// LogHistory is when an entry that has a record was last added to a log and when the log was last cleared, zero for never, and
// whether it has dropped an event since then, as it was full.
type LogHistory struct {
	Added, Erased time.Time
	Overflow      bool
}

// logbook is a controller's grown logs, and the event service that sends what they append. Safe for concurrent use.
type logbook struct {
	m   machine.Machine
	clk clock.Clock
	// clock is the controller's, which its entries are dated on.
	clock *wallClock

	mu   sync.Mutex
	seq  uint64        // the last machine event the logs took
	rtc  time.Duration // the offset of the machine clock as of seq
	logs []*grown
	sent *sender // nil where the controller sends no events
	seen alarms
	stop context.CancelFunc // ends what follows the machine for the controller; nil until it follows
	ctx  context.Context    // and what tells that it ended

	// The controller is down while it is booting until until, crashed, or without power: what the machine does
	// meanwhile is lost to it. While it is held, the logs take nothing until it is released, which says whether it lost
	// its power meanwhile.
	held, booting, crashed, unlit, out bool
	absent                             statekey.Key // of the part that the controller is, which has no power while it is out
	until                              time.Time
	restoring                          bool // a restore is under way, whose machine events are no controller's

	// asked is the reset that a client is asking the machine for, and event the event it is to the logs as it begins; no act
	// where none is, or once the logs took it.
	asked machine.Command
	event string
}

// grown is one log as the controller grows it.
type grown struct {
	EventLog
	head     []wire.Header
	shell    []byte            // the collection as captured, its next page unlinked
	dated    []byte            // the service's captured DateTime, whose form an entry's date takes; nil for none
	captured [][]byte          // the members captured, oldest first
	whole    bool              // its collection holds entries whole, not links
	restated map[string][]byte // by path, the captured members that its collection holds in another form than captured
	kept     int               // how many of captured the log still holds, the newest of them
	added    []AppendedEntry
	next     int
	first    int // the id the log appends first, as composed
	history  LogHistory
	sel      *recorded // what makes it the system event log of IPMI, nil for any other
}

// states says whether the model of g has the entry that a is, where a does not say it by itself.
func (g *grown) states(a AppendedEntry) bool {
	e, ok := g.Model.Entries[a.Entry]
	return a.Record != nil || a.Of != nil || ok && !e.Templated()
}

// newLogbook is the logs w names, each starting with its members captured, through its captured pages, and the event
// service that sends what they append; nil where w names none. It refuses a log whose entries the capture does not
// hold.
func (s *Sim) newLogbook(w *Writes) (*logbook, error) {
	if w == nil || len(w.Logs) == 0 {
		if w != nil && w.Events != nil {
			return nil, ErrLog
		}
		return nil, nil
	}
	snap := s.m.View()
	b := &logbook{m: s.m, clk: s.clk, clock: s.clock, seq: snap.Seq(), rtc: s.clock.offset(snap), absent: s.out,
		unlit: acOff(snap), out: holds(snap, s.out), seen: alarms{Alarms: w.Alarms}}
	b.seen.look(snap)
	for _, l := range w.Logs {
		res, ok := s.src.Captured(l.Entries)
		if !ok || res.Status/100 != 2 || !jsondoc.IsObject(res.Body) {
			return nil, ErrLog
		}
		items, paged := s.chain(l.Entries)
		if !paged {
			items = memberItems(res.Body)
		}
		// Oldest first, as a ring drops them: a capture that lists them newest first is turned round, so that an entry of
		// an id that is no number keeps its place. The log lists them as captured until it changes.
		if newestFirst(items) {
			slices.Reverse(items)
		}
		g := &grown{EventLog: l, head: untagged(res.Header), shell: withoutMember(res.Body, linkName), captured: items}
		if svc, ok := s.src.Captured(l.Service); ok && svc.Status/100 == 2 {
			if v, err := jsondoc.Locate(svc.Body, "/DateTime"); err == nil {
				g.dated = svc.Body[v.Start:v.End]
			}
		}
		s.stateMembers(g)
		g.first = highestID(items, nil) + 1
		g.reset()
		b.logs = append(b.logs, g)
	}
	if w.Events != nil {
		b.sent = newSender(s, w.Events)
	}
	return b, nil
}

// stateMembers settles which form the members of g's collection have, that of its model or of what was captured, and puts the
// captured ones of the other form in it: one whose entry was not captured by itself stays as it is.
func (s *Sim) stateMembers(g *grown) {
	link := func(item []byte) bool { _, ok := redfish.Reference(item); return ok }
	g.whole = g.Model.Members == platform.LogWhole ||
		g.Model.Members == "" && slices.ContainsFunc(g.captured, func(it []byte) bool { return !link(it) })
	if g.Model.Members == "" {
		return
	}
	g.restated = map[string][]byte{}
	for _, it := range g.captured {
		if link(it) != g.whole {
			continue
		}
		p := memberID(it)
		res, ok := s.src.Captured(p)
		if !ok || res.Status/100 != 2 || !jsondoc.IsObject(res.Body) {
			continue
		}
		g.restated[p] = res.Body
		if !g.whole {
			g.restated[p] = ref(p)
		}
	}
}

// reset has g hold what was captured, as composed.
func (g *grown) reset() {
	g.kept, g.added, g.next = min(len(g.captured), g.Model.Capacity), nil, g.first
	g.history = LogHistory{Added: g.sel.newest(g.kept)}
}

// empty has g hold nothing, as of at.
func (g *grown) empty(at time.Time) {
	g.kept, g.added, g.history = 0, nil, LogHistory{Added: g.history.Added, Erased: at}
}

// newestFirst says whether items list their numeric ids from the highest: the first of them is above the last.
func newestFirst(items [][]byte) bool {
	var ids []int
	for _, it := range items {
		if id := idOf(it); id > 0 {
			ids = append(ids, id)
		}
	}
	return len(ids) > 1 && ids[0] > ids[len(ids)-1]
}

// highestID is the highest numeric id of the members items and of the entries added, 0 for none.
func highestID(items [][]byte, added []AppendedEntry) int {
	n := 0
	for _, it := range items {
		n = max(n, idOf(it))
	}
	for _, a := range added {
		n = max(n, a.ID)
	}
	return n
}

// idOf is the numeric id of a member, 0 for none.
func idOf(item []byte) int {
	id, err := strconv.Atoi(lastSegment(memberID(item)))
	if err != nil {
		return 0
	}
	return id
}

// lastSegment is the last segment of a path.
func lastSegment(p string) string {
	p = strings.TrimSuffix(p, "/")
	return p[strings.LastIndexByte(p, '/')+1:]
}

// sync has the logs take what the machine did, as take does, and the controller come up where its boot has ended by now. It
// requires b.mu held.
func (b *logbook) sync() <-chan struct{} {
	more := b.take()
	if !b.held {
		b.up(b.clk.Now())
	}
	return more
}

// take appends the entries the machine's events since the last it took name, in order, and sends each, where the
// controller is up as each happens. Where the machine dropped those events from its history, or a restore is under way,
// the logs take none of them. It gives the channel the machine closes once it has more, nil once it never will. It
// requires b.mu held, and the machine's writer may be waiting for that: nothing done with b.mu held may wait for the writer.
func (b *logbook) take() <-chan struct{} {
	batches, more, whole := b.m.Events(b.seq)
	if b.held {
		return more
	}
	if !whole || b.restoring {
		snap := b.m.View()
		b.seq, b.rtc = snap.Seq(), b.clock.at(b.until).machine
		b.unlit, b.out = acOff(snap), holds(snap, b.absent)
		b.seen.look(snap)
		b.up(b.clk.Now())
		b.rtc = b.clock.offset(snap)
		return more
	}
	for _, bt := range batches {
		b.up(bt.At)
		b.seen.pass(bt.Events)
		for _, ev := range bt.Events {
			if ev.Seq <= b.seq {
				continue
			}
			if b.asked.Act != nil && bt.Cause == b.asked {
				b.began(bt.At)
			}
			switch ev.Key {
			case statekey.UnitPower:
				b.unlit = !ev.Gone && ev.Value.Text == statekey.ACOff
			case b.absent:
				b.out = !ev.Gone
			}
			if rtc, set := machine.ClockOffsetIn(ev, b.clock.computer()); set {
				b.rtc = rtc
			}
			if c, told := b.seen.follow(ev); told && !b.down() {
				b.tells(ev.Key.Owner(), c, ev.Seq, bt.At, false)
			}
			b.seq = ev.Seq
		}
	}
	return more
}

// asks has the logs take the start of reset, which a client asks the machine for next, as event: after what the machine did
// before it and ahead of what it does. answered must follow with the machine's answer.
func (b *logbook) asks(reset machine.Command, event string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	b.asked, b.event = reset, event
}

// answered has the logs take r, the answer to the reset asked for: that it was skipped, or that it began where the machine has no
// event of it, as the controller is told that one is done which a desync keeps from the machine.
func (b *logbook) answered(r machine.Result) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	now := b.clk.Now()
	switch {
	case r.Outcome != machine.Applied:
	case r.Constraint == machine.Skipped && !b.down():
		b.fire(platform.LogCycleSkipped, now)
	case r.Constraint == "" && b.asked.Act != nil:
		b.began(now)
	}
	b.asked = machine.Command{}
}

// began appends what the start of the reset asked for names, at at, once. It requires b.mu held.
func (b *logbook) began(at time.Time) {
	b.asked = machine.Command{}
	if !b.down() {
		b.fire(b.event, at)
	}
}

func (b *logbook) down() bool { return b.booting || b.crashed || b.unlit || b.out }

// up brings the controller up once its boot has ended by at, where it has power: the entries its reset names append, then those
// that stand for what the machine holds, dated as its boot ended, and its subscriptions are pushed to again. It requires b.mu
// held.
func (b *logbook) up(at time.Time) {
	if !b.booting || b.crashed || b.unlit || b.out || at.Before(b.until) {
		return
	}
	b.booting = false
	b.fire("controller-reset", b.until)
	for _, fact := range slices.Sorted(maps.Keys(b.seen.stand)) {
		b.tells(fact.Owner(), b.seen.change(fact, b.seen.stand[fact], false), b.seq, b.until, true)
	}
	if b.sent != nil {
		b.sent.resume()
	}
}

// rebooted takes the controller down for its boot until until: its pushes stop, what waits for them with them, and its
// streams end. It comes up as the first machine event after until, or the node clock reaching it, finds. One held
// takes what the machine did meanwhile once released, as booting: it lost its power, and with it those events.
func (b *logbook) rebooted(until time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	b.booting, b.until = true, until
	b.halt()
	// Woken before it looks, so that an until that passes between the two is not missed.
	b.wakeAt(until)
	b.up(b.clk.Now())
}

// unsubscribe leaves the subscriptions captured alone.
func (b *logbook) unsubscribe() {
	if b == nil || b.sent == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent.dropped()
}

// boots has the logs be of a controller that is booting until until, as one already under way.
func (b *logbook) boots(until time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.booting, b.until = true, until
	b.mu.Unlock()
	b.wakeAt(until)
}

// wakeAt has the logs look at the machine once the node clock reaches at, so that a controller that comes up then
// sends what it appends without waiting for the machine to move.
func (b *logbook) wakeAt(at time.Time) {
	if at.After(b.clk.Now()) {
		b.clk.AfterFuncAt(at, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.sync()
		})
	}
}

// hold has the logs take nothing until release.
func (b *logbook) hold() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	b.held = true
}

// release has the logs take what the machine did while the controller was held.
func (b *logbook) release() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held = false
	b.sync()
}

// halt stops the pushes, dropping what waits for them, and ends the streams. It requires b.mu held.
func (b *logbook) halt() {
	if b.sent != nil {
		b.sent.halt()
	}
}

// fire appends the entries a controller's own event names, at at. It requires b.mu held.
func (b *logbook) fire(event string, at time.Time) {
	for _, g := range b.logs {
		b.fireAt(g, event, at)
	}
}

// fireAt is fire for g alone.
func (b *logbook) fireAt(g *grown, event string, at time.Time) {
	for _, name := range slices.Sorted(maps.Keys(g.Model.Entries)) {
		if slices.ContainsFunc(g.Model.Entries[name].On, func(t platform.LogTrigger) bool { return t.Event == event }) {
			b.append(g, AppendedEntry{Entry: name}, at)
		}
	}
}

// tell is the controller's time at at, with the machine clock as the logs have followed it: what happened ahead of a set of
// the RTC is dated by the clock as it was, at the instant of the set too. It requires b.mu held.
func (b *logbook) tell(at time.Time) time.Time {
	r := b.clock.held()
	if !at.Before(r.set) {
		r.machine = b.rtc
	}
	return r.tell(at)
}

// append appends a to g at at on the node's clock, dropping its oldest where it wraps when full, and sends it; it reports
// false where g stops when full and is. It requires b.mu held.
func (b *logbook) append(g *grown, a AppendedEntry, at time.Time) bool {
	if g.kept+len(g.added) >= g.Model.Capacity {
		if g.Model.Full != "wrap" {
			g.history.Overflow = true
			return false
		}
		if g.kept > 0 {
			g.kept--
		} else {
			g.added = g.added[1:]
		}
	}
	a.ID, a.At = g.next, b.tell(at)
	g.next++
	if _, ok := g.record(a); ok {
		g.history.Added = a.At
	}
	g.added = append(g.added, a)
	if b.sent != nil && !g.Model.Unsent {
		b.sent.send(g, a)
	}
	return true
}

// AppendLog appends the entry its model names entry to the log named log, as an operator's act, with no cause: ErrLog
// where the model does not state the log, ErrLogEntry where the log does not state the entry or states one that only a change
// of the machine can fill, and ErrNotLogged where the log appends nothing.
func (s *Sim) AppendLog(log, entry string) error {
	if s.book == nil {
		return ErrLog
	}
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	g := b.named(log)
	if g == nil {
		return ErrLog
	}
	if e, ok := g.Model.Entries[entry]; !ok || e.Templated() {
		return ErrLogEntry
	}
	if b.down() || !b.append(g, AppendedEntry{Entry: entry}, s.clk.Now()) {
		return ErrNotLogged
	}
	return nil
}

// clear empties the log whose service is at service; its ids go on.
func (b *logbook) clear(service string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	for _, g := range b.logs {
		if g.Service == service {
			b.cleared(g)
		}
	}
}

// cleared empties g as a client's clear does, and appends what its model states for one. It requires b.mu held.
func (b *logbook) cleared(g *grown) {
	now := b.clk.Now()
	g.empty(b.tell(now))
	b.fireAt(g, platform.LogCleared, now)
}

// FirmwareChanged empties each log whose model says a change of the controller's own firmware does, its ids started
// again, as the controller's restart on its new firmware finds it. It must not be called from within a request.
func (s *Sim) FirmwareChanged() {
	if s.book == nil {
		return
	}
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	for _, g := range s.book.logs {
		if g.Model.FirmwareClears {
			g.empty(s.clock.tell(s.book.clk.Now()))
			g.next = 1
		}
	}
}

// logAt is the log whose entries are at p, or the one p is an entry of; nil for neither.
func logAt(logs []*grown, p string) (g *grown, member bool) {
	p = strings.TrimSuffix(p, "/")
	for _, g := range logs {
		switch {
		case p == g.Entries:
			return g, false
		case strings.HasPrefix(p, g.Entries+"/") && !strings.Contains(p[len(g.Entries)+1:], "/"):
			return g, true
		}
	}
	return nil, false
}

// grownAt is the answer a grown log, or a collection of certificates, gives at p as of view, as resourceOf gives it.
func (s *Sim) grownAt(p string, view View) (res Resource, held, mine bool) {
	if res, held, mine := s.certificatesAt(p, view); mine {
		return res, held, true
	}
	if m := s.remembered(view); m != nil {
		return resourceOf(m.logs, p)
	}
	b := s.book
	if b == nil {
		return Resource{}, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	return resourceOf(b.logs, p)
}

// resourceOf is the answer a grown log of logs gives at p: its collection, an entry it appended, or for a member captured,
// whether it holds it still. Where it holds what was captured, the capture answers: a collection as it was, and a
// member it holds. mine is false for a path of no grown log.
func resourceOf(logs []*grown, p string) (res Resource, held, mine bool) {
	g, member := logAt(logs, p)
	if g == nil {
		return Resource{}, false, false
	}
	head := slices.Clone(g.head)
	if !member {
		if g.kept == len(g.captured) && len(g.added) == 0 && len(g.restated) == 0 {
			return Resource{}, true, true // as captured, its pages too
		}
		items := slices.Clone(g.captured[len(g.captured)-g.kept:])
		if len(g.restated) > 0 {
			for i, it := range items {
				if in, ok := g.restated[memberID(it)]; ok {
					items[i] = in
				}
			}
		}
		for _, a := range g.added {
			if g.whole {
				items = append(items, g.entry(a))
			} else {
				items = append(items, ref(g.entryPath(a.ID)))
			}
		}
		return Resource{Status: http.StatusOK, Header: head, Body: withMembers(g.shell, items)}, true, true
	}
	want := strings.TrimSuffix(p, "/")
	for _, a := range g.added {
		if g.entryPath(a.ID) == want {
			return Resource{Status: http.StatusOK, Header: head, Body: g.entry(a)}, true, true
		}
	}
	if i := slices.IndexFunc(g.captured, func(it []byte) bool { return memberID(it) == want }); i >= 0 {
		return Resource{}, i >= len(g.captured)-g.kept, true
	}
	return Resource{}, false, true
}

// logged is the body grownAt answers at p as of view with in place of the capture, and whether it holds one there; mine is
// false where the capture answers.
func (s *Sim) logged(p string, view View) (body []byte, held, mine bool) {
	g, held, mine := s.grownAt(p, view)
	if !mine || held && g.Status == 0 {
		return nil, false, false
	}
	return g.Body, held, true
}

func (g *grown) entryPath(id int) string { return g.Entries + "/" + strconv.Itoa(id) }

// logEntry is an appended entry as a client reads it.
type logEntry struct {
	ODataID      string   `json:"@odata.id"`
	ODataType    string   `json:"@odata.type"`
	ID           string   `json:"Id"`
	Name         string   `json:"Name"`
	Created      string   `json:"Created"`
	EntryType    string   `json:"EntryType"`
	Severity     string   `json:"Severity"`
	Message      string   `json:"Message"`
	MessageID    string   `json:"MessageId,omitempty"`
	MessageArgs  []string `json:"MessageArgs,omitempty"`
	GeneratorID  string   `json:"GeneratorId,omitempty"`
	SensorType   string   `json:"SensorType,omitempty"`
	SensorNumber *int     `json:"SensorNumber,omitempty"`
	EntryCode    string   `json:"EntryCode,omitempty"`

	OemSensorType string    `json:"OemSensorType,omitempty"`
	Links         *logLinks `json:"Links,omitempty"`
}

type logLinks struct {
	OriginOfCondition map[string]string `json:"OriginOfCondition"`
}

// defaultLogEntryType is the OData type of an appended entry where a log names none.
const defaultLogEntryType = "#LogEntry.v1_15_0.LogEntry"

// entry is a as a client reads it, its date in the form of its service's own.
func (g *grown) entry(a AppendedEntry) []byte {
	m := g.modelOf(a)
	e := logEntry{ODataID: g.entryPath(a.ID), ODataType: cmp.Or(g.Model.Type, defaultLogEntryType),
		ID: strconv.Itoa(a.ID), Name: "Log Entry " + strconv.Itoa(a.ID), Created: g.date(a.At), EntryType: m.EntryType,
		Severity: m.Severity, Message: m.Message, MessageID: m.MessageID, MessageArgs: m.MessageArgs}
	if v := m.Event; v != nil {
		n := v.SensorNumber
		e.GeneratorID, e.SensorType, e.SensorNumber = v.Generator, v.SensorType, &n
		e.EntryCode = map[string]string{"assert": "Assert", "deassert": "Deassert"}[v.Direction]
	}
	if a.Record != nil {
		e.record(*a.Record)
	}
	if a.Of != nil && a.Of.record != nil {
		e.EntryCode = a.Of.record.Event().EntryCode()
	}
	if m.Origin != "" {
		e.Links = &logLinks{map[string]string{"@odata.id": m.Origin}}
	}
	b, _ := jsonv2.Marshal(e)
	return b
}

// date is at written as the service writes its own DateTime, in RFC 3339 UTC where it holds none.
func (g *grown) date(at time.Time) string {
	if lit, ok := stamped(g.dated, at); ok {
		var s string
		if json.Unmarshal(lit, &s) == nil {
			return s
		}
	}
	return at.UTC().Format(time.RFC3339)
}

// withMembers is body, a collection, holding items as its Members, and their count where it has one.
func withMembers(body []byte, items [][]byte) []byte {
	members, err := jsondoc.Members(body)
	if err != nil {
		return body
	}
	var at []jsondoc.Member
	for _, name := range []string{"Members", "Members@odata.count"} {
		if i := jsondoc.Index(members, name); i >= 0 {
			at = append(at, members[i])
		}
	}
	// The later span first, so that the earlier one still holds.
	slices.SortFunc(at, func(a, b jsondoc.Member) int { return b.Value.Start - a.Value.Start })
	out := slices.Clone(body)
	for _, e := range at {
		with := []byte(strconv.Itoa(len(items)))
		if e.Name == "Members" {
			with = slices.Concat([]byte("["), bytes.Join(items, []byte(",")), []byte("]"))
		}
		out = slices.Concat(out[:e.Value.Start], with, out[e.Value.End:])
	}
	return out
}

// clearsLog answers a POST of the ClearLog action of a grown log: an empty body or an empty object empties it, and any
// other is malformed. It reports false for any other path.
func (s *Sim) clearsLog(r *Request, now time.Time) (Answer, bool) {
	svc, ok := strings.CutSuffix(r.Path, "/Actions/LogService.ClearLog")
	if !ok || s.book == nil || !slices.ContainsFunc(s.book.logs, func(g *grown) bool { return g.Service == svc }) {
		return Answer{}, false
	}
	if len(setProps(r.Write)) > 0 || r.Write == nil && len(strings.TrimSpace(string(r.Body))) > 0 {
		return s.reply(s.writeRules.Forms.Malformed.V, now, ""), true
	}
	s.book.clear(svc)
	return s.reply(s.writeRules.Forms.Done.V, now, ""), true
}

// kept is each log as a snapshot keeps it, in the order the controller holds them.
func (b *logbook) kept() []SavedLog {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	out := make([]SavedLog, len(b.logs))
	for i, g := range b.logs {
		out[i] = SavedLog{Name: g.Name, Captured: g.kept, Next: g.next, Entries: slices.Clone(g.added)}
		if g.sel != nil {
			out[i].History = new(g.history)
		}
	}
	return out
}

// check takes ks only where it names each log once, and each log holds a count of captured entries, an id it appends
// next, and entries dated, each id above the one before it and below the next. What a log holds past what the
// controller's model of it takes is no refusal: the state may come from another level, whose model differs, and
// commit fits it.
func (b *logbook) check(ks []SavedLog) error {
	seen := map[string]bool{}
	for _, k := range ks {
		if seen[k.Name] || k.Captured < 0 || k.Next < 1 {
			return ErrDurable
		}
		seen[k.Name] = true
		last := 0
		for _, e := range k.Entries {
			if e.ID <= last || e.ID >= k.Next || e.At.IsZero() || e.Record != nil && (e.Entry != "" || !e.Record.OfEvent()) ||
				e.Of != nil && (e.Record != nil || !e.Of.sound()) {
				return ErrDurable
			}
			last = e.ID
		}
	}
	return nil
}

// named is the log the controller grows by that name; nil for none, and on a controller that grows none.
func (b *logbook) named(name string) *grown {
	if b == nil {
		return nil
	}
	return first(b.logs, func(g *grown) bool { return g.Name == name })
}

// commit makes ks, which check took, the logs, which then take the machine's events from those after its present, the
// controller up. Each log keeps what its model takes: no more captured entries than were captured, the entries its model
// states, and, where that is more than its capacity, the newest; it appends next above every id it holds. A log ks does
// not name holds what was captured, and one the controller does not grow is no part of it. The subscriptions, what waits
// for them and the streams are no part of a restored state: they end.
func (b *logbook) commit(ks []SavedLog) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := b.m.View()
	for _, g := range b.logs {
		g.reset()
	}
	for _, k := range ks {
		g := b.named(k.Name)
		if g == nil {
			continue
		}
		g.kept = min(k.Captured, len(g.captured))
		g.added = slices.DeleteFunc(slices.Clone(k.Entries), func(a AppendedEntry) bool { return !g.states(a) })
		for i, a := range g.added {
			if a.Of != nil {
				of := *a.Of
				of.seq, of.due = snap.Seq(), time.Time{}
				g.added[i].Of = of.recorded()
			}
		}
		over := g.kept + len(g.added) - g.Model.Capacity
		if drop := min(max(over, 0), g.kept); drop > 0 {
			g.kept -= drop
			over -= drop
		}
		if over > 0 {
			g.added = g.added[over:]
		}
		g.next = max(k.Next, highestID(g.captured[len(g.captured)-g.kept:], g.added)+1)
		if k.History != nil {
			g.history = *k.History
			continue
		}
		for _, a := range g.added {
			if _, ok := g.record(a); ok {
				g.history.Added = a.At
			}
		}
	}
	b.seq, b.restoring, b.booting = snap.Seq(), false, false
	b.unlit, b.out = acOff(snap), holds(snap, b.absent)
	b.rtc = b.clock.offset(snap)
	b.seen.look(snap)
	if b.sent != nil {
		b.sent.dropped()
	}
}

// Follow has the controller append what the machine's events name as they happen, and send what its logs append, until
// ctx ends or the machine stops; nothing of it runs on after. A controller that grows no log has nothing to follow.
func (s *Sim) Follow(ctx context.Context) {
	if s.book == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	s.book.mu.Lock()
	s.book.stop, s.book.ctx = cancel, ctx
	if s.book.sent != nil {
		s.book.sent.start(ctx, !s.book.down())
	}
	s.book.mu.Unlock()
	look := func() <-chan struct{} {
		s.book.mu.Lock()
		defer s.book.mu.Unlock()
		return s.book.sync()
	}
	go s.guard(func() {
		defer cancel()
		for more := look(); more != nil; more = look() {
			select {
			case <-more:
			case <-ctx.Done():
				return
			}
		}
	})
}

// LogHook is what has the logs take each step of the machine before its history can drop any of it, however far behind Follow is,
// once the machine is given it under an id that sorts after the controller's own hook; nil for a controller that grows no log. It
// does nothing more once what Follow began has ended.
func (s *Sim) LogHook() machine.Hook {
	if s.book == nil {
		return nil
	}
	return logHook{s}
}

type logHook struct{ s *Sim }

// Take follows machine.Hook: a log stands in the way of nothing.
func (logHook) Take([]machine.Asked, time.Time) ([]int, func()) { return nil, nil }

// Took follows machine.Hook.
func (logHook) Took(machine.Command, time.Time, []statekey.Key, machine.Instant, func(machine.Command) machine.Result) {
}

// Shown follows machine.Hook. The controller does not come up by the clock here, which may be ahead of a machine that catches up.
func (h logHook) Shown() {
	b := h.s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.crashed || b.ctx != nil && b.ctx.Err() != nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			b.crashed = true
			go h.s.guard(func() { panic(p) }) // what takes the panic may wait for the writer, which this is on
		}
	}()
	b.take()
}

// Stop ends what follows the machine for the controller, its pushes and its streams, as its crash does: it is down for
// good, and nothing of it runs on after.
func (s *Sim) Stop() {
	if s == nil || s.book == nil {
		return
	}
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop != nil {
		b.stop()
	}
	b.crashed = true
	b.halt()
}

// LogBound is the most entries the controller's logs hold together, which bounds what a restore of them reads.
func (s *Sim) LogBound() int {
	if s.book == nil {
		return 0
	}
	n := 0
	for _, g := range s.book.logs {
		n += g.Model.Capacity
	}
	return n
}

// ref is a reference to the resource at p, as a collection lists it.
func ref(p string) []byte {
	b, _ := json.Marshal(map[string]string{"@odata.id": p}) // a string
	return b
}
