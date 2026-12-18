// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
)

// wallClock is a controller's clock: the reference, which is the node's clock, and how far a client's set has put it ahead of
// that. Each time that the controller shows, or stamps for a client, is one of the reference that tell turns into its own.
// What is measured and not shown goes by the reference alone, so that a set of the clock ends and fires nothing. nil is the
// reference. Safe for concurrent use, under any lock.
type wallClock struct {
	now atomic.Pointer[reading]
}

// reading is a clock as it is set, which nothing changes.
type reading struct {
	ahead time.Duration
	dated []Dating // the dates of the machine's that were shown before the set, which stay as they were
}

// Dating is a date that a machine key holds, by the reference, and what the controller's clock was as it was stamped.
type Dating struct {
	Key       machine.Key
	At, Shown time.Time
}

func (c *wallClock) reading() reading {
	if c != nil {
		if r := c.now.Load(); r != nil {
			return *r
		}
	}
	return reading{}
}

// tell is the controller's time at at on the reference.
func (c *wallClock) tell(at time.Time) time.Time { return c.reading().tell(at) }

func (r reading) tell(at time.Time) time.Time { return at.Add(r.ahead) }

// dating is the date that key holds as at on the reference, as it was on the controller's clock.
func (r reading) dating(key machine.Key, at time.Time) time.Time {
	if i := slices.IndexFunc(r.dated, func(d Dating) bool { return d.Key == key && d.At.Equal(at) }); i >= 0 {
		return r.dated[i].Shown
	}
	return r.tell(at)
}

// set has the clock be ahead by so much from now on. Each date that view holds at keys stays as it is told now.
func (c *wallClock) set(ahead time.Duration, view machine.Instant, keys []machine.Key) {
	next := &reading{ahead: ahead}
	next.dated = slices.DeleteFunc(c.reading().datings(view, keys), func(d Dating) bool { return d.Shown.Equal(next.tell(d.At)) })
	c.now.Store(next)
}

// kept is how far ahead the clock is, with each date that view holds at keys, none for a clock that tells them all as the
// reference has them.
func (c *wallClock) kept(view machine.Instant, keys []machine.Key) (time.Duration, []Dating) {
	r := c.reading()
	if r.ahead == 0 && len(r.dated) == 0 {
		return 0, nil
	}
	return r.ahead, r.datings(view, keys)
}

// datings are the dates that view holds at keys.
func (r reading) datings(view machine.Instant, keys []machine.Key) []Dating {
	var out []Dating
	for _, k := range keys {
		v, _ := view.Value(k)
		if at, err := time.Parse(time.RFC3339, v.Text); err == nil {
			out = append(out, Dating{Key: k, At: at, Shown: r.dating(k, at)})
		}
	}
	return out
}

// timed is a view that tells one time however long an answer is made on it: what the controller of told showed as it was taken.
type timed struct {
	machine.Instant
	of   *Sim
	told reading
}

// Beneath is the view that v times.
func (v timed) Beneath() machine.Instant { return v.Instant }

// timing is snap as an answer of this controller's is made on it.
func (s *Sim) timing(snap machine.Instant) machine.Instant {
	return timed{Instant: beneath(snap), of: s, told: s.clock.reading()}
}

func beneath(snap machine.Instant) machine.Instant {
	if v, ok := snap.(timed); ok {
		return v.Instant
	}
	return snap
}

// readingAt is the clock as it is set for an answer that is made on snap.
func (s *Sim) readingAt(snap machine.Instant) reading {
	if v, ok := snap.(timed); ok && v.of == s {
		return v.told
	}
	return s.clock.reading()
}

// Time is the time on the controller's clock as of snap, the reference's for no controller.
func (s *Sim) Time(snap machine.Instant) time.Time {
	if s == nil {
		return snap.Now()
	}
	return s.readingAt(snap).tell(snap.Now())
}

// dated is Dated by the controller's clock, at now on the reference.
func (s *Sim) dated(head []wire.Header, now time.Time) []wire.Header {
	return Dated(head, s.clock.tell(now))
}

