// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

// bootOf is a start, or a reset of which n were ordered, with what its boot is given.
func bootOf(start, n uint64, b backend.Boot) backend.Order {
	op := backend.Start
	if n > 0 {
		op = backend.Reset
	}
	return backend.Order{Op: op, Start: start, Resets: n, Boot: b}
}

// orderOf is the guest's word of the order that its firmware has.
func orderOf(start, written uint64, entries string) machine.Command {
	return cmd(guest, machine.GuestOrder{Computer: "host", Start: start, Written: written, Entries: entries})
}

var (
	ignoring = cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultIgnoreOverride})
	barren   = cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultNoBoot})
	unset    = cmd(bmc, machine.Boot{Computer: "host", Disabled: true})
	again    = hostCycle(bmc, machine.HostReset)
)

const (
	ab = `["Boot0001","Boot0002"]`
	ba = `["Boot0002","Boot0001"]`
)

// Each start and reset carries all that the boot it begins is given, as the machine has it once the act is over.
func TestBootOfOrders(t *testing.T) {
	pxe := backend.Boot{Target: "Pxe"}
	t.Run("a request of each kind, with what a disabled one leaves", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, bootReq("UefiBootNext", "Boot0003", false), hostOn, bootReq("Pxe", "", true), again, unset, again, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "UefiBootNext", Next: "Boot0003"}),
			bootOf(1, 1, backend.Boot{Target: "Pxe"}), bootOf(1, 2, backend.Boot{}), resetOrder(backend.NMI, 1, 2))
	})
	t.Run("a setting staged for the boot is in it, and an order is counted as it is written", func(t *testing.T) {
		m, _, b := backed(t, nil)
		staged := cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEntries: ab}})
		applied(t, m, staged, hostOn, again, order("Boot0002", "Boot0001"), again, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}),
			bootOf(1, 1, backend.Boot{Entries: ab, Written: 1}), bootOf(1, 2, backend.Boot{Entries: ba, Written: 2}),
			resetOrder(backend.NMI, 1, 2))
	})
	t.Run("a boot armed to find nothing, or to ignore its request, is told so", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, bootReq("Pxe", "", false), barren, hostOn, hostOff)
		applied(t, m, cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultNoBoot, Clear: true}), ignoring, hostOn,
			nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Target: "Pxe", Nothing: true}), anOrder(backend.Kill, 1),
			anOrder(backend.Start, 2), anOrder(backend.NMI, 2))
	})
	t.Run("a start that a kill took the place of leaves its order to the next", func(t *testing.T) {
		m, _, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		defer machine.SetOrders(1)()
		applied(t, m, hostOff, order("Boot0002", "Boot0001"), hostOn, hostOff, hostOn)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 2), bootOf(3, 0, backend.Boot{Entries: ba, Written: 1}))
	})
	t.Run("a backend attached to a computer that runs, and one handed on to a new machine, are given it", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, bootReq("Pxe", "", true), order("Boot0002", "Boot0001"), hostOn)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		given := backend.Boot{Target: "Pxe", Entries: ba, Written: 1}
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		applied(t, next, again, nmi)
		wantOrders(t, b, bootOf(1, 0, given), bootOf(1, 1, given), resetOrder(backend.NMI, 1, 1))
	})
	t.Run("an order that came with the state is one written for the backend attached", func(t *testing.T) {
		s := standby()
		s[bootOrder] = valid(ab)
		m, _ := driven(t, rigOpts{state: s, hosts: none(machine.OSHonours)})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, hostOn, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}), anOrder(backend.NMI, 1))
	})
	t.Run("a restore that takes the order away, or brings one, is one written", func(t *testing.T) {
		m, _, b := backed(t, nil)
		without := saved(t, m)
		applied(t, m, order("Boot0001", "Boot0002"))
		with := saved(t, m)
		applied(t, m, hostOn, hostOff)
		mustRestore(t, m, without)
		refusedBy(t, m, orderOf(1, 1, ba), "order-written")
		applied(t, m, hostOn, hostOff)
		mustRestore(t, m, with)
		refusedBy(t, m, orderOf(2, 2, ba), "order-written")
		applied(t, m, hostOn, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}), anOrder(backend.Kill, 1),
			bootOf(2, 0, backend.Boot{Written: 2}), anOrder(backend.Kill, 2),
			bootOf(3, 0, backend.Boot{Entries: ab, Written: 3}), anOrder(backend.NMI, 3))
	})
	t.Run("an order that a restored state holds is one written", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, order("Boot0001", "Boot0002"))
		was := saved(t, m)
		applied(t, m, order("Boot0002", "Boot0001"), hostOn, hostOff)
		clk.Advance(time.Hour)
		mustRestore(t, m, was)
		applied(t, m, hostOn, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ba, Written: 1}), anOrder(backend.Kill, 1),
			bootOf(2, 0, backend.Boot{Entries: ab, Written: 2}), anOrder(backend.NMI, 2))
	})
	t.Run("a guest's own reset is made one of the machine's only where its boot has something to be given", func(t *testing.T) {
		for name, c := range map[string]struct {
			before []machine.Command // before the power-on
			during []machine.Command
			want   *backend.Boot // of the reset, nil where the guest's reset is left as it is
		}{
			"nothing": {},
			"a request taken by the boot": {before: []machine.Command{bootReq("Pxe", "", false)},
				during: []machine.Command{found}},
			"a request not yet taken":   {before: []machine.Command{bootReq("Pxe", "", false)}, want: &pxe},
			"a request that came since": {during: []machine.Command{found, bootReq("Pxe", "", false)}, want: &pxe},
			"a request that the boot will ignore": {during: []machine.Command{found, ignoring, bootReq("Pxe", "", false)},
				want: &backend.Boot{}},
			"a continuous one": {before: []machine.Command{bootReq("Pxe", "", true)}, during: []machine.Command{found},
				want: &backend.Boot{Target: "Pxe"}},
			"a continuous one withdrawn": {before: []machine.Command{bootReq("Pxe", "", true)},
				during: []machine.Command{found, unset}},
			"a one-time one withdrawn before it was taken": {before: []machine.Command{bootReq("Pxe", "", false)},
				during: []machine.Command{unset}, want: &backend.Boot{}},
			"a continuous one withdrawn before it was taken": {before: []machine.Command{bootReq("Pxe", "", true)},
				during: []machine.Command{unset}, want: &backend.Boot{}},
			"the setup withdrawn before it was opened": {before: []machine.Command{bootReq("BiosSetup", "", false)},
				during: []machine.Command{unset}, want: &backend.Boot{}},
			"an order written since": {during: []machine.Command{found, order("Boot0001", "Boot0002")},
				want: &backend.Boot{Entries: ab, Written: 1}},
			"an order it had": {before: []machine.Command{order("Boot0001", "Boot0002")},
				during: []machine.Command{found}},
			"an order that the guest made": {during: []machine.Command{found, orderOf(1, 0, ab)}},
			"armed to find nothing":        {during: []machine.Command{found, barren}, want: &backend.Boot{Nothing: true}},
		} {
			t.Run(name, func(t *testing.T) {
				m, _, b := backed(t, nil)
				applied(t, m, append(append(slices.Clone(c.before), hostOn), c.during...)...)
				first := b.Orders(t, 1)[0]
				applied(t, m, resetItself(1))
				wantBoot(t, m, cpuInit, "after the guest's reset")
				applied(t, m, nmi)
				if c.want == nil {
					wantOrders(t, b, first, anOrder(backend.NMI, 1))
					return
				}
				wantOrders(t, b, first, bootOf(1, 1, *c.want), resetOrder(backend.NMI, 1, 1))
			})
		}
	})
	t.Run("a guest's own reset with a pause armed is let go only after the reset it is made", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn, hang(memInit), bootReq("Pxe", "", false), resetItself(1), nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), bootOf(1, 1, pxe), resetOrder(backend.Resume, 1, 1),
			resetOrder(backend.NMI, 1, 1))
	})
}

