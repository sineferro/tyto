// SPDX-License-Identifier: BSD-3-Clause

package machine

import "slices"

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

// Type types b to computer's host at its serial console, and gives how many bytes of it the host took, and whether the
// host runs. One that does not takes none, and one that does takes no more than it has room for until what it holds is
// read. What it has not read is lost when it loses its power or is reset, and at a restore; no snapshot holds it.
func (m *Core) Type(computer string, b []byte) (n int, running bool) {
	m.submit(func() {
		m.drain(m.clk.Now())
		if running = m.running(computer); !running {
			return
		}
		n = min(len(b), maxTyped-len(m.typed[computer]))
		m.typed[computer] = append(m.typed[computer], b[:n]...)
	})
	return n, running
}

// Typed is computer's host reading what was typed to it, which it then holds no more; false when the machine has no such
// computer or has stopped.
func (m *Core) Typed(computer string) (b []byte, ok bool) {
	m.submit(func() {
		m.drain(m.clk.Now())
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
