// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	found        = handed(1)
	nowhere      = cmd(guest, machine.GuestBoot{Computer: "host", Start: 1})
	bootConsumed = statekey.Region("host", statekey.BootConsumed)
)

// progressOf is the states the host's boot progress took, in the batches after seq.
func progressOf(t testing.TB, m *machine.Core, seq uint64) []string {
	t.Helper()
	var out []string
	for _, b := range since(t, m, seq) {
		for _, e := range b.Events {
			if e.Key == hostBoot {
				out = append(out, e.Value.Text)
			}
		}
	}
	return out
}

func wantBoot(t testing.TB, m machine.Machine, state, why string) {
	t.Helper()
	wantValue(t, m, hostBoot, state, why)
}

// A computer whose host a backend runs walks its POST by the timers up to the last state before boot complete, and waits
// there for its guest's firmware to hand over.
func TestBootProgressOfBackend(t *testing.T) {
	t.Run("T-HOST-031", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, bootReq("Pxe", "", false), hostOn)
		wantBoot(t, m, cpuInit, "as the host powers on")
		clk.Advance(2*time.Second - time.Nanosecond)
		wantBoot(t, m, cpuInit, "just before the step")
		clk.Advance(time.Nanosecond)
		wantBoot(t, m, memInit, "at the step")
		clk.Advance(1000 * time.Hour)
		wantBoot(t, m, memInit, "long after the last step that the POST takes by itself")
		if _, ok := m.View().Value(bootConsumed); ok {
			t.Error("the boot request was consumed before the handover")
		}
		seq := m.View().Seq()
		applied(t, m, found)
		wantBoot(t, m, complete, "at the handover")
		if got := progressOf(t, m, seq); !slices.Equal(got, []string{complete}) {
			t.Errorf("the handover moved the progress through %v", got)
		}
		wantValue(t, m, bootConsumed, "Pxe", "the request the boot consumed")
		if _, ok := m.View().Value(bootTarget); ok {
			t.Error("a one-time boot request is still there after boot complete")
		}
		b := since(t, m, seq)
		if len(b) != 1 || b[0].Cause.Act != (machine.Progress{Computer: "host", State: complete}) || b[0].Cause.From != guest {
			t.Errorf("the handover's batches are %+v, want one caused by the host's progress", b)
		}
	})
	t.Run("a handover before the POST has walked its states passes the rest at once", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn)
		seq := m.View().Seq()
		applied(t, m, found)
		wantBoot(t, m, complete, "at an early handover")
		clk.Advance(time.Hour)
		if got := progressOf(t, m, seq); !slices.Equal(got, []string{complete}) {
			t.Errorf("the progress went through %v, and the POST's own step came too", got)
		}
	})
	t.Run("a POST of one state, boot complete, waits for the handover at none", func(t *testing.T) {
		hosts := map[string]machine.Host{"host": {Post: []machine.Step{{State: complete}}, Complete: complete,
			OS: machine.OSHonours}}
		m, clk := driven(t, rigOpts{state: standby(), hosts: hosts})
		attachTo(t, m, "host", machinetest.NewBackend())
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		wantBoot(t, m, statekey.BootNone, "with a POST of boot complete alone")
		applied(t, m, found)
		wantBoot(t, m, complete, "at the handover")
	})
	t.Run("a snapshot holds a host that waits, and its machine goes on from it", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		wantBoot(t, next, memInit, "in the machine that takes over")
		applied(t, next, found)
		wantBoot(t, next, complete, "at the handover")
		wantOrders(t, b, anOrder(backend.Start, 1))
	})
	t.Run("a computer the timers run completes by them, and takes no word of its firmware", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		wantBoot(t, m, complete, "an hour after power-on")
		mustDo(t, m, found, machine.Unreachable)
	})
}

