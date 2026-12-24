// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/machine"
)

// wallClock is a controller's clock: the machine clock, which is the node's clock, the reference, and how far the RTC of the
// computer it powers is ahead of that, and how far a client's set has put it ahead of that. While NTP is on it is the
// reference alone. Each time that the controller shows, or stamps for a client, is one of the reference that tell turns into
// its own. What is measured and not shown goes by the reference alone, so that a set of the clock, here or in the RTC, ends
// and fires nothing. nil is the reference. Safe for concurrent use, under any lock.
//
// What the RTC is ahead by is never kept here. It is read of the machine, for the instant or the view that is told, so that a
// date is by the RTC as it was then, whenever it is read and whether or not anything read the clock between.
type wallClock struct {
	now atomic.Pointer[reading]
	m   machine.Machine
	of  string // the computer whose RTC it goes by, none for the node's clock
}

// reading is a clock as it is set, and the machine clock as it is of one instant or view. Nothing changes it.
type reading struct {
	ahead   time.Duration // the controller's own offset from the machine clock
	machine time.Duration // the offset of the machine clock from the reference; in what the clock holds, as it was set
	ref     bool          // NTP is on: the clock is the reference, whatever the machine clock
	dated   []Dating      // the dates of the machine's that were shown before the set, which stay as they were

	// When a client or NTP set it, zero for never, and the machine's sequence number then. Its own offset was reckoned from
	// the machine clock of that instant, and goes with no earlier one.
	set time.Time
	seq uint64
}

// Dating is a date that a machine key holds, by the reference, and what the controller's clock was as it was stamped.
type Dating struct {
	Key       statekey.Key
	At, Shown time.Time
}

// held is the clock as it is set.
func (c *wallClock) held() reading {
	if c != nil {
		if r := c.now.Load(); r != nil {
			return *r
		}
	}
	return reading{}
}

// at is the clock at at on the reference, once the machine has done all it did then.
func (c *wallClock) at(at time.Time) reading {
	r := c.held()
	if c.computer() != "" && !at.Before(r.set) {
		r.machine = c.m.ClockAt(c.of, at)
	}
	return r
}

// on is the clock as of view. A copy is read on the clock as it goes on, not as it was copied.
func (c *wallClock) on(view View) reading {
	if view.Copy != nil {
		return c.at(view.Machine.Now())
	}
	r := c.held()
	if view.Machine.Seq() >= r.seq {
		r.machine = c.offset(view.Machine)
	}
	return r
}

// computer is the one whose RTC the clock goes by, "" for none.
func (c *wallClock) computer() string {
	if c == nil {
		return ""
	}
	return c.of
}

// offset is the offset of the machine clock from the reference that view holds.
func (c *wallClock) offset(view machine.Instant) time.Duration {
	if c.computer() == "" {
		return 0
	}
	return machine.ClockOffsetOf(view, c.of)
}

// tell is the controller's time at at on the reference.
func (c *wallClock) tell(at time.Time) time.Time { return c.at(at).tell(at) }

func (r reading) tell(at time.Time) time.Time {
	if !r.ref {
		at = at.Add(r.machine)
	}
	return at.Add(r.ahead)
}

// date is a date that a machine key holds: an instant on the reference, and the offset of the machine clock then.
type date struct {
	key     statekey.Key
	at      time.Time
	machine time.Duration
}

// dateOf is the date that text, the machine's at key, is, and false for none.
func (c *wallClock) dateOf(key statekey.Key, text string) (date, bool) {
	if key.Class() != statekey.RegionKey || key.Name() != statekey.BootProgressSince {
		return date{}, false
	}
	at, ahead, ok := machine.StampOf(text, c.computer())
	return date{key, at, ahead}, ok
}

// dates are the dates that view holds at keys.
func (c *wallClock) dates(view machine.Instant, keys []statekey.Key) []date {
	var out []date
	for _, k := range keys {
		v, _ := view.Value(k)
		if d, ok := c.dateOf(k, v.Text); ok {
			out = append(out, d)
		}
	}
	return out
}

