// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

func wrote(start uint64, text string) machine.Command {
	return cmd(guest, machine.GuestWrote{Computer: "host", Start: start, Text: text})
}

// The operator does not write to the console of a computer whose guest has it, and the answer says why.
func TestConsoleWriteOfBackend(t *testing.T) {
	t.Run("the operator's console write is refused", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		refusedBy(t, m, say("host", "hello"), "guest-console")
		if b, _, _ := m.Output("host", 0); len(b) != 0 {
			t.Errorf("the console holds %q after a refused write", b)
		}
		m, _, _ = backed(t, nil)
		refusedBy(t, m, say("host", "hello"), "guest-console")
	})
}

// What a computer's guest writes to its serial console is the console's output: any bytes, of any start it had whether it
// runs or not, and no state and no event of the machine.
func TestGuestOutput(t *testing.T) {
	t.Run("the guest's text is the output, in order, and is no event", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		seq := m.View().Seq()
		applied(t, m, wrote(1, "first "), wrote(1, "second"))
		wantOutput(t, m, 0, "first second", 0, "after two writes")
		nothingPublished(t, m, seq, "the guest's text")
	})
	t.Run("any bytes, and more than a snapshot's text may hold", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		text := "\x1b[2J\xff\xfe\x00" + strings.Repeat("x", 5<<10)
		applied(t, m, wrote(1, text))
		wantOutput(t, m, 0, text, 0, "after the write")
	})
	t.Run("a hook sees no step of it", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		r := &recorder{}
		m.Hook("bmc", r)
		applied(t, m, hostOn)
		before := len(r.told)
		applied(t, m, wrote(1, "text"))
		if len(r.told) != before {
			t.Errorf("the hook was told of %d steps for the guest's text", len(r.told)-before)
		}
	})
	t.Run("a write of an empty text, of an unknown computer, or from another source is none", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		mustDo(t, m, wrote(1, ""), machine.Invalid)
		mustDo(t, m, cmd(guest, machine.GuestWrote{Computer: "nowhere", Start: 1, Text: "x"}), machine.Invalid)
		for _, from := range []machine.Source{operator, bmc, sched, {Kind: machine.Computer, ID: "other"}} {
			mustDo(t, m, cmd(from, wrote(1, "x").Act), machine.Unreachable)
		}
		wantOutput(t, m, 0, "", 0, "after the refused writes")
	})
	t.Run("a computer the timers run takes no word of its guest", func(t *testing.T) {
		m, _ := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, hostOn)
		mustDo(t, m, wrote(1, "x"), machine.Unreachable)
	})
	t.Run("a start's last words come after its end, and still where the next start has begun", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, wrote(1, "before"), hostOff)
		applied(t, m, wrote(1, " and after"))
		wantOutput(t, m, 0, "before and after", 0, "after the guest's last words")
		applied(t, m, hostOn, wrote(1, ", late"))
		refusedBy(t, m, wrote(3, "early"), "stale-start")
		refusedBy(t, m, wrote(0, "never"), "stale-start")
		applied(t, m, wrote(2, " next"))
		wantOutput(t, m, 0, "before and after, late next", 0, "after the next start's text")
	})
	t.Run("a computer that never had a start takes none", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		refusedBy(t, m, wrote(0, "x"), "stale-start")
		refusedBy(t, m, wrote(1, "x"), "stale-start")
	})
	t.Run("the output is bounded, and keeps the last of it", func(t *testing.T) {
		defer machine.SetConsole(8, 4)()
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, wrote(1, "0123456789"), wrote(1, "abc"))
		wantOutput(t, m, 0, "56789abc", 5, "after more than it keeps")
	})
	t.Run("the output goes to the machine that takes over, with the text that comes after", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn, wrote(1, "one "))
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		next.TakeConsoles(m)
		applied(t, next, wrote(1, "two"))
		wantOutput(t, next, 0, "one two", 0, "in the new machine")
		mustDo(t, m, wrote(1, "x"), machine.Unreachable)
	})
}

// Text typed at the console of a computer a backend runs is an order, which the machine holds only as far as its bound, and
// which the writer never waits for.
func TestTypedToBackend(t *testing.T) {
	t.Run("what is typed reaches the backend as an order of the start that runs", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn)
		mustType(t, m, "reboot\n")
		wantOrders(t, b, anOrder(backend.Start, 1), backend.Order{Op: backend.Type, Start: 1, Data: "reboot\n"})
	})
	t.Run("a host that is off, in a reset, or never started takes nothing", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		wantType(t, m, "host", "x", false, false)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		wantType(t, m, "host", "x", false, false)
		clk.Advance(2 * time.Second)
		applied(t, m, hostOff)
		clk.Advance(time.Hour)
		wantType(t, m, "host", "x", false, false)
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.Kill, 1, 1))
	})
	t.Run("nothing is read back of it, and the machine has none to give", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		mustType(t, m, "text")
		wantTyped(t, m, "", "with a backend that is given what is typed")
	})
	t.Run("a stalled backend holds no more than the bound, and no typing waits for it", func(t *testing.T) {
		defer machine.SetConsole(64, 8)()
		m, _, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		for range 8 {
			mustType(t, m, "x")
		}
		wantType(t, m, "host", "y", false, true)
		wantType(t, m, "host", "", true, true)
		release()
		got := b.Orders(t, 2)
		if got[1].Op != backend.Type || got[1].Data != "xxxxxxxx" {
			t.Errorf("the backend got %+v, want the eight bytes in one order", got)
		}
		mustType(t, m, "again")
		wantOrders(t, b, anOrder(backend.Start, 1), backend.Order{Op: backend.Type, Start: 1, Data: "xxxxxxxx"},
			backend.Order{Op: backend.Type, Start: 1, Data: "again"})
	})
	t.Run("what waits is lost with a kill or a reset, and none of the rest is", func(t *testing.T) {
		for name, c := range map[string]struct {
			act  machine.Command
			want backend.Order
		}{
			"a kill":  {hostOff, anOrder(backend.Kill, 1)},
			"a reset": {hostCycle(bmc, machine.HostReset), resetOrder(backend.Reset, 1, 1)},
		} {
			t.Run(name, func(t *testing.T) {
				m, _, b := backed(t, nil)
				release := b.Stall()
				defer release()
				applied(t, m, hostOn)
				b.Orders(t, 1)
				mustType(t, m, "lost")
				applied(t, m, nmi, c.act)
				release()
				wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), c.want)
				if name == "a reset" {
					mustType(t, m, "kept")
					wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), c.want,
						backend.Order{Op: backend.Type, Start: 1, Resets: 1, Data: "kept"})
				}
			})
		}
	})
	t.Run("typings that are not read fill no slot, so that an order after them is still given", func(t *testing.T) {
		m, _, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		for range 2000 {
			mustType(t, m, "x")
		}
		applied(t, m, nmi)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), backend.Order{Op: backend.Type, Start: 1, Data: strings.Repeat("x", 2000)},
			anOrder(backend.NMI, 1))
	})
}