// What does not count as a handover: another start's, one while the computer is in a transition, one after the boot ended, one
// of a host with no POST, and one from any source but the computer's own.
func TestHandoverRefused(t *testing.T) {
	t.Run("the word of a start that does not run, or of another's, changes nothing", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		for _, start := range []uint64{0, 2} {
			refusedBy(t, m, cmd(guest, machine.GuestBoot{Computer: "host", Start: start, Found: true}), "stale-start")
		}
		applied(t, m, hostOff)
		seq := m.View().Seq()
		refusedBy(t, m, found, "stale-start")
		nothingPublished(t, m, seq, "the word of a start that was killed")
	})
	t.Run("a word from any other source is not the computer's", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		seq := m.View().Seq()
		for _, from := range []machine.Source{operator, bmc, sched, {Kind: machine.Computer, ID: "other"}} {
			mustDo(t, m, cmd(from, found.Act), machine.Unreachable)
		}
		nothingPublished(t, m, seq, "words from outside the computer")
		wantBoot(t, m, cpuInit, "after them")
	})
	t.Run("a handover while the computer is in a reset or a power transition changes nothing", func(t *testing.T) {
		m, clk, _ := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		seq := m.View().Seq()
		refusedBy(t, m, found, "boot-settled")
		nothingPublished(t, m, seq, "a handover in a reset")
		clk.Advance(2 * time.Second)
		wantBoot(t, m, cpuInit, "when the reset ends, the POST begins")
		applied(t, m, onceReset(found))
		wantBoot(t, m, complete, "the guest's handover after the reset")
		applied(t, m, hostOff)
		seq = m.View().Seq()
		refusedBy(t, m, onceReset(found), "boot-settled")
		nothingPublished(t, m, seq, "a handover while the host powers off")
	})
	t.Run("a second word after the boot ended changes nothing", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, found)
		seq := m.View().Seq()
		refusedBy(t, m, found, "boot-settled")
		refusedBy(t, m, nowhere, "boot-settled")
		nothingPublished(t, m, seq, "words after boot complete")
	})
	t.Run("a second word of nothing to boot changes nothing", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, nowhere)
		seq := m.View().Seq()
		refusedBy(t, m, nowhere, "boot-settled")
		nothingPublished(t, m, seq, "a second word")
	})
	t.Run("a host with no POST takes none", func(t *testing.T) {
		m, _ := driven(t, rigOpts{state: standby(), hosts: map[string]machine.Host{"host": {OS: machine.OSHonours}}})
		attachTo(t, m, "host", machinetest.NewBackend())
		applied(t, m, hostOn)
		seq := m.View().Seq()
		refusedBy(t, m, found, "boot-settled")
		nothingPublished(t, m, seq, "a handover of a host with no POST")
	})
}

// Firmware that has nothing to boot ends the POST at the platform's no-boot state where it names one, and otherwise leaves the
// walk to go on as it was.
func TestNothingToBoot(t *testing.T) {
	t.Run("a one-time request is not consumed", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, bootReq("Pxe", "", false), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, nowhere)
		wantBoot(t, m, noBoot, "with nothing to boot")
		if _, ok := m.View().Value(bootConsumed); ok {
			t.Error("a boot that found nothing consumed the request")
		}
		clk.Advance(time.Hour)
		wantBoot(t, m, noBoot, "an hour after")
	})
	t.Run("a person may still pick an entry, whose handover completes the boot, with a hang armed too", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, bootReq("Pxe", "", false), hostOn, nowhere, hang(memInit))
		clk.Advance(time.Hour)
		wantBoot(t, m, noBoot, "before the pick")
		seq := m.View().Seq()
		applied(t, m, found)
		wantBoot(t, m, complete, "at the handover")
		if got := progressOf(t, m, seq); !slices.Equal(got, []string{complete}) {
			t.Errorf("the handover moved the progress through %v", got)
		}
		wantValue(t, m, bootConsumed, "Pxe", "the request the boot consumed")
		applied(t, m, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "Pxe"}), anOrder(backend.NMI, 1))
	})
	t.Run("a platform with no no-boot state stays where it is and walks on", func(t *testing.T) {
		hosts := map[string]machine.Host{"host": {Post: post, Complete: complete, OS: machine.OSHonours}}
		m, clk := driven(t, rigOpts{state: standby(), hosts: hosts})
		attachTo(t, m, "host", machinetest.NewBackend())
		applied(t, m, hostOn)
		seq := m.View().Seq()
		applied(t, m, nowhere)
		nothingPublished(t, m, seq, "nothing to boot where the platform names no state")
		clk.Advance(time.Hour)
		wantBoot(t, m, memInit, "where the walk ends")
	})
}

