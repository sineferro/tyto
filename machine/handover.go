// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// GuestBoot is the firmware of a computer's start telling where its boot got: it handed over to what it boots (Found), or found
// nothing to boot. The machine takes it while the boot has states left to walk, and a handover also from the no-boot state,
// where a person picked what to boot, and no other time. Resets is as in GuestOff. Setup is the firmware opening the setup that
// the boot request asked for: the request is consumed, and the boot stays where it is until a handover. Ungiven is a boot
// that could not be given its request, which the machine keeps for the next, and OrderUngiven one that could not be given the
// order written last, which is given again.
type GuestBoot struct {
	Guest
	Resets  uint64
	Found   bool
	Setup   bool
	Ungiven bool

	OrderUngiven bool
}

func (a GuestBoot) form(m *Core, _ Source) (scope, bool) {
	return scope{guest: a.Guest, resets: a.Resets}, m.isComputer(a.Computer)
}

// do is the firmware of a computer's guest telling where its boot got. A POST whose states are not all walked is
// taken to its end at once: boot complete where the firmware handed over, which consumes a boot request, the host's no-boot
// state where it found nothing to boot, and no change where the host states none. A boot that found nothing ends there unless a
// person picks an entry in the firmware's shell or menu, whose handover completes it. A boot that has ended, one that a fault
// has find nothing, a computer that is in a transition and a host with no POST take nothing of it. While a POST hangs at a
// state that its walk has not passed, the guest is stopped, and the first word that comes is held until the hang is cleared.
func (a GuestBoot) do(m *Core, tx *txn, from Source) Result {
	c := a.Computer
	h := m.hosts[c]
	at := tx.text(statekey.Region(c, statekey.BootProgress))
	i := slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })
	_, none := tx.get(statekey.Faulted(c, statekey.FaultNoBoot))
	picked := a.Found && !none && at == h.NoBoot
	waiting := tx.waiting(c) // the firmware of a guest that reset itself hands over before its BIOS has asked
	if len(h.Post) == 0 || at == h.Complete || i < 0 && at != statekey.BootNone && !picked ||
		tx.text(statekey.Region(c, statekey.PowerRegion)) != statekey.PowerOn ||
		tx.busy(c) || m.computers[c].att.handover != "" || waiting {
		return refused(bootOver)
	}
	if a.Ungiven {
		tx.give(c, noteSpent)
	}
	if a.OrderUngiven {
		tx.give(c, noteMissed)
	}
	switch {
	case a.Setup:
		m.consume(tx, c)
	case !picked && m.hangs(tx, c):
		kept := keptNothing
		if a.Found {
			kept = keptFound
		}
		m.pause(tx, c)
		tx.orders = append(tx.orders, hostOrder{computer: c, Order: backend.Order{Op: noteKeep, Data: kept}, at: tx.at})
	default:
		m.endPOST(tx, tx.at, c, a.Found)
	}
	tx.cause = Command{From: from, Act: Progress{Computer: c, State: tx.text(statekey.Region(c, statekey.BootProgress))}}
	return Result{}
}

// A handover the guest's firmware made while its POST was hung, which the machine keeps until the hang is cleared.
const (
	keptFound   = "found"
	keptNothing = "nothing"
)

// What a transaction notes of a kept handover.
const (
	noteKeep backend.Op = "hold"    // a handover is kept; its order's Data says which
	noteDrop backend.Op = "release" // the kept handover is gone
)

// bootOver is the constraint of a guest's word about a boot that has no states left to walk.
const bootOver = "boot-settled"

// guestConsole is the constraint of an operator's write to the console of a computer whose guest has it.
const guestConsole = "guest-console"

// pause orders the guest of a computer a backend runs stopped, as its hung POST has it.
func (m *Core) pause(tx *txn, computer string) {
	if m.firmware(computer) != nil {
		tx.give(computer, backend.Pause)
	}
}

// hangs says whether the POST of a computer that has not ended hangs at the state it is at or at one it has yet to walk to.
func (m *Core) hangs(tx *txn, computer string) bool {
	post := m.hosts[computer].Post
	index := func(state string) int { return slices.IndexFunc(post, func(s Step) bool { return s.State == state }) }
	return index(tx.text(statekey.Faulted(computer, statekey.FaultPostHang))) >=
		max(index(tx.text(statekey.Region(computer, statekey.BootProgress))), 0)
}

// endPOST takes a computer's POST to its end at now, past the states it has not walked: boot complete where found, the
// no-boot state where not, and a computer with that fault armed always to the no-boot state, as a POST that is walked to its
// end does. Where there is none, the POST stays where it is and goes on with its steps. It says whether the POST ended.
func (m *Core) endPOST(tx *txn, now time.Time, computer string, found bool) bool {
	h := m.hosts[computer]
	if _, none := tx.get(statekey.Faulted(computer, statekey.FaultNoBoot)); none {
		found = false
	}
	if !found && h.NoBoot == "" {
		return false
	}
	tx.cancel(computer, evProgress)
	if !found {
		m.progress(tx, computer, h.NoBoot, now)
		return true
	}
	at := tx.text(statekey.Region(computer, statekey.BootProgress))
	for _, s := range h.Post[slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })+1:] {
		m.progress(tx, computer, s.State, now)
	}
	m.consume(tx, computer)
	return true
}

// parked is how far off the step is that stands for a walk that waits for its guest's firmware: no clock comes to it, and the
// step is taken away when the firmware hands over or the walk ends. It keeps the transition a walk is, which a snapshot holds.
const parked = 100 * 365 * 24 * time.Hour
