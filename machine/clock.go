// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ClockOffset is the region holding how far ahead of the node's clock a computer's RTC is, in whole seconds, negative where
// it is behind. The node's clock plus it is the machine clock, which a host's guest sets and the controllers refer to. There
// is none while the two agree, and it outlives every loss of power, as a battery does.
const ClockOffset = "clock-offset"

// MaxClockOffset bounds how far a computer's RTC is from the node's clock in either direction.
const MaxClockOffset = 250 * 366 * 24 * time.Hour

// clockStep is the least change of the RTC that is a set: kernels write the RTC back now and then, a second off.
const clockStep = 2 * time.Second

// firstYear is the earliest year an RTC holds.
const firstYear = 1970

// GuestClock is the guest of a computer's start setting its RTC: Offset is how far ahead of the node's clock the RTC then
// is, in whole seconds, and not how far it moved. The computer takes it from its own Source, for the start that runs. A
// change of under two seconds from the offset held is no set, and nothing changes.
type GuestClock struct {
	Guest
	Offset time.Duration
}

// clockText is the text of an offset the region may hold: the whole seconds, canonical and not zero, within the bound.
func clockText(v string) (time.Duration, bool) {
	n, err := strconv.ParseInt(v, 10, 64)
	d := time.Duration(n) * time.Second
	return d, err == nil && n != 0 && strconv.FormatInt(n, 10) == v && d/time.Second == time.Duration(n) &&
		d >= -MaxClockOffset && d <= MaxClockOffset
}

// ClockOffsetOf is the offset of computer's RTC from the node's clock as v holds it, zero where it holds none.
func ClockOffsetOf(v Instant, computer string) time.Duration {
	val, _ := v.Value(Region(computer, ClockOffset))
	d, _ := clockText(val.Text)
	return d
}

// stamp is at as a region holds it: in RFC 3339 UTC, and after it each computer whose RTC is off the node's clock in tx, and
// by how many seconds, so that a date says what every clock was as it was made, however late it is read. With none off it is
// the date alone.
func (m *Core) stamp(tx *txn, at time.Time) string {
	text := at.UTC().Format(time.RFC3339Nano)
	for _, id := range slices.Sorted(maps.Keys(m.hw.Computers)) {
		if by := tx.text(Region(id, ClockOffset)); by != "" {
			text += " " + id + "=" + by
		}
	}
	return text
}

// StampOf reads the date text that a region holds: the instant on the node's clock, and how far ahead of it computer's RTC
// was then. It reports false for text that is none.
func StampOf(text, computer string) (at time.Time, ahead time.Duration, ok bool) {
	date, rest, more := strings.Cut(text, " ")
	at, err := time.Parse(time.RFC3339, date)
	if err != nil {
		return time.Time{}, 0, false
	}
	for more {
		var one string
		one, rest, more = strings.Cut(rest, " ")
		id, by, _ := strings.Cut(one, "=")
		d, ok := clockText(by)
		if !ok {
			return time.Time{}, 0, false
		}
		if id == computer {
			ahead = d
		}
	}
	return at, ahead, true
}

// maxClockSets bounds the sets that a ClockHistory keeps.
const maxClockSets = 256

// ClockHistory is the last changes of the RTC offsets that a machine made, oldest first, and when. It is kept apart from the
// batches, of which a machine that samples makes many, so that what is stamped late is stamped by the clock as it was. The
// zero value holds none.
type ClockHistory struct{ sets []clockSet }

type clockSet struct {
	computer string
	at       time.Time
	was      time.Duration
}

// Take keeps what b changed, before being the machine ahead of it.
func (h *ClockHistory) Take(b Batch, before Instant) {
	for _, ev := range b.Events {
		if !strings.HasSuffix(string(ev.Key), "."+ClockOffset) || ev.Key.Class() != RegionKey {
			continue
		}
		id := ev.Key.Owner()
		h.sets = append(h.sets[max(0, len(h.sets)-maxClockSets+1):], clockSet{id, b.At, ClockOffsetOf(before, id)})
	}
}

// At is the offset of computer's RTC once every batch of the instant at was applied, now being the machine as of the last
// batch taken. Before the sets that it keeps it is what the oldest of them changed.
func (h *ClockHistory) At(computer string, at time.Time, now Instant) time.Duration {
	ahead := ClockOffsetOf(now, computer)
	for _, s := range slices.Backward(h.sets) {
		if !s.at.After(at) {
			break
		}
		if s.computer == computer {
			ahead = s.was
		}
	}
	return ahead
}

// ClockOffsetIn is the offset of computer's RTC that ev makes, and false for an event that makes none.
func ClockOffsetIn(ev Event, computer string) (time.Duration, bool) {
	if ev.Key != Region(computer, ClockOffset) {
		return 0, false
	}
	d, _ := clockText(ev.Value.Text)
	return d, true
}

func (a GuestClock) form(m *Core, _ Source) (scope, bool) {
	// A reset leaves the RTC as it is, and what was said of it.
	return scope{guest: a.Guest, anyReset: true}, m.isComputer(a.Computer)
}

// do is a guest setting its RTC. An offset that is not whole seconds or is out of bounds is invalid, and so is one
// that puts the clock in a year the RTC cannot hold. A change of under two seconds from the offset held is applied and
// changes nothing: it is no set, but the RTC written back.
func (a GuestClock) do(m *Core, tx *txn, _ Source) Result {
	at := tx.at.Add(a.Offset)
	if a.Offset%time.Second != 0 || a.Offset < -MaxClockOffset || a.Offset > MaxClockOffset || at.Year() < firstYear ||
		at.Year() > clockLastYear {
		return invalid
	}
	key := Region(a.Computer, ClockOffset)
	held, _ := clockText(tx.text(key))
	if d := a.Offset - held; d > -clockStep && d < clockStep {
		return Result{}
	}
	if a.Offset == 0 {
		tx.drop(key)
	} else {
		tx.put(key, strconv.FormatInt(int64(a.Offset/time.Second), 10))
	}
	return Result{}
}

// clockLastYear is the last year a four-digit date holds.
const clockLastYear = 9999