// setClock has the clock be ahead by what by says at now on the reference, once the reports and the logs have taken what came
// before, which is stamped by the clock as it was.
func (s *Sim) setClock(by func(now time.Time) time.Duration) {
	if s.rep != nil {
		s.rep.catchUp()
	}
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	s.clock.set(by(b.clk.Now()), s.m.View(), s.datedKeys())
}

// synchronise has the clock be the reference.
func (s *Sim) synchronise() { s.setClock(func(time.Time) time.Duration { return 0 }) }

// datedKeys are the keys of the machine that hold a date which the controller shows.
func (s *Sim) datedKeys() []machine.Key {
	var out []machine.Key
	if s.w != nil {
		for _, computer := range slices.Compact(slices.Sorted(maps.Values(s.w.Systems))) {
			out = append(out, machine.Region(computer, machine.BootProgressSince))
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

// shownText is v, the text at key as of snap, as the resource at path shows it: a date by the reference as the clock of the
// controller that the resource is of had it, in the form of the captured date lit, in UTC to the second where lit is none.
func (s *Sim) shownText(path string, key machine.Key, lit []byte, v string, snap machine.Instant) string {
	if key.Class() != machine.RegionKey || key.Name() != machine.BootProgressSince {
		return v
	}
	at, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return v
	}
	o := s.owner(path)
	told := o.readingAt(snap)
	if m := o.remembered(snap); m != nil {
		told = m.clock
	}
	shown := told.dating(key, at)
	if q, ok := stamped(lit, shown); ok {
		return string(q[1 : len(q)-1])
	}
	return shown.UTC().Format(time.RFC3339)
}

// shownClock is the place that shows the controller's clock, none for none, and what the capture holds there.
type shownClock struct {
	at       Place
	captured json.RawMessage
}

// owns says whether pl is the place that shows the clock.
func (c shownClock) owns(pl Place) bool { return c.at != (Place{}) && c.at == pl }

// newRunning has the date of the service of each log that the controller grows show the clock, beside the place that a client
// sets it at: where the capture holds one there that no one else writes, the machine, a capability or a client.
func (s *Sim) newRunning() {
	if s.shows.at != (Place{}) {
		s.running = append(s.running, s.shows)
	}
	if s.book == nil {
		return
	}
	for _, g := range s.book.logs {
		pl := Place{g.Service, "/DateTime"}
		_, _, dates := dateIn(g.dated)
		if dates && s.unbound(pl) && s.w.Properties[pl].Class != WriteStored {
			s.running = append(s.running, shownClock{pl, g.dated})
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

// run is body, the answer at path as of snap, with the time in each place that shows the clock of the controller that the
// resource there is of, in its own resource and in each that it holds whole, but in what one of pinned holds. It comes after
// the entity tag is drawn, which leaves the time out.
func (s *Sim) run(path string, body []byte, pinned []string, snap machine.Instant) []byte {
	if s.route == nil && !slices.ContainsFunc(s.running, func(c shownClock) bool {
		return c.at.Path == path || bytes.Contains(body, []byte(c.at.Path))
	}) {
		return body
	}
	var shown []Property
	shows := func(prefix, id string) {
		o := s.owner(id)
		for _, c := range o.running {
			if c.at.Path != id {
				continue
			}
			now := o.Time(snap)
			if m := o.remembered(snap); m != nil {
				now = m.at
			}
			v, _ := stamped(c.captured, now)
			shown = append(shown, Property{Pointer: prefix + c.at.Pointer, Value: v})
		}
	}
	shows("", path)
	if err := redfish.VisitScalars(body, maxScalars, func(pointer []byte, _ byte, at redfish.Span) error {
		if prefix, ok := strings.CutSuffix(string(pointer), idSuffix); ok {
			if id, err := jsontext.AppendUnquote(nil, body[at.Start:at.End]); err == nil {
				shows(prefix, string(id))
			}
		}
		return nil
	}); err != nil || len(shown) == 0 {
		return body
	}
	var ks []Kept
	for i, there := range holds(body, shown) {
		if there.isValue { // which a bare link has not
			ks = append(ks, Kept{Place{path, shown[i].Pointer}, shown[i].Value})
		}
	}
	out, _ := spliced(body, ks, pinned)
	return out
}
