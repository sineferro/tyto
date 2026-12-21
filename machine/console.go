// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"

	"github.com/sineferro/tyto/machine/backend"
)

// The most bytes of its output a computer's console keeps, and of what was typed to it that its host has not read.
var maxOutput, maxTyped = 64 << 10, 4 << 10

// ConsoleWrite is a computer's host writing Text to its serial console, as the operator has it do. A host that is not
// running writes nothing: the machine refuses it.
type ConsoleWrite struct{ Computer, Text string }

func (ConsoleWrite) act() {}

// output is what a computer's host has written to its serial console: the last of it, which ends at position end.
type output struct {
	kept []byte
	end  uint64
	more chan struct{}
}

func (o *output) write(text string) {
	o.kept = append(o.kept, text...)
	o.kept = o.kept[max(len(o.kept)-maxOutput, 0):]
	o.end += uint64(len(text))
	o.wake()
}

func (o *output) wake() {
	close(o.more)
	o.more = make(chan struct{})
}

// hostRun is whether a computer's host runs, as readers see it.
type hostRun struct {
	on      bool
	changed chan struct{}
}

// turned shows readers which hosts run, and wakes those who wait for one of which that changed.
func (m *Core) turned() {
	for id, r := range m.hostRuns {
		if on := m.running(id); on != r.on {
			m.mu.Lock()
			r.on = on
			close(r.changed)
			r.changed = make(chan struct{})
			m.mu.Unlock()
		}
	}
}

// Running says whether computer's host runs, as Type has it, and gives a channel closed once that changes, nil when it never
// will or the machine has no such computer. A reset that holds the host is no state of the machine, so that no event need tell
// of it.
func (m *Core) Running(computer string) (on bool, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.hostRuns[computer]
	if !ok {
		return false, nil
	}
	return r.on, r.changed
}

// Output gives a copy of what computer's host wrote to its serial console after the first after bytes of it, as far as
// the console keeps it, and the position it starts at: past after by the bytes dropped unread, or the output's end where
// after is past that. It also gives a channel closed once the host writes more, nil when it never will or the machine has
// no such computer. A reader goes on at the position its bytes end at; one that begins at 0 is given all that is kept.
// The output outlives the host's power, its resets, a loss of AC and a restore.
func (m *Core) Output(computer string, after uint64) (b []byte, from uint64, more <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outputs[computer]
	if !ok {
		return nil, 0, nil
	}
	from = min(max(after, o.end-uint64(len(o.kept))), o.end)
	return slices.Clone(o.kept[uint64(len(o.kept))-(o.end-from):]), from, o.more
}

// Type types b to computer's host at its serial console, and says whether the host took it, and whether the host runs. One
// that does not takes nothing, and one that does takes b whole, or nothing of it where it has no room for that until what it
// holds is read. What it has not read is lost when it loses its power or is reset, and at a restore; no snapshot holds it.
// Where a backend runs the host, took is that the machine has it for the backend: the guest reads it from there, the backend
// holds only so much that the guest has not read, and what comes past that is lost, as no one here can tell.
func (m *Core) Type(computer string, b []byte) (took, running bool) {
	m.submit(func() {
		m.drain(m.now())
		running = m.running(computer)
		if a := m.backed[computer]; a != nil {
			if took = running && a.running && len(b) <= maxTyped-a.queue.typing(); took && len(b) > 0 {
				a.queue.give(backend.Order{Op: backend.Type, Start: a.last, Resets: a.resets, Data: string(b)})
			}
			return
		}
		if took = running && len(b) <= maxTyped-len(m.typed[computer]); took {
			m.typed[computer] = append(m.typed[computer], b...)
		}
	})
	return took, running
}

// Typed is computer's host reading what was typed to it, which it then holds no more; false when the machine has no such
// computer or has stopped. Where a backend runs the host, the guest reads what is typed itself, and there is none to give.
func (m *Core) Typed(computer string) (b []byte, ok bool) {
	m.submit(func() {
		m.drain(m.now())
		if _, ok = m.hw.Computers[computer]; ok {
			b = m.typed[computer]
			delete(m.typed, computer)
		}
	})
	return b, ok
}

// TakeConsoles has m go on with the consoles of from, a machine it replaces: the output with its positions, and what was
// typed to a host that runs on m.
func (m *Core) TakeConsoles(from *Core) {
	for id := range m.hw.Computers {
		kept, at, _ := from.Output(id, 0)
		typed, _ := from.Typed(id)
		m.submit(func() {
			if m.running(id) {
				m.typed[id] = typed
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			o := m.outputs[id]
			o.kept, o.end = kept, at+uint64(len(kept))
			o.wake()
		})
	}
}

// running says whether computer's host runs: it has power, and no reset holds it.
func (m *Core) running(computer string) bool {
	if _, known := m.hw.Computers[computer]; !known {
		return false
	}
	switch m.head.text(Region(computer, PowerRegion)) {
	case PowerOn:
		return !(&txn{sched: m.sched}).busy(computer)
	case PoweringOff:
		return true
	}
	return false
}

// console does to the consoles what tx holds for them.
func (m *Core) console(tx *txn) {
	for _, id := range tx.unread {
		delete(m.typed, id)
	}
	if tx.wrote.Text != "" {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.outputs[tx.wrote.Computer].write(tx.wrote.Text)
	}
}