// dating is d as it was on the controller's clock.
func (r reading) dating(d date) time.Time {
	if i := slices.IndexFunc(r.dated, func(o Dating) bool { return o.Key == d.key && o.At.Equal(d.at) }); i >= 0 {
		return r.dated[i].Shown
	}
	r.machine = d.machine
	return r.tell(d.at)
}

// datings are ds as they were on the controller's clock, but those that next has so without being told.
func (r reading) datings(ds []date, next reading) []Dating {
	var out []Dating
	for _, d := range ds {
		if shown := r.dating(d); !shown.Equal(next.dating(d)) {
			out = append(out, Dating{Key: d.key, At: d.at, Shown: shown})
		}
	}
	return out
}

// turn has the clock be ahead of the machine clock by so much from now on, or the reference where ref is set. Each date that
// view, the machine now, holds at keys stays as it is told now.
func (c *wallClock) turn(ahead time.Duration, ref bool, view machine.Instant, keys []statekey.Key) {
	next := reading{ahead: ahead, ref: ref, machine: c.offset(view), set: view.Now(), seq: view.Seq()}
	next.dated = c.held().datings(c.dates(view, keys), next)
	c.now.Store(&next)
}

// kept is how far ahead the clock is of the machine clock, with each date that view holds at keys, none for a clock that
// tells them all as the machine clock has them. One that NTP has is kept as it would go on were NTP off, since what takes it
// may have none.
func (c *wallClock) kept(view machine.Instant, keys []statekey.Key) (time.Duration, []Dating) {
	r := c.held()
	ds := c.dates(view, keys)
	if r.ref {
		r.ahead = -c.offset(view)
	}
	if r.ahead == 0 && len(r.dated) == 0 {
		return 0, r.datings(ds, reading{})
	}
	out := make([]Dating, len(ds))
	for i, d := range ds {
		out[i] = Dating{Key: d.key, At: d.at, Shown: c.held().dating(d)}
	}
	return r.ahead, out
}

// dated is Dated by the controller's clock, at now on the reference.
func (s *Sim) dated(head []wire.Header, now time.Time) []wire.Header {
	return Dated(head, s.clock.tell(now))
}

// turnClock has the clock be what turn says of it at now on the reference, given the offset of the machine clock: how far
// ahead of the machine clock, or the reference where ref is set. It comes once the reports and the logs have taken what came
// before, which is stamped by the clock as it was.
func (s *Sim) turnClock(turn func(now time.Time, machine time.Duration) (ahead time.Duration, ref bool)) {
	s.reports.catchUp()
	if b := s.book; b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.sync()
	}
	view := s.m.View()
	ahead, ref := turn(view.Now(), s.clock.offset(view))
	s.clock.turn(ahead, ref, view, s.datedKeys())
}

// setClock has the clock be ahead by what by says at now on the reference.
func (s *Sim) setClock(by func(now time.Time) time.Duration) {
	s.turnClock(func(now time.Time, machine time.Duration) (time.Duration, bool) {
		return behind(by(now), machine), false
	})
}

// behind is a less b, to the bounds of a duration.
func behind(a, b time.Duration) time.Duration {
	switch d := a - b; {
	case b > 0 && d > a:
		return time.Duration(math.MinInt64)
	case b < 0 && d < a:
		return time.Duration(math.MaxInt64)
	default:
		return d
	}
}

// SetTime sets the controller's clock to at, as its own firmware set it. NTP is turned off where it is on, as a client turns
// it off to set the clock, so that the set is kept; where no PATCH could store it off, it stays on and has the clock.
func (s *Sim) SetTime(at time.Time) {
	if s.ntpOn(s.storeNow(), s.m.View()) {
		off := []StoredValue{{Place: s.ntpAt, Value: json.RawMessage("false")}}
		if _, err := s.restorable(off); err != nil {
			return
		}
		s.keep(off)
	}
	s.setClock(at.Sub)
}

