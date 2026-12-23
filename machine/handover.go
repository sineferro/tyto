// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"time"

	"github.com/sineferro/tyto/machine/backend"
)

// A handover the guest's firmware made while its POST was hung, which the machine keeps until the hang is cleared.
const (
	heldFound   = "found"
	heldNothing = "nothing"
)

// What a transaction notes of a held handover.
const (
	noteHold    backend.Op = "hold"    // a handover is held; its order's Data says which
	noteRelease backend.Op = "release" // the held handover is gone
)

// settled is the constraint of a guest's word about a boot that has no states left to walk.
const settled = "boot-settled"

// guestConsole is the constraint of an operator's write to the console of a computer whose guest has it.
const guestConsole = "guest-console"

// pause orders the guest of a computer a backend runs stopped, as its hung POST has it.
func (m *Core) pause(tx *txn, computer string) {
	if _, backed := m.backed[computer]; backed {
		tx.give(computer, backend.Pause)
	}
}

// guestBoot is the firmware of a computer's guest telling where its boot got. A POST whose states are not all walked is
// taken to its end at once: boot complete where the firmware handed over, which consumes a boot request, the host's no-boot
// state where it found nothing to boot, and no change where the host states none. A boot that found nothing ends there unless a
// person picks an entry in the firmware's shell or menu, whose handover completes it. A boot that has ended, one that a fault
// has find nothing, a computer that is in a transition and a host with no POST take nothing of it. While a POST hangs at a
// state that its walk has not passed, the guest is stopped, and the first word that comes is held until the hang is cleared.
func (m *Core) guestBoot(tx *txn, now time.Time, a GuestBoot) Result {
	c := a.Computer
	h := m.hosts[c]
	at := tx.text(Region(c, BootProgress))
	i := slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })
	_, none := tx.get(Faulted(c, FaultNoBoot))
	picked := a.Found && !none && at == h.NoBoot
	_, waiting := tx.holding(c) // the firmware of a guest that reset itself hands over before its BIOS has asked
	if len(h.Post) == 0 || at == h.Complete || i < 0 && at != BootNone && !picked || tx.text(Region(c, PowerRegion)) != PowerOn ||
		tx.busy(c) || m.backed[c].held != "" || waiting {
		return refused(settled)
	}
	if a.Ungiven {
		tx.give(c, noteSpent)
	}
	if a.OrderUngiven {
		tx.give(c, noteMissed)
	}
	if !picked && !a.Setup && m.hangs(tx, c) {
		held := heldNothing
		if a.Found {
			held = heldFound
		}
		m.pause(tx, c)
		tx.orders = append(tx.orders, hostOrder{computer: c, Order: backend.Order{Op: noteHold, Data: held}, at: tx.at})
		return Result{}
	}
	if a.Setup {
		m.consume(tx, c)
		return Result{}
	}
	m.settle(tx, now, c, a.Found)
	return Result{}
}

// hangs says whether the POST of a computer that has not ended hangs at the state it is at or at one it has yet to walk to.
func (m *Core) hangs(tx *txn, computer string) bool {
	post := m.hosts[computer].Post
	index := func(state string) int { return slices.IndexFunc(post, func(s Step) bool { return s.State == state }) }
	return index(tx.text(Faulted(computer, FaultPostHang))) >= max(index(tx.text(Region(computer, BootProgress))), 0)
}

// settle takes a computer's POST to its end at now, past the states it has not walked: boot complete where found, the
// no-boot state where not, and a computer with that fault armed always to the no-boot state, as a POST that is walked to its
// end does. Where there is none, the POST stays where it is and goes on with its steps. It says whether the POST ended.
func (m *Core) settle(tx *txn, now time.Time, computer string, found bool) bool {
	h := m.hosts[computer]
	if _, none := tx.get(Faulted(computer, FaultNoBoot)); none {
		found = false
	}
	if !found && h.NoBoot == "" {
		return false
	}
	tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Target == computer && p.Event == evProgress })
	if !found {
		m.progress(tx, computer, h.NoBoot, now)
		return true
	}
	at := tx.text(Region(computer, BootProgress))
	for _, s := range h.Post[slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })+1:] {
		m.progress(tx, computer, s.State, now)
	}
	m.consume(tx, computer)
	return true
}

// parked is how far off the step is that stands for a walk that waits for its guest's firmware: no clock comes to it, and the
// step is taken away when the firmware hands over or the walk ends. It keeps the transition a walk is, which a snapshot holds.
const parked = 100 * 365 * 24 * time.Hour