// A guest that resets begins its POST again, and a handover is then the next boot's.
func TestBootProgressAfterReset(t *testing.T) {
	t.Run("the guest's own reset begins the walk again", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn, found)
		applied(t, m, resetItself(1))
		wantBoot(t, m, cpuInit, "after the guest's reset")
		clk.Advance(time.Hour)
		wantBoot(t, m, memInit, "its walk")
		applied(t, m, found)
		wantBoot(t, m, complete, "its handover")
	})
	t.Run("a host reset of the machine's begins it at its end", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, found, hostCycle(bmc, machine.HostReset))
		wantBoot(t, m, statekey.BootNone, "while the reset holds the host")
		clk.Advance(2 * time.Second)
		wantBoot(t, m, cpuInit, "when it ends")
		applied(t, m, onceReset(found))
		wantBoot(t, m, complete, "after the handover of the new boot")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.NMI, 1, 1))
	})
	t.Run("a power cycle gives a new start whose handover is its own", func(t *testing.T) {
		m, clk, _ := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, found, hostCycle(bmc, machine.DCCycle))
		clk.Advance(time.Hour)
		wantBoot(t, m, memInit, "the walk of the second start")
		refusedBy(t, m, found, "stale-start")
		applied(t, m, handed(2))
		wantBoot(t, m, complete, "the second start's handover")
	})
}

// A computer armed to find nothing to boot shows the no-boot state, whatever its firmware says.
func TestNoBootableDeviceOfBackend(t *testing.T) {
	armed := cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultNoBoot})
	t.Run("the walk ends at the state, as the timers' does, and a handover after it is not taken", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, armed, bootReq("Pxe", "", false), hostOn)
		clk.Advance(time.Hour)
		wantBoot(t, m, noBoot, "the end of the walk")
		seq := m.View().Seq()
		refusedBy(t, m, found, "boot-settled")
		nothingPublished(t, m, seq, "a handover of a boot armed to find nothing")
		if _, ok := m.View().Value(bootConsumed); ok {
			t.Error("the boot consumed a request")
		}
	})
	t.Run("a handover before the walk ends is no completion", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, armed, bootReq("Pxe", "", false), hostOn, found)
		wantBoot(t, m, noBoot, "at a handover")
		if _, ok := m.View().Value(bootConsumed); ok {
			t.Error("the boot consumed a request")
		}
	})
	t.Run("one armed while the computer waits ends the wait at the handover", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, armed, found)
		wantBoot(t, m, noBoot, "at a handover of a boot armed late")
	})
}

