// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// SEL is the log that is the system event log of IPMI, by its model's name, the place that shows the controller's clock, and the
// place that says whether NTP is on, each none for none.
type SEL struct {
	Log     string
	ClockAt Place
	NTPAt   Place
}

// ErrNTPPlace is a place said to show whether NTP is on that is no setting, or that the capture holds no boolean at.
var ErrNTPPlace = errors.New("controller: /ipmi/sel/ntpAt is no boolean of the capture's that nothing but a setting changes")

// ErrClockPlace is a place said to show the controller's clock that the machine, a capability or an account writes, or that the
// capture holds no date and time at.
var ErrClockPlace = errors.New("controller: /ipmi/sel/clockAt is no date and time of the capture's, outside an array, " +
	"that is free to show the controller's clock")

// recorded is what makes a grown log the system event log of IPMI.
type recorded struct {
	captured []*sel.Record  // the record of each entry captured, nil for one that has none
	places   map[uint16]int // the place among them of each, by its id
	events   map[string]sel.Record
}

// newSEL has the log that c names be the system event log, and the place it names show the clock.
func (s *Sim) newSEL(c SEL) error {
	if c.Log == "" {
		return nil
	}
	g := s.book.named(c.Log)
	if g == nil {
		return ErrLog
	}
	l := &recorded{places: map[uint16]int{}, events: map[string]sel.Record{}}
	// Oldest first by id, as IPMI reads them, however the capture lists them.
	slices.SortStableFunc(g.captured, func(a, b []byte) int { return cmp.Compare(idOf(a), idOf(b)) })
	for n, item := range g.captured {
		body := item
		if res, ok := s.src.Captured(memberID(item)); ok && res.Status/100 == 2 {
			body = res.Body
		}
		id := idOf(item)
		r, ok := recordOf(body)
		if !ok || id < 1 {
			l.captured = append(l.captured, nil)
			continue
		}
		r = r.Under(recordID(id))
		l.captured, l.places[r.ID()] = append(l.captured, &r), n // which the newest of one id has
	}
	for name, e := range g.Model.Entries {
		if e.Event == nil || e.Templated() { // whose record is of the change that it is written from
			continue
		}
		r, err := e.Event.Record()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrLog, err)
		}
		l.events[name] = r
	}
	g.sel = l
	g.reset()
	if c.NTPAt != (Place{}) {
		res, _ := s.src.Captured(c.NTPAt.Path)
		if v := string(capturedFor(res.Body, []Property{{Pointer: c.NTPAt.Pointer}})[0].value); v != "true" && v != "false" ||
			!s.unbound(c.NTPAt) {
			return ErrNTPPlace
		}
		s.ntpAt = c.NTPAt
	}
	if c.ClockAt == (Place{}) {
		return nil
	}
	res, _ := s.src.Captured(c.ClockAt.Path)
	held := capturedFor(res.Body, []Property{{Pointer: c.ClockAt.Pointer}})[0]
	if _, ok := instantOf(held.value); !ok || !s.unbound(c.ClockAt) ||
		unitOf(res.Body, c.ClockAt.Pointer).Pointer != c.ClockAt.Pointer { // in an array, which a PATCH gives whole
		return ErrClockPlace
	}
	s.shows = shownClock{at: c.ClockAt, captured: held.value}
	return nil
}

// recordID is the id of the record of an entry, its own as far as a record's go. Past the last of those they start again, long
// after the log has let go of the entry that had the first.
func recordID(id int) uint16 { return uint16((id-1)%recordIDs + 1) } //nolint:gosec // of 16 bits

const recordIDs = 0xfffe

// recordOf is the record, of no id yet, of an entry of the capture that gives all of one, in the members where DMTF has them.
func recordOf(body []byte) (sel.Record, bool) {
	var e struct {
		EntryType, Created, SensorType, OemSensorType string
		GeneratorID                                   string `json:"GeneratorId"`
		MessageID                                     string `json:"MessageId"`
		SensorNumber                                  *uint8
	}
	if strictly(body, &e) != nil || e.EntryType != "SEL" || e.SensorNumber == nil {
		return sel.Record{}, false
	}
	if e.SensorType == oemSensor {
		e.SensorType = e.OemSensorType
	}
	at, err := time.Parse(time.RFC3339Nano, e.Created)
	v, whole := sel.EventOfMessage(e.MessageID)
	var told, known bool
	v.Generator, told = sel.GeneratorOf(e.GeneratorID)
	v.SensorType, known = sel.SensorTypeOf(e.SensorType)
	v.SensorNumber = *e.SensorNumber
	if err != nil || !told || !known || !whole {
		return sel.Record{}, false
	}
	return v.Record().Logged(0, at), true
}

// oemSensor is DMTF's word for a type of sensor that it has no word for.
const oemSensor = "OEM"