// A boot consumes the request that it was given, and no other.
func TestRequestOfBackend(t *testing.T) {
	target := statekey.Region("host", statekey.BootTarget)
	t.Run("one written after the boot began waits for the next", func(t *testing.T) {
		for name, c := range map[string]machine.Command{"another target": bootReq("Hdd", "", false),
			"another enablement": bootReq("Pxe", "", true), "another entry": bootReq("Pxe", "Boot0001", false)} {
			m, _, _ := backed(t, nil)
			applied(t, m, bootReq("Pxe", "", false), hostOn, c, found)
			if _, ok := m.View().Value(bootConsumed); ok {
				t.Errorf("%s: the boot consumed it", name)
			}
			if read(m.View(), target)[target].Text == "" {
				t.Errorf("%s: it is gone", name)
			}
			applied(t, m, again, onceReset(found))
			if _, ok := m.View().Value(bootConsumed); !ok {
				t.Errorf("%s: the boot after did not consume it", name)
			}
		}
	})
	t.Run("one as the last, written once that was consumed, waits for a boot that is given it", func(t *testing.T) {
		pxe, setup := bootReq("Pxe", "", false), bootReq("BiosSetup", "", false)
		opened := cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Setup: true})
		for name, c := range map[string]struct {
			before []machine.Command // the handover
			resets uint64            // that the machine ordered by then
		}{
			"in the POST after the guest's own reset": {before: []machine.Command{pxe, hostOn, found, resetItself(1), pxe}},
			"after one that was ignored": {
				before: []machine.Command{pxe, ignoring, hostOn, found, resetItself(1), pxe}},
			"in the setup that the last one opened": {before: []machine.Command{setup, hostOn, opened, setup}},
			"after one that was withdrawn before any boot took it": {
				before: []machine.Command{pxe, hostOn, unset, resetItself(1), pxe}, resets: 1},
		} {
			m, _, _ := backed(t, nil)
			applied(t, m, c.before...)
			was := read(m.View(), bootConsumed, statekey.Region("host", statekey.BootIgnored))
			handover := func(resets uint64) machine.Command {
				return cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Resets: resets, Found: true})
			}
			applied(t, m, handover(c.resets))
			if read(m.View(), target)[target].Text == "" {
				t.Errorf("%s: it is gone", name)
			}
			if got := read(m.View(), bootConsumed, statekey.Region("host", statekey.BootIgnored)); !maps.Equal(got, was) {
				t.Errorf("%s: the boot recorded %+v, after %+v", name, got, was)
			}
			applied(t, m, cmd(guest, machine.GuestReset{Computer: "host", Start: 1, Resets: c.resets}), handover(c.resets+1))
			if read(m.View(), target)[target].Text != "" {
				t.Errorf("%s: the boot after did not consume it", name)
			}
			if _, ok := m.View().Value(statekey.Region("host", statekey.BootIgnored)); ok {
				t.Errorf("%s: the boot that was given it ignored it", name)
			}
		}
	})
	t.Run("one withdrawn and written again as it was, before the boot took it, is the boot's", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		pxe := bootReq("Pxe", "", false)
		applied(t, m, pxe, hostOn, unset, pxe, found)
		wantValue(t, m, bootConsumed, "Pxe", "the boot that was given the first")
		if read(m.View(), target)[target].Text != "" {
			t.Error("the second stands for another boot")
		}
	})
	t.Run("one that the boot could not be given is kept for the next", func(t *testing.T) {
		ungiven := machine.GuestBoot{Computer: "host", Start: 1, Found: true, Ungiven: true}
		for name, cs := range map[string][]machine.Command{
			"at the handover":                     {cmd(guest, ungiven)},
			"at a handover that a hung POST held": {hang(memInit), cmd(guest, ungiven), unhang()},
			"at the pick that follows nothing found": {cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Ungiven: true}),
				cmd(guest, ungiven)},
		} {
			m, _, b := backed(t, nil)
			applied(t, m, bootReq("Pxe", "", false), hostOn)
			applied(t, m, cs...)
			if _, ok := m.View().Value(bootConsumed); ok || read(m.View(), target)[target].Text != "Pxe" {
				t.Errorf("%s: the boot consumed it", name)
			}
			wantBoot(t, m, complete, name)
			applied(t, m, resetItself(1))
			applied(t, m, nmi)
			got := b.Orders(t, 1)
			for !slices.ContainsFunc(got, func(o backend.Order) bool { return o.Op == backend.NMI }) {
				got = b.Orders(t, len(got)+1)
			}
			if !slices.Contains(got, bootOf(1, 1, backend.Boot{Target: "Pxe"})) {
				t.Errorf("%s: the next boot is not given it: %+v", name, got)
			}
			applied(t, m, onceReset(found))
			wantValue(t, m, bootConsumed, "Pxe", name)
		}
	})
	t.Run("ignored is as the boot was given it", func(t *testing.T) {
		ignored := statekey.Region("host", statekey.BootIgnored)
		m, _, _ := backed(t, nil)
		applied(t, m, bootReq("Pxe", "", true), hostOn, ignoring, found)
		if _, ok := m.View().Value(ignored); ok {
			t.Error("a boot that took the request records it ignored, as the fault came after")
		}
		applied(t, m, again, onceReset(found))
		wantValue(t, m, ignored, "Pxe", "the boot that ignored it")
		applied(t, m, again)
		if v := read(m.View(), statekey.Faulted("host", statekey.FaultIgnoreOverride)); len(v) != 0 {
			t.Error("the fault outlives the boot that it was of")
		}
	})
	t.Run("the setup that a request asked for consumes it, and the POST stays where it is until a handover", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, bootReq("BiosSetup", "", false), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Setup: true}))
		wantValue(t, m, bootConsumed, "BiosSetup", "the request")
		wantBoot(t, m, memInit, "in the setup")
		if read(m.View(), target)[target].Text != "" {
			t.Error("a one-time request stands")
		}
		applied(t, m, found)
		wantBoot(t, m, complete, "at the handover that follows")
		wantValue(t, m, bootConsumed, "BiosSetup", "after the handover")
	})
	t.Run("the setup is no handover that a hung POST holds back", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, bootReq("BiosSetup", "", false), hostOn, hang(memInit),
			cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Setup: true}))
		wantValue(t, m, bootConsumed, "BiosSetup", "the request")
		applied(t, m, found)
	})
}