// A hung POST stops the guest as the walk reaches the state, or at the handover if that comes first, and holds the handover
// until the hang is cleared, when the guest goes on and the boot completes once.
func TestHangOfBackend(t *testing.T) {
	const (
		start  = backend.Start
		pause  = backend.Pause
		resume = backend.Resume
		nmiOp  = backend.NMI
	)
	t.Run("a hang at a state holds the handover until it is cleared", func(t *testing.T) {
		t.Run("the walk reaches the state, and the handover that comes then is held until the clearing", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, bootReq("Pxe", "", false), hang(memInit), hostOn)
			clk.Advance(time.Hour)
			wantBoot(t, m, memInit, "at the hung state")
			applied(t, m, found)
			wantBoot(t, m, memInit, "with a handover held")
			if _, ok := m.View().Value(bootConsumed); ok {
				t.Error("the request was consumed while the POST hangs")
			}
			seq := m.View().Seq()
			applied(t, m, unhang())
			wantBoot(t, m, complete, "once the hang is cleared")
			if got := progressOf(t, m, seq); !slices.Equal(got, []string{complete}) {
				t.Errorf("the clearing moved the progress through %v", got)
			}
			wantValue(t, m, bootConsumed, "Pxe", "the request, consumed by the boot that was held")
			applied(t, m, nmi)
			wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "Pxe"}), anOrder(pause, 1), anOrder(pause, 1), anOrder(resume, 1),
				anOrder(nmiOp, 1))
		})
		t.Run("the handover comes first, and stops the guest", func(t *testing.T) {
			m, _, b := backed(t, nil)
			applied(t, m, hang(memInit), hostOn, found)
			wantBoot(t, m, cpuInit, "with a handover before the hung state")
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
		})
		t.Run("the walk goes on to the state after a handover is held, and the clearing ends the boot there", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hang(memInit), hostOn, found)
			clk.Advance(time.Hour)
			wantBoot(t, m, memInit, "the walk reaches the hung state")
			applied(t, m, unhang())
			wantBoot(t, m, complete, "after the clearing")
		})
		t.Run("the first word that is held stands", func(t *testing.T) {
			m, _, _ := backed(t, nil)
			applied(t, m, hang(memInit), hostOn, nowhere)
			refusedBy(t, m, found, "boot-settled")
			applied(t, m, unhang())
			wantBoot(t, m, noBoot, "the nothing that was held")
		})
		t.Run("a hang cleared with no handover seen lets the walk go on, and the guest's handover end it", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, hang(cpuInit), hostOn)
			clk.Advance(time.Hour)
			wantBoot(t, m, cpuInit, "at the hung state")
			applied(t, m, unhang())
			clk.Advance(time.Hour)
			wantBoot(t, m, memInit, "once the hang is cleared")
			applied(t, m, found, nmi)
			wantBoot(t, m, complete, "at the handover")
			wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(resume, 1), anOrder(nmiOp, 1))
		})
		t.Run("a hang armed while the walk stands at its state stops the guest", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hang(memInit), nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
			applied(t, m, found)
			wantBoot(t, m, memInit, "with a handover held")
		})
		t.Run("a hang armed at a state the walk has passed, or after boot complete, stops nothing", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, hostOn, found)
			clk.Advance(time.Hour)
			applied(t, m, hang(cpuInit), unhang(), nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(resume, 1), anOrder(nmiOp, 1))
		})
	})
	t.Run("a hang moved to a state the walk has passed is cleared", func(t *testing.T) {
		t.Run("with a handover held, the boot completes", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, bootReq("Pxe", "", false), hang(memInit), hostOn)
			clk.Advance(time.Hour)
			applied(t, m, found, hang(cpuInit))
			wantBoot(t, m, complete, "once the hang holds no longer")
			wantValue(t, m, bootConsumed, "Pxe", "the request the boot consumed")
			applied(t, m, nmi)
			wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "Pxe"}), anOrder(pause, 1), anOrder(pause, 1), anOrder(resume, 1),
				anOrder(nmiOp, 1))
		})
		t.Run("with none, the guest goes on to its handover", func(t *testing.T) {
			m, clk, b := backed(t, nil)
			applied(t, m, hang(memInit), hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hang(cpuInit))
			wantBoot(t, m, memInit, "with the guest going on")
			applied(t, m, found, nmi)
			wantBoot(t, m, complete, "at the handover")
			wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(resume, 1), anOrder(nmiOp, 1))
		})
	})
	t.Run("a hang moved to a state ahead lets the guest go on to it, and keeps a handover that is held", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, hang(cpuInit), hostOn)
		applied(t, m, hang(memInit))
		clk.Advance(time.Hour)
		wantBoot(t, m, memInit, "at the state the hang moved to")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(resume, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
		m, _, b = backed(t, nil)
		applied(t, m, hang(cpuInit), hostOn, found, hang(memInit), nmi)
		wantBoot(t, m, cpuInit, "with a handover held, and the hang ahead")
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
	})
	t.Run("a hang cleared in a transition completes no boot by the handover that was held", func(t *testing.T) {
		for name, act := range map[string]machine.Command{"a reset": hostCycle(bmc, machine.HostReset), "a power-off": hostOff} {
			t.Run(name, func(t *testing.T) {
				m, clk, _ := backed(t, slow)
				applied(t, m, hang(memInit), hostOn)
				clk.Advance(time.Hour)
				applied(t, m, found, act)
				was := m.View()
				applied(t, m, unhang())
				now, _ := m.View().Value(hostBoot)
				if before, _ := was.Value(hostBoot); now != before {
					t.Errorf("the boot reads %q, and %q before the hang was cleared", now.Text, before.Text)
				}
			})
		}
	})
	t.Run("a press that asks the OS to go down keeps the handover held for the boot it does not end", func(t *testing.T) {
		for name, act := range map[string]machine.Command{"the power button": press, "a graceful shutdown": shutdown} {
			t.Run(name, func(t *testing.T) {
				m, clk, b := backed(t, nil)
				applied(t, m, bootReq("Pxe", "", false), hang(memInit), hostOn)
				clk.Advance(time.Hour)
				applied(t, m, found, act, unhang())
				wantBoot(t, m, complete, "once the hang is cleared")
				wantValue(t, m, bootConsumed, "Pxe", "the request, consumed by the boot that was held")
				applied(t, m, nmi)
				wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "Pxe"}), anOrder(pause, 1), anOrder(pause, 1),
					anOrder(backend.Press, 1), anOrder(resume, 1), anOrder(nmiOp, 1))
			})
		}
	})
	t.Run("a hang that is armed before the power comes stops the guest at its start", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hang(cpuInit), hostOn, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
	})
	t.Run("a hang cleared while the computer is off gives no order that runs, and the next boot is free", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, hang(memInit), hostOn, hostOff, unhang(), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, handed(2))
		wantBoot(t, m, complete, "the boot after the hang was cleared off")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(backend.Kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("a kill, a reset and a loss of AC with a hang standing leave the next boot to its own walk", func(t *testing.T) {
		for name, c := range map[string]struct {
			acts []machine.Command
			own  machine.Command
		}{
			"a forced off":        {[]machine.Command{hostOff, hostOn}, handed(2)},
			"a host reset":        {[]machine.Command{hostCycle(bmc, machine.HostReset)}, onceReset(handed(1))},
			"a loss of AC":        {[]machine.Command{feedOff, feedOn, hostOn}, handed(2)},
			"the guest's own off": {[]machine.Command{turnedOff(1), hostOn}, handed(2)},
		} {
			t.Run(name, func(t *testing.T) {
				m, clk, _ := backed(t, nil)
				applied(t, m, hang(memInit), hostOn, found)
				clk.Advance(time.Hour)
				applied(t, m, c.acts...)
				clk.Advance(time.Hour)
				wantBoot(t, m, memInit, "the walk of the next boot, hung again")
				applied(t, m, unhang())
				wantBoot(t, m, memInit, "once the hang is cleared: the held handover went with the boot it was of")
				clk.Advance(time.Hour)
				applied(t, m, c.own)
				wantBoot(t, m, complete, "at the new boot's own handover")
			})
		}
	})
	t.Run("the hang stands across a move to a new machine, and clearing it there goes on", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, hang(memInit), hostOn, found)
		clk.Advance(time.Hour)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		applied(t, next, unhang())
		wantBoot(t, next, complete, "after the new machine cleared the hang")
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(pause, 1), anOrder(resume, 1))
	})
	t.Run("a backend attached to a computer that stands at a hung state is stopped after its start", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, hang(memInit), hostOn)
		clk.Advance(time.Hour)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1))
	})
	t.Run("a stopped guest that is reset goes on, and is stopped again where the walk reaches the state", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hang(memInit), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		clk.Advance(2 * time.Second)
		wantBoot(t, m, cpuInit, "after the reset")
		clk.Advance(2 * time.Second)
		wantBoot(t, m, memInit, "at the hung state again")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), resetOrder(backend.Reset, 1, 1), resetOrder(pause, 1, 1),
			resetOrder(nmiOp, 1, 1))
	})
	t.Run("a guest that resets itself as its pause is under way is let go, and stopped again at the state", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, hang(memInit), hostOn, found, resetItself(1))
		clk.Advance(2 * time.Second)
		wantBoot(t, m, memInit, "the new boot's walk")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1), anOrder(resume, 1), anOrder(pause, 1), anOrder(nmiOp, 1))
	})
	t.Run("a held nothing to boot, released, leaves a person's pick to complete the boot", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hang(memInit), hostOn, nowhere, unhang())
		wantBoot(t, m, noBoot, "once the hang is cleared")
		applied(t, m, found)
		wantBoot(t, m, complete, "at the pick")
	})
	t.Run("a held nothing to boot, released on a platform with no no-boot state, lets the walk go on", func(t *testing.T) {
		hosts := map[string]machine.Host{"host": {Post: post, Complete: complete, OS: machine.OSHonours}}
		m, clk := driven(t, rigOpts{state: standby(), hosts: hosts})
		attachTo(t, m, "host", machinetest.NewBackend())
		applied(t, m, hang(cpuInit), hostOn, nowhere, unhang())
		clk.Advance(time.Hour)
		wantBoot(t, m, memInit, "where the walk ends")
		applied(t, m, found)
		wantBoot(t, m, complete, "at a later handover")
	})
	t.Run("of the resets that wait for a stalled backend past the bound the last stays, with the full count", func(t *testing.T) {
		m, _, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		defer machine.SetOrders(2)()
		for range 5 {
			applied(t, m, hostCycle(bmc, machine.HostReset))
		}
		release()
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), resetOrder(backend.Reset, 1, 5), resetOrder(nmiOp, 1, 5))
	})
	t.Run("of the pauses and resumes that wait for a stalled backend only the last stays", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		clk.Advance(2 * time.Second)
		defer machine.SetOrders(2)()
		for range 5 {
			applied(t, m, hang(memInit), unhang())
		}
		applied(t, m, hang(memInit))
		release()
		wantOrders(t, b, anOrder(start, 1), anOrder(pause, 1))
	})
}