// record has e tell of r, where DMTF has the members for it.
func (e *logEntry) record(r sel.Record) {
	v := r.Event()
	e.MessageID, e.EntryCode = v.MessageID(), v.EntryCode()
	if _, named := sel.SensorTypeName(v.SensorType); !named {
		e.SensorType, e.OemSensorType = oemSensor, e.SensorType
	}
}

// entryCreated is the message of the event that tells of a record that a client added: DMTF has each event name a message of a
// registry, and a record is of none. Its entry gives the record's bytes there, as DMTF has it.
const entryCreated = "ResourceEvent.1.0.ResourceCreated"

// modelOf is what a says as a model states it.
func (g *grown) modelOf(a AppendedEntry) platform.LogEntry {
	if a.Of != nil {
		return a.Of.LogEntry
	}
	if a.Record == nil {
		return g.Model.Entries[a.Entry]
	}
	v := a.Record.Event()
	kind, named := sel.SensorTypeName(v.SensorType)
	if !named {
		kind = fmt.Sprintf("0x%02x", v.SensorType)
	}
	return platform.LogEntry{EntryType: "SEL", Severity: "OK", Message: kind + ": " + v.EntryCode(),
		MessageID: entryCreated, Event: &platform.LogEvent{Generator: fmt.Sprintf("0x%04x", v.Generator), SensorType: kind,
			SensorNumber: int(v.SensorNumber)}}
}

// record is the record of a, of no id and no time of the log's yet, and whether it has one.
func (g *grown) record(a AppendedEntry) (sel.Record, bool) {
	if a.Record != nil {
		return *a.Record, true
	}
	if g.sel == nil {
		return sel.Record{}, false
	}
	if a.Of != nil {
		if a.Of.record == nil {
			return sel.Record{}, false
		}
		return *a.Of.record, true
	}
	r, ok := g.sel.events[a.Entry]
	return r, ok
}

// newest is when the newest record of the kept newest entries captured was logged, zero for none.
func (l *recorded) newest(kept int) time.Time {
	if l == nil {
		return time.Time{}
	}
	for _, r := range slices.Backward(l.captured[len(l.captured)-kept:]) {
		if r != nil {
			at, _ := r.Time()
			return at
		}
	}
	return time.Time{}
}

// selNow is a grown log as it was at one instant, as IPMI reads it. An entry that no record could hold is none of its.
type selNow struct{ grown }

// Info is what Get SEL Info tells.
func (l *selNow) Info() ipmitable.EventLogInfo {
	out := ipmitable.EventLogInfo{Added: l.history.Added, Erased: l.history.Erased, Overflow: l.history.Overflow}
	for i := range l.kept + len(l.added) {
		if _, ok := l.at(i); ok {
			out.Entries++
		}
	}
	return out
}

// Entry is the record of an id.
func (l *selNow) Entry(id uint16) (r sel.Record, next uint16, ok bool) {
	n := l.kept + len(l.added)
	var i int
	switch id {
	case ipmitable.FirstEvent:
		i = l.from(0)
	case ipmitable.LastEvent:
		for i = n - 1; i >= 0; i-- {
			if _, ok := l.at(i); ok {
				break
			}
		}
	default:
		i = l.place(id)
	}
	if i < 0 || i >= n {
		return r, 0, false
	}
	if r, ok = l.at(i); !ok {
		return r, 0, false
	}
	after, more := l.at(l.from(i + 1))
	if !more {
		return r, ipmitable.LastEvent, true
	}
	return r, after.ID(), true
}

// from is the place of the first entry from i on that has a record, past the last for none.
func (l *selNow) from(i int) int {
	for ; i < l.kept+len(l.added); i++ {
		if _, ok := l.at(i); ok {
			break
		}
	}
	return i
}

// at is the record of the entry at place i, the oldest being 0. Of two that would have one id the newer alone has it.
func (l *selNow) at(i int) (sel.Record, bool) {
	var r sel.Record
	switch {
	case i < l.kept:
		held := l.sel.captured[len(l.captured)-l.kept+i]
		if held == nil {
			return r, false
		}
		r = *held
	case i < l.kept+len(l.added):
		a := l.added[i-l.kept]
		event, ok := l.record(a)
		if !ok {
			return r, false
		}
		r = event.Logged(recordID(a.ID), a.At)
	default:
		return r, false
	}
	return r, l.place(r.ID()) == i
}

// place is the place of the newest entry that would have the id, below 0 for none that the log still holds.
func (l *selNow) place(id uint16) int {
	if n := len(l.added); n > 0 && id != 0 {
		last := l.added[n-1].ID
		want := last - (last-int(id)+recordIDs)%recordIDs
		if i, ok := slices.BinarySearchFunc(l.added, want, func(a AppendedEntry, id int) int { return a.ID - id }); ok {
			return l.kept + i
		}
	}
	if n, ok := l.sel.places[id]; ok {
		return n - (len(l.captured) - l.kept)
	}
	return -1
}

