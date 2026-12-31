// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"time"

	"github.com/sineferro/roost/platform/statekey"
)

// Instant is the machine as of one event sequence number; a protocol request reads exactly one.
type Instant interface {
	// Now is the instant the view was taken, on the machine's clock; its values are those of the last batch by then.
	Now() time.Time
	// Seq is the sequence number of the last event the view includes, 0 before the first.
	Seq() uint64
	// Value reads one key of machine state; false when the machine holds nothing under it.
	Value(key statekey.Key) (Value, bool)
	// Alarms are the alarms that the machine has, by name, and Standing the keys that it holds for those that stand, sorted.
	Alarms() []Alarm
	Standing() []statekey.Key
}

// Machine is one node's machine. Do applies one command whole before it returns; it never blocks on the
// clock, and once the machine's writer has stopped it answers Invalid, for the constraint Stopped.
//
// Events returns, oldest first, every batch holding an event after seq: a batch is never split, so an after in
// the middle of one returns that batch whole. It also returns a channel closed once a later batch is published,
// nil when none ever will be, and ok, false when batches after seq were dropped from the history kept.
//
// ClockAt is how far computer's RTC was ahead of the node's clock once every batch of the instant at was applied, whatever
// of the history was dropped since, as ClockHistory keeps it.
//
// LastChange is the sequence number of the last event of key, 0 for one that never changed, whatever of the history was
// dropped since. A key that is gone and is no quantity's is one that never changed.
type Machine interface {
	View() Instant
	Do(c Command) Result
	Events(after uint64) (batches []Batch, more <-chan struct{}, ok bool)
	ClockAt(computer string, at time.Time) time.Duration
	LastChange(key statekey.Key) uint64
}

// Value is one piece of machine state: a region's state, a firmware slot's version or a signal's reading.
// Text is decimal text for a number, so no float ever rounds it.
type Value struct {
	Text     string
	Validity Validity
}

// Validity says whether a value can be read; every reason but Valid leaves Text meaningless.
type Validity string

const (
	Valid      Validity = "valid"
	Unpowered  Validity = "unpowered"
	Absent     Validity = "absent"
	Failed     Validity = "failed"
	NotSampled Validity = "not-sampled"
)

// Validities are every validity a value may have.
var Validities = []Validity{Valid, Unpowered, Absent, Failed, NotSampled}

// Change is one key's new value, or its removal when Gone. The key of a limit goes with the reading that is back from it as the
// Value, a zero one where the signal reads nothing any more or a restore took the key away; any other goes with none.
type Change struct {
	Key   statekey.Key
	Value Value
	Gone  bool
}

// Event is one change with its place in the stream.
type Event struct {
	Seq uint64
	Change
}

// Batch is everything one command changed: one cause, one instant, consecutive sequence numbers. A command
// that changes nothing publishes no batch.
type Batch struct {
	Cause  Command
	At     time.Time
	Events []Event
	// Crosses is, by its key, what each signal that tells what crosses the edge of the machine would tell once the batch is done,
	// where it has no power. It is for what is around the machine: no controller can read it. Nobody may change it. It is beside
	// the values and not in them, as there are few of it and a long advance has millions of those.
	Crosses map[statekey.Key]string `json:",omitempty"`
}

// Last is the sequence number of the batch's last event.
func (b Batch) Last() uint64 { return b.Events[len(b.Events)-1].Seq }
