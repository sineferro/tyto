// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"time"
)

// BIOSWait is how long a host's start is held for its BIOS to ask its controller what to boot. A real BIOS waits in POST for the
// answer of its controller, which a firmware that is slow to start, or one that is busy, gives late; past the wait it boots as
// it has no request.
const BIOSWait = 10 * time.Second

// evAsk is the hold itself: a host's start waits, and the transition is the end of the wait.
const evAsk = "bios-ask"

const staleAsk = "stale-ask"

// BIOS is what plays a computer's BIOS for a host that starts: it asks the computer's controller for the boot request, and
// answers the machine with a Boot act that carries Ask, from the controller. Ask is called once for each start of the computer
// that holds, a reset's included, its guest's own too, on a goroutine of its own, and the machine never waits for it; the
// answer comes any time in the wait or not at all.
type BIOS interface {
	Ask(computer string, ask uint64)
}

// askOf is an ask that is to be told to a computer's BIOS.
type askOf struct {
	computer string
	ask      uint64
}

// AttachBIOS has the host of computer held at each power-on and each host reset, its guest's own too, for b, in place of
// starting at once. The computer must be one of the machine's hosts and have none yet, or AttachBIOS is ErrConfig.
func (m *Core) AttachBIOS(computer string, b BIOS) error {
	err := ErrConfig
	if !m.submit(func() {
		m.drain(m.now())
		if _, hosted := m.hosts[computer]; b == nil || !hosted || m.bios[computer] != nil {
			return
		}
		m.bios[computer] = b
		err = nil
	}) {
		return ErrStopped
	}
	return err
}

// starts is a computer's power coming on: its host starts, after the wait for its BIOS where it has one.
func (m *Core) starts(tx *txn, at time.Time, computer string) {
	if !m.holdFor(tx, at, computer) {
		m.runners[computer].start(tx, at, computer)
	}
}

// restarts is a host reset of a computer ending: its POST begins again, after the wait for its BIOS where it has one, as a
// BIOS reads its controller's boot request at every POST.
func (m *Core) restarts(tx *txn, at time.Time, computer string) {
	if !m.holdFor(tx, at, computer) {
		m.runners[computer].reset(tx, at, computer)
	}
}

// holdFor has a computer's start wait for its BIOS, and says whether it has one. A held host has not begun its POST, so
// a last boot's progress that a start state kept is gone from the hold's start.
func (m *Core) holdFor(tx *txn, at time.Time, computer string) bool {
	if m.bios[computer] == nil {
		return false
	}
	if _, hasBoot := tx.get(Region(computer, BootProgress)); hasBoot {
		m.progress(tx, computer, BootNone, at)
	}
	tx.sched = append(tx.sched, pending{Due: at.Add(BIOSWait), Target: computer, Event: evAsk})
	tx.asking = append(tx.asking, computer)
	return true
}

// letStart starts the host whose hold ended: a guest that runs still, as one does through a reset's hold, is reset.
func (m *Core) letStart(tx *txn, at time.Time, computer string) {
	if a, backed := m.backed[computer]; backed && a.running {
		m.runners[computer].reset(tx, at, computer)
		return
	}
	m.runners[computer].start(tx, at, computer)
}

// holding says whether a computer's start waits for its BIOS, and for how long.
func (tx *txn) holding(computer string) (pending, bool) {
	i := slices.IndexFunc(tx.sched, func(p pending) bool { return p.Target == computer && p.Event == evAsk })
	if i < 0 {
		return pending{}, false
	}
	return tx.sched[i], true
}

// answered takes the end of the hold that the controller's answer a is of, and says whether there was one: an answer to a hold
// that is over, or of an earlier start, is of none.
func (m *Core) answered(tx *txn, a Boot) bool {
	i := slices.IndexFunc(tx.sched, func(p pending) bool { return p.Target == a.Computer && p.Event == evAsk })
	if i < 0 || m.asked[a.Computer] != a.Ask {
		return false
	}
	tx.sched = slices.Delete(tx.sched, i, i+1)
	tx.answered = append(tx.answered, a.Computer)
	return true
}

// unasked is the hold ending with no answer: the host starts with no boot request, which one from before is no part of.
func (m *Core) unasked(tx *txn, at time.Time, computer string) {
	m.boot(tx, Boot{Computer: computer})
	tx.answered = append(tx.answered, computer)
	m.letStart(tx, at, computer)
}

// holds numbers the holds that tx began, and takes those it ended, as the commit of it.
func (m *Core) holds(tx *txn) {
	for _, c := range tx.answered {
		delete(m.asked, c)
	}
	for _, c := range tx.asking {
		m.askBIOS(c)
	}
}

// askBIOS numbers a hold of computer and has its BIOS asked of it.
func (m *Core) askBIOS(computer string) {
	m.asks[computer]++
	m.asked[computer] = m.asks[computer]
	m.toAsk = append(m.toAsk, askOf{computer, m.asks[computer]})
}

// reask numbers anew each hold that an install leaves where the computer has a BIOS, and has it asked: an answer of before the
// install is to a hold that is no more.
func (m *Core) reask() {
	for _, p := range m.sched {
		if p.Event == evAsk && m.bios[p.Target] != nil {
			m.askBIOS(p.Target)
		}
	}
}

// tellBIOS has each BIOS of this step's holds asked, which is not waited for.
func (m *Core) tellBIOS() {
	for _, a := range m.toAsk {
		go m.bios[a.computer].Ask(a.computer, a.ask)
	}
	m.toAsk = m.toAsk[:0]
}