// sel is the log that is the system event log, nil for none.
func (b *logbook) sel() *grown {
	if b == nil {
		return nil
	}
	return selOf(b.logs)
}

func selOf(logs []*grown) *grown { return first(logs, func(g *grown) bool { return g.sel != nil }) }

// EventLog is the system event log. The controller has one.
func (i IPMITable) EventLog() ipmitable.EventLog {
	if m := i.memory(); m != nil {
		return &selNow{*selOf(m.logs)}
	}
	b := i.s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	return &selNow{*b.sel()} // what was added is appended to and cut, never changed in place
}

// AddRecord appends the record of an event to the system event log, which Redfish then shows, and gives its id. It is refused
// with ipmitable.ErrFull where the log is full and stops.
func (i IPMITable) AddRecord(r sel.Record) (id uint16, err error) {
	err = i.logWrite(func(b *logbook) error {
		g := b.sel()
		if !b.append(g, AppendedEntry{Record: &r}, b.clk.Now()) {
			return ipmitable.ErrFull
		}
		id = recordID(g.next - 1)
		return nil
	})
	return id, err
}

// DropRecord takes a record that the log does not keep: it passes the gates of AddRecord, and changes nothing.
func (i IPMITable) DropRecord() error { return i.writeIdle(false, func() error { return nil }) }

// ClearLog clears the system event log as Redfish's ClearLog does.
func (i IPMITable) ClearLog() error {
	return i.logWrite(func(b *logbook) error { b.cleared(b.sel()); return nil })
}

// logWrite is a write that an update's lock lets by, with the logs held, as they are now.
func (i IPMITable) logWrite(f func(b *logbook) error) error {
	return i.writeIdle(false, func() error {
		b := i.s.book
		b.mu.Lock()
		defer b.mu.Unlock()
		b.sync()
		return f(b)
	})
}

// Clock is the time on the controller's clock.
func (i IPMITable) Clock() time.Time {
	if m := i.memory(); m != nil {
		return m.at
	}
	return i.s.Clock()
}

// SetClock sets the controller's clock, which Redfish shows and the logs are dated on. What is dated already stays so. It is
// refused with ipmitable.ErrState while NTP is on, and then with ipmitable.ErrField where t is zero, for no time.
func (i IPMITable) SetClock(t time.Time) error {
	return i.writeIdle(false, func() error {
		if i.s.ntpOn(i.s.storeNow(), i.s.m.View()) {
			return ipmitable.ErrState
		}
		if t.IsZero() {
			return ipmitable.ErrField
		}
		i.s.setClock(t.Sub)
		return nil
	})
}

// ntpOn says whether NTP is on as of snap with what store holds, as the controller has it whatever Redfish's view of that is
// pinned to, and as captured where a PATCH of the array that had the member has left it out. Where no place says so it is off.
// While it is on the controller's clock is the node's, and no client sets it.
func (s *Sim) ntpOn(store []StoredValue, snap machine.Instant) bool {
	if s.ntpAt == (Place{}) {
		return false
	}
	v, shown := s.valueWith(s.ntpAt, heldAt(store, s.ntpAt.Path), Live(snap))
	if !shown {
		captured, _ := s.capturedAt([]Place{s.ntpAt}) // which newSEL saw there
		v = captured[0]
	}
	return string(v) == "true"
}

// instantOf is the date and time that a JSON string is, where a record could say it.
func instantOf(v json.RawMessage) (time.Time, bool) {
	_, t, ok := dateIn(v)
	said, _ := sel.Timed(sel.Timestamp(t))
	return t, ok && said.Unix() == t.Unix()
}

// setsClock sets the clock where one of ks, which were judged, is at its place, and gives the others.
func (s *Sim) setsClock(ks []StoredValue) []StoredValue {
	i := slices.IndexFunc(ks, func(k StoredValue) bool { return s.shows.owns(k.Place) })
	if i < 0 {
		return ks
	}
	t, _ := instantOf(ks[i].Value)
	s.setClock(t.Sub)
	return slices.Concat(ks[:i], ks[i+1:])
}

// Unrecorded are the entries that the system event log leaves out, as no record could hold them: those of its model, by their
// names, and how many of those captured.
func (s *Sim) Unrecorded() (names []string, captured int) {
	g := s.book.sel()
	for name, e := range g.Model.Entries {
		if _, ok := g.sel.events[name]; !ok && (e.Event == nil || !e.Templated()) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, r := range g.sel.captured {
		if r == nil {
			captured++
		}
	}
	return names, captured
}