// synchronise has the clock be the reference, as NTP has it, and unsynchronise has it go on from there on the machine clock.
func (s *Sim) synchronise() {
	s.turnClock(func(time.Time, time.Duration) (time.Duration, bool) { return 0, true })
}

func (s *Sim) unsynchronise() {
	s.turnClock(func(_ time.Time, machine time.Duration) (time.Duration, bool) { return -machine, false })
}

// ntpClock has the clock follow NTP as it stands in store as of snap: the reference's while it is on, and where it is not
// and the reference's still, going on from there.
func (s *Sim) ntpClock(store []StoredValue, snap machine.Instant) {
	switch {
	case s.ntpOn(store, snap):
		s.synchronise()
	case s.clock.held().ref:
		s.unsynchronise()
	}
}

// datedKeys are the keys of the machine that hold a date which the controller shows.
func (s *Sim) datedKeys() []statekey.Key {
	var out []statekey.Key
	if s.writeRules != nil {
		for _, computer := range slices.Compact(slices.Sorted(maps.Values(s.writeRules.Systems))) {
			out = append(out, statekey.Region(computer, statekey.BootProgressSince))
		}
	}
	return out
}

// datable says whether ds could be dates that the controller keeps: each of a key of its own.
func (s *Sim) datable(ds []Dating) bool {
	keys := s.datedKeys()
	for _, d := range ds {
		i := slices.Index(keys, d.Key)
		if i < 0 {
			return false
		}
		keys = slices.Delete(keys, i, i+1)
	}
	return true
}

// owner is the controller that the resource at path is of: the one it is relayed to, or this one.
func (s *Sim) owner(path string) *Sim {
	if rl := s.relayOf(path); rl != nil {
		if o := rl.Owner(); o != nil {
			return o
		}
	}
	return s
}

// shownText is v, the text at key as of view, as the resource at path shows it: a date by the reference as the clock of the
// controller that the resource is of had it, in the form of the captured date lit, in UTC to the second where lit is none.
func (s *Sim) shownText(path string, key statekey.Key, lit []byte, v string, view View) string {
	o := s.owner(path)
	d, ok := o.clock.dateOf(key, v)
	if !ok {
		return v
	}
	shown := o.setAsOf(view).dating(d)
	if q, ok := stamped(lit, shown); ok {
		return string(q[1 : len(q)-1])
	}
	return shown.UTC().Format(time.RFC3339)
}

// ownText is v, the text at key as of view, as what the controller tells of itself has it, which no capture gives a form: a
// date by its clock, and v as it is where that is the date the machine holds.
func (s *Sim) ownText(key statekey.Key, v string, view View) string {
	d, ok := s.clock.dateOf(key, v)
	if !ok {
		return v
	}
	shown := s.setAsOf(view).dating(d)
	if shown.Equal(d.at) {
		held, _, _ := strings.Cut(v, " ")
		return held
	}
	return shown.UTC().Format(time.RFC3339Nano)
}

// shownClock is the place that shows the controller's clock, none for none, and what the capture holds there.
type shownClock struct {
	at       Place
	captured json.RawMessage
	stores   bool // a client may have a value stored there, which then stands in place of the clock
}

// owns says whether pl is the place that shows the clock.
func (c shownClock) owns(pl Place) bool { return c.at != (Place{}) && c.at == pl }