// The order that a guest's firmware has comes back from its own backend, and an order written since is not undone by it.
func TestGuestOrder(t *testing.T) {
	const stale = "order-written"
	t.Run("it is the machine's, and is not given back", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn)
		seq := m.View().Seq()
		applied(t, m, orderOf(1, 0, ab))
		wantValue(t, m, bootOrder, ab, "after the guest's word")
		bs := since(t, m, seq)
		cause, ok := machine.BootOrder{}, false
		if len(bs) == 1 {
			cause, ok = bs[0].Cause.Act.(machine.BootOrder)
		}
		if !ok || cause.Computer != "host" || !slices.Equal(cause.Entries, []string{"Boot0001", "Boot0002"}) ||
			bs[0].Cause.From != guest {
			t.Errorf("published %+v", bs)
		}
		applied(t, m, again, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), bootOf(1, 1, backend.Boot{Entries: ab}), resetOrder(backend.NMI, 1, 1))
	})
	t.Run("the start it is of may have ended, or been reset", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, again, orderOf(1, 0, ab), hostOff, orderOf(1, 0, ba))
		wantValue(t, m, bootOrder, ba, "told as the process ended")
		refusedBy(t, m, orderOf(2, 0, ab), "stale-start")
		refusedBy(t, m, orderOf(0, 0, ab), "stale-start")
	})
	t.Run("one read before an order that was written since is refused, given to a boot or not", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, order("Boot0002", "Boot0001"))
		refusedBy(t, m, orderOf(1, 0, ab), stale)
		applied(t, m, again)
		refusedBy(t, m, orderOf(1, 0, ab), stale)
		wantValue(t, m, bootOrder, ba, "the order written")
		applied(t, m, orderOf(1, 1, ab))
		wantValue(t, m, bootOrder, ab, "read since it was given")
	})
	t.Run("the last write wins over an order of the guest's that was not heard yet, whatever its text", func(t *testing.T) {
		const cb = `["Boot0003","Boot0002"]`
		ab2, ba2 := order("Boot0001", "Boot0002"), order("Boot0002", "Boot0001")
		staged := cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEntries: ab}})
		for name, write := range map[string]func(t *testing.T, m *machine.Core){
			"the same order":      func(t *testing.T, m *machine.Core) { applied(t, m, ab2) },
			"another and it back": func(t *testing.T, m *machine.Core) { applied(t, m, ba2, ab2) },
			"another and it back, with the guest heard between": func(t *testing.T, m *machine.Core) {
				applied(t, m, ba2)
				refusedBy(t, m, orderOf(1, 1, cb), stale)
				applied(t, m, ab2)
			},
			"with a request": func(t *testing.T, m *machine.Core) {
				applied(t, m, cmd(bmc, machine.Boot{Computer: "host", Disabled: true, Order: []string{"Boot0001", "Boot0002"}}))
			},
			"staged":     func(t *testing.T, m *machine.Core) { applied(t, m, staged) },
			"by restore": func(t *testing.T, m *machine.Core) { mustRestore(t, m, saved(t, m)) },
		} {
			t.Run(name, func(t *testing.T) {
				m, _, b := backed(t, nil)
				applied(t, m, ab2, hostOn)
				write(t, m)
				if name != "staged" { // which is not written before the POST that applies it
					refusedBy(t, m, orderOf(1, 1, cb), stale)
				}
				applied(t, m, again)
				refusedBy(t, m, orderOf(1, 1, cb), stale) // told as the process ended
				applied(t, m, again, orderOf(1, 2, cb), nmi)
				wantValue(t, m, bootOrder, cb, "once it was given")
				given := backend.Boot{Entries: ab, Written: 2}
				wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}), bootOf(1, 1, given), bootOf(1, 2, given),
					resetOrder(backend.NMI, 1, 2))
			})
		}
	})
	t.Run("an order that was written is so still for the machine that takes the backend", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, order("Boot0001", "Boot0002"), hostOn, order("Boot0001", "Boot0002"))
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		refusedBy(t, next, orderOf(1, 1, ba), stale)
		applied(t, next, again, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}), bootOf(1, 1, backend.Boot{Entries: ab, Written: 2}),
			resetOrder(backend.NMI, 1, 1))
	})
	t.Run("one written to the machine that takes the backend, before it does, is written", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		applied(t, m, order("Boot0001", "Boot0002"), hostOn)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		applied(t, next, order("Boot0001", "Boot0002"))
		next.TakeBackends(m)
		refusedBy(t, next, orderOf(1, 1, ba), stale)
		applied(t, next, again, nmi)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Entries: ab, Written: 1}), bootOf(1, 1, backend.Boot{Entries: ab, Written: 2}),
			resetOrder(backend.NMI, 1, 1))
	})
	t.Run("the machine that gives its backend up may be written an order as it does", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		begun, quit, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(ended)
			m.Do(order("Boot0001", "Boot0002"))
			close(begun)
			for {
				select {
				case <-quit:
					return
				default:
					m.Do(order("Boot0002", "Boot0001"))
				}
			}
		}()
		<-begun
		next.TakeBackends(m)
		close(quit)
		<-ended
	})
	t.Run("one that the boot could not be given is given at the guest's own reset, and then no more", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, order("Boot0002", "Boot0001"), hostOn,
			cmd(guest, machine.GuestBoot{Computer: "host", Start: 1, Found: true, OrderUngiven: true}))
		refusedBy(t, m, orderOf(1, 0, ab), stale)
		applied(t, m, resetItself(1), onceReset(found),
			cmd(guest, machine.GuestReset{Computer: "host", Start: 1, Resets: 1}), nmi)
		given := backend.Boot{Entries: ba, Written: 1}
		wantOrders(t, b, bootOf(1, 0, given), bootOf(1, 1, given), resetOrder(backend.NMI, 1, 1))
	})
	t.Run("what is no order, and another's word, is not taken", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn)
		for _, bad := range []string{"", "[]", "Boot0001", `[""]`, `{"a":1}`, `["Boot0001",1]`} {
			mustDo(t, m, orderOf(1, 0, bad), machine.Invalid)
		}
		act := orderOf(1, 0, ab).Act
		for _, from := range []machine.Source{operator, bmc, sched, {Kind: machine.Computer}} {
			if got := m.Do(cmd(from, act)); got.Outcome == machine.Applied {
				t.Errorf("from %+v: %+v", from, got)
			}
		}
		timed := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, timed, orderOf(1, 0, ab), machine.Unreachable)
	})
}
