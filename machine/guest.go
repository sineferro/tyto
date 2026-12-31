// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// Guest is who says a word of a computer's guest: the guest of the computer's start numbered Start, as the orders to its backend
// count them.
type Guest struct {
	Computer string
	Start    uint64
}

// GuestOff is the guest of a computer's start turning itself off, as only a computer with a backend does. The computer
// takes it from its own Source, for the start that runs and of no boot before the last reset that the machine ordered of
// it: Resets is how many the guest had been through, as the orders to its backend count them. Lost is the guest gone though
// nothing told it to go: the computer turns off as it does for any guest's off, and a restart asked of its OS is forgotten.
// Cause is why, in words for a log, where the backend knows it.
type GuestOff struct {
	Guest
	Resets uint64
	Lost   bool
	Cause  string
}

func (a GuestOff) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, resets: a.Resets}, m.isComputer(a.Computer)
}

// do is a guest turning itself off: it is off already, so no guard or constraint keeps the computer on. One in a
// transition is left to what ends it, which resets the host or takes its power.
func (a GuestOff) do(m *Core, tx *txn, from Source) Result {
	if tx.busy(a.Computer) {
		return refused(InTransition)
	}
	note := noteLeave
	if a.Lost {
		note = noteForget
	}
	tx.give(a.Computer, note)
	m.turn(tx, tx.at, a.Computer, "power-off")
	tx.cause = Command{From: from, Act: Power{Computer: a.Computer, Op: Off}}
	return Result{}
}

// GuestReset is the guest of a computer's start resetting itself: the reset is over when the machine is told, and
// the host's POST begins at once. Resets is as in GuestOff.
type GuestReset struct {
	Guest
	Resets uint64
}

func (a GuestReset) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, resets: a.Resets}, m.isComputer(a.Computer)
}

// do is a guest resetting itself: the reset has happened, so none of its guards or time apply, and the POST begins
// at once, or once its BIOS has asked, which the end of the hold resets the guest for. One in a hold is the hold's.
func (a GuestReset) do(m *Core, tx *txn, from Source) Result {
	computer := a.Computer
	if tx.busy(computer) {
		return refused(InTransition)
	}
	tx.cause = Command{From: from, Act: Reset{Target: computer, Class: HostReset}}
	if tx.waiting(computer) {
		return Result{}
	}
	m.resetting(tx, Reset{Target: computer, Class: HostReset}, true)
	m.realiseChoices(tx, m.reach(computer, string(HostReset)), string(HostReset))
	if m.halts(tx, tx.at, computer) {
		return Result{}
	}
	if m.computers[computer].bios != nil {
		tx.give(computer, noteForget)
	} else {
		tx.give(computer, noteReboot)
	}
	// A pause given to the last boot may stop the new one.
	if _, armed := tx.get(statekey.Faulted(computer, statekey.FaultPostHang)); armed {
		tx.give(computer, backend.Resume)
	}
	if !m.awaitBIOS(tx, tx.at, computer) {
		m.post(tx, tx.at, computer)
	}
	return Result{}
}

// ResetWithin is a device in a computer asking for the computer's reset, as a management card on its bus may, while the start
// that it names runs. The machine takes it as any host reset, with its guards, its time and its order to the backend, and it
// is the computer's own act. Ask is a number of the device's own, from 1: the order of the reset that serves the asking
// carries it, or one that says that the reset will not come, as a restore took it away.
type ResetWithin struct {
	Guest
	Ask uint64
}

func (a ResetWithin) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, anyReset: true}, m.isComputer(a.Computer)
}

func (a ResetWithin) do(m *Core, tx *txn, from Source) Result {
	reset := Reset{Target: a.Computer, Class: HostReset}
	tx.cause = Command{From: from, Act: reset}
	r := m.reset(tx, tx.at, reset, false)
	if r.Outcome == "" && (r.Constraint == "" || r.Constraint == InTransition) {
		m.computers[a.Computer].att.asked = a.Ask
	}
	return r
}

// GuestOrder is the guest of a computer's start telling the order of boot entries its firmware has, in Entries as a JSON
// list, and Written how many orders it had been given when it read it, as the orders to its backend count them. The computer
// takes it from its own Source for any start it has had, unless an order was written since: the order is then the machine's.
type GuestOrder struct {
	Guest
	Entries string
	Written uint64
}

func (a GuestOrder) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, anyStart: true}, m.isComputer(a.Computer) && stagedText(statekey.BootEntries, a.Entries)
}

// do is a guest's firmware telling the order it has, which is the machine's order unless one was written since the
// one the guest was given.
func (a GuestOrder) do(m *Core, tx *txn, _ Source) Result {
	c := a.Computer
	if a.Written != m.computers[c].att.written || m.computers[c].ordered {
		return refused("order-written")
	}
	es, _ := backend.ParseEntries(a.Entries) // form has read it already
	tx.put(statekey.Region(c, statekey.BootEntries), backend.EntriesText(es))
	tx.cause = Command{From: Source{Kind: Computer, ID: c}, Act: BootOrder{Computer: c, Entries: es}}
	return Result{}
}

// GuestWrote is the guest of a computer's start writing Text, any bytes, to its serial console. It is no state of the machine
// and no event, and the computer takes it from its own Source for any start it has had, whether that runs or not.
type GuestWrote struct {
	Guest
	Text string
}

func (a GuestWrote) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, anyStart: true}, m.isComputer(a.Computer) && a.Text != ""
}

// do has nothing for a step to do: apply writes the text apart from any.
func (GuestWrote) do(*Core, *txn, Source) Result { return Result{} }

// heard is whether the machine takes the word of a computer's guest from from: only that computer's own source says it, and
// only of the start that runs and as of the last reset that the machine ordered of it, for a computer whose host a backend
// runs. A word of any start, as the console's text is, is told in the order it was made and so is in its place whatever start
// it is of: it is taken of any that the computer has had.
func (m *Core) heard(from Source, s scope) Result {
	switch a := m.computers[s.guest.Computer].att; {
	case a == nil || from != Source{Kind: Computer, ID: s.guest.Computer}:
		return Result{Outcome: Unreachable}
	case s.guest.Start == 0 || s.guest.Start > a.last,
		!s.anyStart && (s.guest.Start != a.last || !s.anyReset && s.resets != a.resets || !a.running):
		return refused(staleStart)
	}
	return Result{}
}

// wrote is the guest's text reaching its computer's console, which is no step of the machine: no view, event or hook sees it.
func (m *Core) wrote(c Command, w GuestWrote) Result {
	if r := m.gate(c); r.Outcome != "" {
		return r
	}
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	m.computers[w.Computer].out.write(w.Text)
	return Result{Outcome: Applied}
}
