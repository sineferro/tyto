// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
)

// ErrEntry is the error NewReports returns for an entry the controller cannot refresh.
var ErrEntry = errors.New("controller: a report entry the controller cannot refresh")

// ErrNoReports is the error StopReports returns for a controller that holds no report entry.
var ErrNoReports = errors.New("controller: no report entry to refresh")

// Entry is one metric report entry: the quantity Of it reports, its report's interval Every, a whole number of
// seconds, the Timestamp it was captured with, which fixes its phase, and the value it was captured holding, where its
// quantity can hold it.
type Entry struct {
	ID, Of   string
	Every    time.Duration
	Captured time.Time
	Held     machine.Value
}

// Reports holds a controller's metric report entries, each refreshed at its phase from the batches of the
// machine the controller reads: an entry takes its quantity as the machine held it at the refresh's tick, after
// every batch of that instant. Safe for concurrent use.
type Reports struct {
	m     machine.Machine
	clk   clock.Clock
	clock *wallClock // what the refreshes are stamped by; nil for the reference
	// absent is the key of the part that the controller is, held while that is out; "" for none.
	absent statekey.Key

	mu      sync.Mutex
	entries map[string]*entry
	follows map[statekey.Key]bool          // the keys of the entries' quantities, and the node's power region
	sources map[statekey.Key]machine.Value // each of them, as of seq
	seq     uint64
	seen    time.Time // when the batches were last followed
	from    time.Time // no refresh at or before it is taken: the start, the last restart, restore or return of AC
	paused  time.Time // no refresh before it is taken: the controller boots until then, or is halted
	stopped bool      // no refresh is taken until a resume, a reboot or a restore
}

// halted is the instant a halt pauses to, which no clock reaches.
var halted = nodeclock.Last.Add(time.Second)

type entry struct {
	Entry
	phase time.Duration
	val   machine.Value
	at    time.Time // of the refresh, on the reference, which times the next
	shown time.Time // and on the controller's clock as it then was, as the entry is stamped
}

// NewReports returns the entries of a controller reading m, refreshed on clk, the node's clock, each holding the value
// it was captured holding as of its capture, as the unit served it until its next refresh, or where it holds none or
// was captured after clk's now, its quantity's present value as of its last refresh. It refuses an entry with no id,
// an id or quantity holding '@', an id given twice, a quantity that names an entry or that m lacks, and an interval
// that is not a whole number of seconds.
func NewReports(m machine.Machine, clk clock.Clock, entries []Entry) (*Reports, error) {
	r := &Reports{m: m, clk: clk, entries: map[string]*entry{}, follows: map[statekey.Key]bool{},
		sources: map[statekey.Key]machine.Value{}}
	for _, e := range entries {
		_, twice := r.entries[e.ID]
		if e.ID == "" || twice || strings.Contains(e.ID, "@") || strings.Contains(e.Of, "@") ||
			e.Every < time.Second || e.Every%time.Second != 0 {
			return nil, ErrEntry
		}
		r.entries[e.ID] = &entry{Entry: e, phase: phaseOf(e.Captured, e.Every)}
	}
	snap := m.View()
	for _, e := range r.entries {
		_, named := r.entries[e.Of]
		v, held := snap.Value(statekey.Quantity(e.Of))
		if named || !held {
			return nil, ErrEntry
		}
		at := lastRefresh(clk.Now(), e.Every, e.phase)
		e.val, e.at, e.shown = v, at, at
		if e.Held.Validity != "" && !e.Captured.After(clk.Now()) {
			e.val, e.at, e.shown = e.Held, e.Captured, e.Captured
		}
		r.follows[statekey.Quantity(e.Of)] = true
	}
	r.follows[statekey.UnitPower] = true
	r.resync(snap)
	r.from = clk.Now()
	return r, nil
}

// goBy has the refreshes from now on stamped by c, and none made while the machine holds absent.
func (r *Reports) goBy(c *wallClock, absent statekey.Key) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = c
	if absent != "" {
		r.sync()
		r.absent, r.follows[absent] = absent, true
		r.resync(r.m.View())
	}
}

// catchUp takes every refresh due by now.
func (r *Reports) catchUp() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sync()
}

// Read is entry id's value as of its last refresh, and when that was on the controller's clock.
func (r *Reports) Read(id string) (machine.Value, time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.follow()
	e, ok := r.entries[id]
	if !ok {
		return machine.Value{}, time.Time{}, false
	}
	r.take(e, r.clk.Now())
	return e.val, e.shown, true
}

// Halt stops refreshing, as a controller that is down does: the entries hold while the machine carries on, and a
// restore never ends it. A pause, which a reset's boot makes, replaces it, and the refreshes missed stay missed.
func (r *Reports) Halt() { r.pause(halted) }

func (r *Reports) resync(snap machine.Instant) {
	r.seq = snap.Seq()
	was := r.dark()
	defer r.lit(was, r.clk.Now())
	for k := range r.follows {
		if v, ok := snap.Value(k); ok {
			r.sources[k] = v
		} else {
			delete(r.sources, k)
		}
	}
}

