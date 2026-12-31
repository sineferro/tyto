// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// Alarms are what a controller's logs need of its platform for the entries that tell of an alarm.
type Alarms struct {
	// Told is what the log of an alarm says of it at a change, and false where it says nothing.
	Told func(platform.Alarm, platform.AlarmLog, platform.LogChange) (platform.LogEntry, bool)
	// Own are the platform's alarms, which the machine goes back to where an operator's of the name is cleared.
	Own map[string]platform.Alarm
	// Limits are every limit of the platform.
	Limits []statekey.Key
}

// AlarmEntry is what an entry says of an alarm that stands, or is over: the alarm, the key of the machine that it waits for, and
// the entry with nothing left to fill.
type AlarmEntry struct {
	Alarm string
	Key   statekey.Key
	platform.LogEntry

	record *sel.Record // the entry's, nil where no record holds it
	seq    uint64      // the last machine event that the logs had taken as the entry was made or restored
	due    time.Time   // the instant at which the controller came up, of an entry made for that and not for an event
}

// LoggedAlarm is an entry that a log holds of an alarm: its path, and when it was made, on the controller's clock.
type LoggedAlarm struct {
	Path string
	At   time.Time
	*AlarmEntry
}

// LoggedAlarms are the entries of the controller's logs that tell of an alarm, but for those made after in: log by log, oldest
// first. One that a log dropped since in is not there.
func (s *Sim) LoggedAlarms(in machine.Instant) (out []LoggedAlarm) {
	b := s.book
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	for _, g := range b.logs {
		for _, a := range g.added {
			if a.Of != nil && a.Of.seq <= in.Seq() && !a.Of.due.After(in.Now()) {
				out = append(out, LoggedAlarm{g.entryPath(a.ID), a.At, a.Of})
			}
		}
	}
	return out
}

func (e *AlarmEntry) recorded() *AlarmEntry {
	if e.Event != nil {
		if r, err := e.Event.Record(); err == nil {
			e.record = &r
		}
	}
	return e
}

// alarms are what the logs know of the machine as of the last event that they took, which it may be past: its alarms, those that
// stand, and its limits.
type alarms struct {
	Alarms
	has     map[string]platform.Alarm
	stand   map[statekey.Key]string // by the key that is held while one stands, what its cause held
	numbers map[statekey.Key]string
	past    map[statekey.Key]struct{} // the limits that stand
}

// look has a know what snap holds.
func (a *alarms) look(snap machine.Instant) {
	a.has, a.stand = maps.Clone(a.Own), map[statekey.Key]string{}
	a.numbers, a.past = map[statekey.Key]string{}, map[statekey.Key]struct{}{}
	if a.Told == nil {
		return
	}
	if a.has == nil {
		a.has = map[string]platform.Alarm{}
	}
	for _, x := range snap.Alarms() {
		a.has[x.Name] = x.Alarm
	}
	for _, k := range snap.Standing() {
		v, _ := snap.Value(k)
		_, a.stand[k], _ = statekey.Since(v.Text)
	}
	for _, k := range a.Limits {
		if _, stands := snap.Value(k); stands {
			a.past[k] = struct{}{}
		}
		v, _ := snap.Value(statekey.LimitNumber(k.Owner(), k.Name()))
		a.numbers[k] = v.Text
	}
}

// pass has a know the limits that stand after evs, which are those of one instant: a reading may come back past several at once.
func (a *alarms) pass(evs []machine.Event) {
	for _, ev := range evs {
		switch {
		case ev.Key.Class() != statekey.LimitKey:
		case ev.Gone:
			delete(a.past, ev.Key)
		default:
			a.past[ev.Key] = struct{}{}
		}
	}
}

// clear says whether no limit of the side that k is of stands.
func (a *alarms) clear(k statekey.Key) bool {
	side, _, _ := strings.Cut(k.Name(), "-")
	for past := range a.past {
		if past.Owner() == k.Owner() && strings.HasPrefix(past.Name(), side+"-") {
			return false
		}
	}
	return true
}

// follow has a know of ev, and gives the change that it is of an alarm that logs may tell of, and false for any other. An alarm
// that was turned off or taken away is over without a word.
func (a *alarms) follow(ev machine.Event) (platform.LogChange, bool) {
	switch name := ev.Key.Owner(); ev.Key.Class() {
	case statekey.QuantityKey:
		if signal, limit, is := statekey.CutLimit(ev.Key.Name()); is && ev.Value.Text != "" {
			// One that is taken out ends as it was.
			a.numbers[statekey.Limit(signal, limit)] = ev.Value.Text
		}
	case statekey.AlarmSetKey:
		var set platform.Alarm
		own, is := a.Own[name]
		switch {
		case !ev.Gone && json.Unmarshal([]byte(ev.Value.Text), &set) == nil:
			a.has[name] = set
		case is:
			a.has[name] = own
		default:
			delete(a.has, name)
		}
	case statekey.AlarmKey:
		if ev.Gone {
			delete(a.stand, ev.Key)
			return a.change(ev.Key, ev.Value.Text, true), ev.Value.Validity == machine.Valid
		}
		_, a.stand[ev.Key], _ = statekey.Since(ev.Value.Text)
		return a.change(ev.Key, a.stand[ev.Key], false), true
	}
	return platform.LogChange{}, false
}

// change is that of the alarm of fact, the key that is held while it stands.
func (a *alarms) change(fact statekey.Key, text string, gone bool) platform.LogChange {
	k := statekey.Key(fact.Name())
	c := platform.LogChange{Key: k, Text: text, Gone: gone}
	if k.Class() == statekey.LimitKey {
		c.Limit, c.Clear = a.numbers[k], gone && a.clear(k)
	}
	return c
}

// tells appends what the logs say of the alarm of a name at c, which is at at; as the controller comes up, only what they say
// again then. seq is the event of the change, or the last one before the controller came up. It requires b.mu held.
func (b *logbook) tells(name string, c platform.LogChange, seq uint64, at time.Time, again bool) {
	a := b.seen.has[name]
	for _, l := range a.Log {
		g := b.named(l.In)
		if g == nil || again && !l.Standing {
			continue
		}
		e, says := b.seen.Told(a, l, c)
		if !says {
			continue
		}
		entry := l.Entry
		if c.Gone {
			entry = l.Clear
		}
		of := &AlarmEntry{Alarm: name, Key: c.Key, LogEntry: e, seq: seq}
		if again {
			of.due = at
		}
		b.append(g, AppendedEntry{Entry: entry, Of: of.recorded()}, at)
	}
}

// sound says whether e, of a snapshot, is an entry that a log could hold.
func (e *AlarmEntry) sound() bool {
	if e.Event != nil {
		if _, err := e.Event.Record(); err != nil {
			return false
		}
	}
	return e.Alarm != "" && e.Message != "" && slices.Contains([]string{"Event", "SEL", "Oem"}, e.EntryType) &&
		slices.Contains([]string{"OK", "Warning", "Critical"}, e.Severity)
}