// newRunning has the clock be shown, beside the place that a client sets it at, by the date of each of managers that is the
// controller's own and of the service of each log that it grows: where the capture holds one there that no one else writes, the
// machine, a capability or, of a log's service, a client. What a client had stored at a manager's stays until it is gone.
func (s *Sim) newRunning(managers []string) {
	if s.shows.at != (Place{}) {
		s.running = append(s.running, s.shows)
	}
	show := func(path string, captured []byte, stores bool) {
		pl := Place{path, "/DateTime"}
		if _, _, dates := dateIn(captured); dates && s.unbound(pl) && !s.shows.owns(pl) {
			s.running = append(s.running, shownClock{pl, captured, stores})
		}
	}
	stored := func(path string) bool {
		return s.writeRules != nil && s.writeRules.Properties[Place{path, "/DateTime"}].Class == WriteStored
	}
	for _, path := range managers {
		if date, held := s.capturedAt([]Place{{path, "/DateTime"}}); held {
			show(path, date[0], stored(path))
		}
	}
	if s.book == nil {
		return
	}
	for _, g := range s.book.logs {
		if !stored(g.Service) {
			show(g.Service, g.dated, false)
		}
	}
}

// Running is the places that show the controller's clock, which a client's set moves and no capture holds.
func (s *Sim) Running() []Place {
	out := make([]Place, len(s.running))
	for i, c := range s.running {
		out[i] = c.at
	}
	return out
}

// mayRun says whether body, the answer at path, could hold a place that shows a clock, this controller's or a relayed one's:
// not where it names none of their resources. A name may be written with escapes.
func (s *Sim) mayRun(path string, body []byte) bool {
	if s.route != nil && len(s.relays) == 0 {
		return true
	}
	named := func(c shownClock) bool {
		return c.at.Path == path || bytes.Contains(body, []byte(c.at.Path)) || bytes.IndexByte(body, '\\') >= 0
	}
	return slices.ContainsFunc(s.running, named) || slices.ContainsFunc(s.relays, func(r Relayer) bool {
		o := r.Owner()
		return o != nil && slices.ContainsFunc(o.running, named)
	})
}

// zoneOf is the zone of offset, the DateTimeLocalOffset that a client stored beside a DateTime, and nil for one that is none.
func zoneOf(offset json.RawMessage) *time.Location {
	var text string
	if json.Unmarshal(offset, &text) != nil {
		return nil
	}
	at, err := time.Parse("-07:00", text)
	_, ahead := at.Zone()
	if err != nil || max(ahead, -ahead) >= int((24*time.Hour).Seconds()) {
		return nil
	}
	return time.FixedZone("", ahead)
}

// run is body, the answer at path as of view, with the time in each place that shows the clock of the controller that the
// resource there is of, in its own resource and in each that it holds whole, but in what one of pinned holds. It is in the
// offset that a client stored beside it, and else in the captured one. It comes after the entity tag is drawn, which leaves the
// time out.
func (s *Sim) run(path string, body []byte, pinned []string, view View) []byte {
	if !s.mayRun(path, body) {
		return body
	}
	var shown []Property
	shows := func(prefix, id string) {
		o := s.owner(id)
		for _, c := range o.running {
			if c.at.Path != id {
				continue
			}
			stored := lookup(o.storeAt(view))
			if _, held := stored(c.at); held && c.stores {
				continue
			}
			now := o.Time(view)
			if m := o.remembered(view); m != nil {
				now = m.at
			}
			offset, _ := stored(Place{id, c.at.Pointer + "LocalOffset"})
			v, _ := stampedIn(c.captured, now, zoneOf(offset))
			shown = append(shown, Property{Pointer: prefix + c.at.Pointer, Value: v})
		}
	}
	shows("", path)
	if err := rfbody.VisitStrict(body, maxScalars, func(pointer []byte, _ byte, at redfish.Span) error {
		if prefix, ok := strings.CutSuffix(string(pointer), idSuffix); ok {
			if id, err := jsontext.AppendUnquote(nil, body[at.Start:at.End]); err == nil {
				shows(prefix, string(id))
			}
		}
		return nil
	}); err != nil || len(shown) == 0 {
		return body
	}
	var ks []StoredValue
	for i, there := range capturedFor(body, shown) {
		if there.isValue { // which a bare link has not
			ks = append(ks, StoredValue{Place{path, shown[i].Pointer}, shown[i].Value})
		}
	}
	out, _ := spliced(body, ks, pinned)
	return out
}
