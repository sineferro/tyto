// SPDX-License-Identifier: BSD-3-Clause

package machinetest

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var _ machine.Machine = (*Machine)(nil)

// Script answers one command, given the state it arrives to, and lists what it changes. Only an applied
// command may change anything.
type Script func(c machine.Command, s machine.Instant) (machine.Result, []machine.Change)

// Machine is a scripted machine: it records every command, answers each by its script, and publishes what the
// script changed as one batch. Without a script every command is invalid. Safe for concurrent use; a script
// must not call back into its machine.
type Machine struct {
	clk      clock.Clock
	mu       sync.Mutex
	script   Script
	state    map[statekey.Key]machine.Value // replaced, never changed, so a view may share it
	seq      uint64
	batches  []machine.Batch
	commands []machine.Command
	clocks   machine.ClockHistory
	changed  map[statekey.Key]uint64 // the sequence number of each key's last event
	more     chan struct{}
	forgot   uint64 // the last sequence number dropped from batches
	stopped  bool
}

// New returns a machine on clk holding state.
func New(clk clock.Clock, state map[statekey.Key]machine.Value) *Machine {
	m := &Machine{clk: clk, state: map[statekey.Key]machine.Value{}, changed: map[statekey.Key]uint64{},
		more: make(chan struct{})}
	maps.Copy(m.state, state)
	return m
}

// Script sets how the machine answers commands from now on.
func (m *Machine) Script(s Script) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script = s
}

// Commands lists every command Do received, in order.
func (m *Machine) Commands() []machine.Command {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]machine.Command, len(m.commands))
	for i, c := range m.commands {
		out[i] = copyCommand(c)
	}
	return out
}

// copyCommand copies the slices and maps an act holds, so neither its caller nor a reader of the record can
// change the other's.
func copyCommand(c machine.Command) machine.Command {
	switch a := c.Act.(type) {
	case machine.BootOrder:
		a.Entries = slices.Clone(a.Entries)
		c.Act = a
	case machine.Together:
		a.Acts = slices.Clone(a.Acts)
		for i, one := range a.Acts {
			a.Acts[i] = copyCommand(machine.Command{Act: one}).Act
		}
		c.Act = a
	case machine.ChooseAll:
		a.Choices = slices.Clone(a.Choices)
		c.Act = a
	case machine.Stage:
		a.Settings = maps.Clone(a.Settings)
		c.Act = a
	case machine.Boot:
		a.Order = slices.Clone(a.Order)
		c.Act = a
	}
	return c
}

// Publish applies changes as one batch caused by cause, as a scheduled transition or another writer would.
// No changes publish nothing.
func (m *Machine) Publish(cause machine.Command, changes ...machine.Change) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publish(copyCommand(cause), changes)
}

func (m *Machine) publish(cause machine.Command, changes []machine.Change) {
	if len(changes) == 0 || m.stopped {
		return
	}
	before, state := m.now(), maps.Clone(m.state)
	b := machine.Batch{Cause: cause, At: m.clk.Now()}
	for _, c := range changes {
		m.seq++
		b.Events = append(b.Events, machine.Event{Seq: m.seq, Change: c})
		m.changed[c.Key] = m.seq
		if c.Gone {
			if c.Key.Class() != statekey.QuantityKey {
				delete(m.changed, c.Key)
			}
			delete(state, c.Key)
		} else {
			state[c.Key] = c.Value
		}
	}
	m.state = state
	m.batches = append(m.batches, b)
	m.clocks.Take(b, before)
	close(m.more)
	m.more = make(chan struct{})
}

func (m *Machine) View() machine.Instant {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now()
}

func (m *Machine) now() view { return view{now: m.clk.Now(), seq: m.seq, state: m.state} }

func (m *Machine) Do(c machine.Command) machine.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands = append(m.commands, copyCommand(c))
	switch {
	case m.stopped:
		return machine.Result{Outcome: machine.Invalid, Constraint: machine.Stopped}
	case m.script == nil:
		return machine.Result{Outcome: machine.Invalid}
	}
	res, changes := m.script(c, m.now())
	if res.Outcome != machine.Applied && len(changes) > 0 {
		panic("machinetest: the script changed state for a command it did not apply")
	}
	m.publish(copyCommand(c), changes)
	return res
}

// Forget drops every batch that ends at or before seq, as a machine that keeps only recent history does.
func (m *Machine) Forget(seq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := 0
	for i < len(m.batches) && m.batches[i].Last() <= seq {
		m.forgot = m.batches[i].Last()
		i++
	}
	m.batches = m.batches[i:]
}

// Stop stops the machine's writer: every later command is invalid, nothing more is published, and every
// channel Events handed out is closed.
func (m *Machine) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.stopped {
		m.stopped = true
		close(m.more)
	}
}

func (m *Machine) Events(after uint64) ([]machine.Batch, <-chan struct{}, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, _ := slices.BinarySearchFunc(m.batches, after, func(b machine.Batch, seq uint64) int {
		if b.Last() <= seq {
			return -1
		}
		return 1
	})
	out := slices.Clone(m.batches[i:])
	for j := range out {
		out[j].Cause = copyCommand(out[j].Cause)
		out[j].Events = slices.Clone(out[j].Events)
	}
	if m.stopped {
		return out, nil, after >= m.forgot
	}
	return out, m.more, after >= m.forgot
}

// ClockAt outlives Forget.
func (m *Machine) ClockAt(computer string, at time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clocks.At(computer, at, m.now())
}

// LastChange outlives Forget.
func (m *Machine) LastChange(key statekey.Key) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changed[key]
}

type view struct {
	now   time.Time
	seq   uint64
	state map[statekey.Key]machine.Value
}

func (s view) Now() time.Time { return s.now }
func (s view) Seq() uint64    { return s.seq }

// Alarms are those that the state holds the text of, and no platform's.
func (s view) Alarms() []machine.Alarm {
	var out []machine.Alarm
	for _, k := range slices.Sorted(maps.Keys(s.state)) {
		a := machine.Alarm{Name: k.Owner(), Given: true}
		if k.Class() == statekey.AlarmSetKey && json.Unmarshal([]byte(s.state[k].Text), &a.Alarm) == nil {
			out = append(out, a)
		}
	}
	return out
}

func (s view) Standing() []statekey.Key {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(s.state)),
		func(k statekey.Key) bool { return k.Class() != statekey.AlarmKey })
}

func (s view) Value(key statekey.Key) (machine.Value, bool) {
	v, ok := s.state[key]
	return v, ok
}
