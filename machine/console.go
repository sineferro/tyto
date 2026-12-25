// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// The most bytes of its output a computer's console keeps, and of what was typed to it that its host has not read.
var maxOutput, maxTyped = 64 << 10, 4 << 10

// ConsoleWrite is a computer's host writing Text to its serial console, as the operator has it do. A host that is not
// running writes nothing: the machine refuses it.
type ConsoleWrite struct{ Computer, Text string }

func (a ConsoleWrite) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.isComputer(a.Computer) && a.Text != "" && savable(a.Text)
}

func (a ConsoleWrite) do(m *Core, tx *txn, _ Source) Result {
	if m.computers[a.Computer].att != nil {
		return refused(guestConsole)
	}
	if !m.running(a.Computer) {
		return refused("not-running")
	}
	tx.wrote = append(tx.wrote, a)
	return Result{}
}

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
	for id, c := range m.computers {
		if on := m.running(id); on != c.run.on {
			m.pub.mu.Lock()
			close(c.run.changed)
			c.run.on, c.run.changed = on, make(chan struct{})
			m.pub.mu.Unlock()
		}
	}
}

// Running says whether computer's host runs, as Type has it, and gives a channel closed once that changes, nil when it never
// will or the machine has no such computer. A reset that holds the host is no state of the machine, so that no event need tell
// of it.
func (m *Core) Running(computer string) (on bool, changed <-chan struct{}) {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	c, ok := m.computers[computer]
	if !ok {
		return false, nil
	}
	return c.run.on, c.run.changed
}

// Output gives a copy of what computer's host wrote to its serial console after the first after bytes of it, as far as
// the console keeps it, and the position it starts at: past after by the bytes dropped unread, or the output's end where
// after is past that. It also gives a channel closed once the host writes more, nil when it never will or the machine has
// no such computer. A reader goes on at the position its bytes end at; one that begins at 0 is given all that is kept.
// The output outlives the host's power, its resets, a loss of AC and a restore.
func (m *Core) Output(computer string, after uint64) (b []byte, from uint64, more <-chan struct{}) {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	c, ok := m.computers[computer]
	if !ok {
		return nil, 0, nil
	}
	o := c.out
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
		c, known := m.computers[computer]
		if !known {
			return
		}
		running = m.running(computer)
		if a := c.att; a != nil {
			if took = running && a.running && len(b) <= maxTyped-a.queue.typing(); took && len(b) > 0 {
				a.queue.give(backend.Order{Op: backend.Type, Start: a.last, Resets: a.resets, Data: string(b)})
			}
			return
		}
		if took = running && len(b) <= maxTyped-len(c.typed); took {
			c.typed = append(c.typed, b...)
		}
	})
	return took, running
}

// Typed is the host of computer id reading what was typed to it, which it then holds no more; false when the machine has no
// such computer or has stopped. Where a backend runs the host, the guest reads what is typed itself, and there is none to give.
func (m *Core) Typed(id string) (b []byte, ok bool) {
	m.submit(func() {
		m.drain(m.now())
		var c *computer
		if c, ok = m.computers[id]; ok {
			b, c.typed = c.typed, nil
		}
	})
	return b, ok
}

// TakeConsoles has m go on with the consoles of from, a machine it replaces: the output with its positions, and what was
// typed to a host that runs on m.
func (m *Core) TakeConsoles(from *Core) {
	for id, c := range m.computers {
		kept, at, _ := from.Output(id, 0)
		typed, _ := from.Typed(id)
		m.submit(func() {
			if m.running(id) {
				c.typed = typed
			}
			m.pub.mu.Lock()
			defer m.pub.mu.Unlock()
			c.out.kept, c.out.end = kept, at+uint64(len(kept))
			c.out.wake()
		})
	}
}

// running says whether computer's host runs: it has power, and neither a reset nor the hardware holds it.
func (m *Core) running(computer string) bool {
	if _, halted := m.head.Value(statekey.Region(computer, statekey.Halted)); halted {
		return false
	}
	power := m.head.text(statekey.Region(computer, statekey.PowerRegion))
	return power == statekey.PoweringOff || power == statekey.PowerOn && requestIn(m.sched.due, computer) < 0
}

// console does to the consoles what tx holds for them.
func (m *Core) console(tx *txn) {
	for _, id := range tx.unread {
		m.computers[id].typed = nil
	}
	for _, w := range tx.wrote {
		m.pub.mu.Lock()
		m.computers[w.Computer].out.write(w.Text)
		m.pub.mu.Unlock()
	}
}