// sync takes every refresh due by now. A refresh before a batch reads the state before it, so a refresh at a
// tick reads what every batch of that instant left. Where the machine dropped the history since the last sync,
// the entries refresh from its present state.
func (r *Reports) sync() {
	r.follow()
	r.refresh(r.clk.Now())
}

// follow takes the machine's batches, refreshing every entry up to each before it. The refreshes due since the
// last batch are left to the caller.
func (r *Reports) follow() {
	batches, _, whole := r.m.Events(r.seq)
	if !whole {
		r.refresh(r.seen) // the entries not read since, from what they were last followed to
		r.resync(r.m.View())
		batches = nil
	}
	for _, b := range batches {
		if len(b.Events) == 0 {
			continue
		}
		r.refresh(b.At.Add(-time.Nanosecond))
		was := r.dark()
		for _, ev := range b.Events {
			if r.follows[ev.Key] {
				if ev.Gone {
					delete(r.sources, ev.Key)
				} else {
					r.sources[ev.Key] = ev.Value
				}
			}
		}
		r.lit(was, b.At)
		r.seq = b.Events[len(b.Events)-1].Seq
	}
	r.seen = r.clk.Now()
}

// dark says whether the machine had no AC as of seq, or not the controller: it was unpowered and takes no refresh.
func (r *Reports) dark() bool {
	_, out := r.sources[r.absent]
	return out || r.sources[statekey.UnitPower].Text == statekey.ACOff
}

// lit makes power coming back at at, where the controller was dark before, a start: no refresh due while it was gone is ever
// taken.
func (r *Reports) lit(was bool, at time.Time) {
	if was && !r.dark() && at.After(r.from) {
		r.from = at
	}
}

// refresh takes, for each entry, its last refresh at or before until, if it is after from and not taken yet, unless
// the machine has no AC. An entry dated after now, as a restore from a clock that was ahead leaves it, takes the
// refresh as a set-back clock's. An entry whose quantity the machine no longer holds holds.
func (r *Reports) refresh(until time.Time) {
	for _, e := range r.entries {
		r.take(e, until)
	}
}

// take is refresh of one entry.
func (r *Reports) take(e *entry, until time.Time) {
	looked()
	if r.dark() || r.stopped {
		return
	}
	at := lastRefresh(until, e.Every, e.phase)
	v, held := r.sources[statekey.Quantity(e.Of)]
	if held && at.After(r.from) && !at.Before(r.paused) && (at.After(e.at) || e.at.After(r.clk.Now())) {
		e.val, e.at, e.shown = v, at, r.clock.tell(at)
	}
}

// Held is every entry as of its last refresh, in id order.
func (r *Reports) Held() []ReportValue {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sync()
	out := make([]ReportValue, 0, len(r.entries))
	for id, e := range r.entries {
		out = append(out, ReportValue{ID: id, Value: e.val, At: e.at, Shown: e.shown})
	}
	slices.SortFunc(out, func(a, b ReportValue) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// maxHeldText bounds the text of a restored entry's value.
const maxHeldText = 4 << 10

// pause has the entries miss every refresh due before until, as a controller's reboot does, once they have taken
// those due by now. A reboot restarts what stopped the refresh, so it ends a stop.
func (r *Reports) pause(until time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sync()
	r.paused, r.stopped = until, false
}

// stop stops refreshing, or resumes it from the first refresh due after now: the refreshes missed stay missed.
func (r *Reports) stop(stop bool) error {
	if r == nil {
		return ErrNoReports
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) == 0 {
		return ErrNoReports
	}
	r.sync()
	if r.stopped && !stop {
		r.from = r.clk.Now()
	}
	r.stopped = stop
	return nil
}

// commit replaces every entry with hs, which prepare took. The entries then refresh from the next refresh due,
// never from the history the restore replaced. It ends a boot's pause and a stop, and never a halt.
func (r *Reports) commit(hs []ReportValue) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range hs {
		e := r.entries[h.ID]
		e.val, e.at, e.shown = h.Value, h.At, h.Shown
		if h.Shown.IsZero() {
			e.shown = h.At
		}
	}
	r.resync(r.m.View())
	r.from, r.stopped = r.clk.Now(), false
	if !r.paused.Equal(halted) {
		r.paused = time.Time{}
	}
}

// prepare says whether commit would take hs.
func (r *Reports) prepare(hs []ReportValue) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.check(hs)
}

// check takes hs only when it names each entry once, each value one the machine could hold and each instant its capture
// or one of its entry's refreshes since: one after now is history kept from a clock that was ahead.
func (r *Reports) check(hs []ReportValue) error {
	seen := map[string]bool{}
	for _, h := range hs {
		e, ok := r.entries[h.ID]
		if !ok || seen[h.ID] || !slices.Contains(machine.Validities, h.Value.Validity) || !utf8.ValidString(h.Value.Text) ||
			len(h.Value.Text) > maxHeldText || h.At.Before(lastRefresh(e.Captured, e.Every, e.phase)) ||
			!lastRefresh(h.At, e.Every, e.phase).Equal(h.At) && !h.At.Equal(e.Captured) {
			return ErrDurable
		}
		seen[h.ID] = true
	}
	if len(seen) != len(r.entries) {
		return ErrDurable
	}
	return nil
}
