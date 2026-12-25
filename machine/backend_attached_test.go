// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	isoA = "//share.example/iso/a.iso"
	isoB = "http://images.example/b.iso"
	// holdsA and holdsAB are the media a backend is told of when one slot, or both, hold an image.
	holdsA  = `{"VirtualMedia1":"` + isoA + `"}`
	holdsAB = `{"VirtualMedia1":"` + isoA + `","VirtualMedia2":"` + isoB + `"}`
)

// carrying is an order of the start n that carries the media and the cables out, as the machine holds them whole.
func carrying(op backend.Op, n uint64, media, cables string) backend.Order {
	return backend.Order{Op: op, Start: n, Attached: backend.Attached{Media: media, Cables: cables}}
}

// A backend is told what is attached to its computer and which cables are out, whole each time, so that it needs no memory.
func TestBackendAttached(t *testing.T) {
	const (
		start = backend.Start
		media = backend.Media
		cable = backend.Cable
	)
	t.Run("a start carries what is attached and which cables are out, though they changed while it was off", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, attach("VirtualMedia2", isoB), attach("VirtualMedia1", isoA), pull("host", "eth1", true),
			pull("host", "eth0", true), hostOn)
		wantOrders(t, b, carrying(start, 1, holdsAB, `["eth0","eth1"]`))
	})
	t.Run("a computer that runs is told of each change, and of one that changes nothing, nothing", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn)
		step := func(n int, c machine.Command, want backend.Order) {
			t.Helper()
			applied(t, m, c)
			if got := b.Orders(t, n); got[n-1] != want {
				t.Errorf("order %d is %+v, want %+v", n, got[n-1], want)
			}
		}
		step(2, attach("VirtualMedia1", isoA), carrying(media, 1, holdsA, ""))
		applied(t, m, attach("VirtualMedia1", isoA))
		step(3, pull("host", "eth0", true), carrying(cable, 1, holdsA, `["eth0"]`))
		applied(t, m, pull("host", "eth0", true), pull("host", "eth1", false))
		step(4, attach("VirtualMedia1", ""), carrying(media, 1, "", `["eth0"]`))
		step(5, pull("host", "eth0", false), carrying(cable, 1, "", ""))
		applied(t, m, nmi)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["eth0"]`),
			carrying(media, 1, "", `["eth0"]`), carrying(cable, 1, "", ""), anOrder(backend.NMI, 1))
	})
	t.Run("a computer that is off is told nothing, and its next start carries the state", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn, hostOff, attach("VirtualMedia1", isoA), pull("host", "eth0", true), hostOn)
		wantOrders(t, b, carrying(start, 1, "", ""), anOrder(backend.Kill, 1), carrying(start, 2, holdsA, `["eth0"]`))
	})
	t.Run("a reset carries it too", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn, attach("VirtualMedia1", isoA))
		b.Orders(t, 2)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		want := resetOrder(backend.Reset, 1, 1)
		want.Attached = backend.Attached{Media: holdsA}
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), want)
	})
}

// wantOrdersTo requires the backend to have been given these orders by the time it is given the last of them, which is the
// order of the act the test made last.
func wantOrdersTo(t *testing.T, b *machinetest.Backend, want ...backend.Order) {
	t.Helper()
	got := b.Orders(t, 1)
	for got[len(got)-1] != want[len(want)-1] {
		got = b.Orders(t, len(got)+1)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the backend got %+v\nwant %+v", got, want)
	}
}

// Of the orders that wait for a slow backend, the last of each of these ops is the one that counts.
func TestBackendAttachedWaits(t *testing.T) {
	const (
		start = backend.Start
		media = backend.Media
		cable = backend.Cable
	)
	stalled := func(t *testing.T) (*machine.Core, *machinetest.Backend, func()) {
		t.Helper()
		m, _, b := backed(t, nil)
		release := b.Stall()
		t.Cleanup(release)
		applied(t, m, hostOn)
		b.Orders(t, 1)
		return m, b, release
	}
	t.Run("a newer takes the place of the one that waits, and the last order says it all", func(t *testing.T) {
		m, b, release := stalled(t)
		applied(t, m, attach("VirtualMedia1", isoA), attach("VirtualMedia1", isoB), pull("host", "p", true),
			pull("host", "q", true), attach("VirtualMedia2", isoA), nmi)
		release()
		wantOrdersTo(t, b, carrying(start, 1, "", ""), carrying(cable, 1, `{"VirtualMedia1":"`+isoB+`"}`, `["p","q"]`),
			carrying(media, 1, `{"VirtualMedia1":"`+isoB+`","VirtualMedia2":"`+isoA+`"}`, `["p","q"]`), anOrder(backend.NMI, 1))
	})
	t.Run("one that waits before a reset stays, for the newer cannot pass the reset", func(t *testing.T) {
		m, b, release := stalled(t)
		applied(t, m, attach("VirtualMedia1", isoA), hostCycle(bmc, machine.HostReset), attach("VirtualMedia1", isoB), nmi)
		release()
		reset, later := resetOrder(backend.Reset, 1, 1), carrying(media, 1, `{"VirtualMedia1":"`+isoB+`"}`, "")
		reset.Attached, later.Resets = backend.Attached{Media: holdsA}, 1
		marker := anOrder(backend.NMI, 1)
		marker.Resets = 1
		wantOrdersTo(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), reset, later, marker)
	})
	t.Run("one that waits before a kill stays, and what follows the kill carries the state", func(t *testing.T) {
		m, b, release := stalled(t)
		applied(t, m, pull("host", "p", true), hostOff, pull("host", "q", true), hostOn, nmi)
		release()
		wantOrdersTo(t, b, carrying(start, 1, "", ""), carrying(cable, 1, "", `["p"]`), anOrder(backend.Kill, 1),
			carrying(start, 2, "", `["p","q"]`), anOrder(backend.NMI, 2))
	})
	t.Run("past the bound the newer takes the place of all that wait, and is never dropped", func(t *testing.T) {
		defer machine.SetOrders(2)()
		m, b, release := stalled(t)
		applied(t, m, nmi, nmi, attach("VirtualMedia1", isoA), attach("VirtualMedia1", isoB), pull("host", "p", true),
			pull("host", "q", true))
		release()
		wantOrders(t, b, carrying(start, 1, "", ""), anOrder(backend.NMI, 1), anOrder(backend.NMI, 1),
			carrying(media, 1, `{"VirtualMedia1":"`+isoB+`"}`, ""),
			carrying(cable, 1, `{"VirtualMedia1":"`+isoB+`"}`, `["p","q"]`))
	})
	t.Run("past the bound the newer takes the place of one that waits before a reset", func(t *testing.T) {
		defer machine.SetOrders(2)()
		m, b, release := stalled(t)
		applied(t, m, attach("VirtualMedia1", isoA), hostCycle(bmc, machine.HostReset), attach("VirtualMedia1", isoB))
		release()
		reset, later := resetOrder(backend.Reset, 1, 1), carrying(media, 1, `{"VirtualMedia1":"`+isoB+`"}`, "")
		reset.Attached, later.Resets = backend.Attached{Media: holdsA}, 1
		wantOrders(t, b, carrying(start, 1, "", ""), reset, later)
	})
	t.Run("a kill past the bound takes them, and the next start carries the state", func(t *testing.T) {
		defer machine.SetOrders(2)()
		m, b, release := stalled(t)
		applied(t, m, nmi, nmi, attach("VirtualMedia1", isoA), hostOff, hostOn)
		release()
		wantOrders(t, b, carrying(start, 1, "", ""), anOrder(backend.Kill, 1), carrying(start, 2, holdsA, ""))
	})
	t.Run("a backend that never returns from one holds up nothing but its own orders", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn)
		b.Orders(t, 1)
		release := b.Stall()
		defer release()
		applied(t, m, attach("VirtualMedia1", isoA))
		b.Orders(t, 2)
		for range 500 {
			applied(t, m, pull("host", "p", true), pull("host", "p", false))
		}
		applied(t, m, pull("host", "p", true))
		wantValue(t, m, statekey.Unplugged("host", "p"), "", "with the backend held in an order")
		release()
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["p"]`))
	})
}

// A computer's backend ends up with the state of the machine that has it, however it came by it.
func TestBackendAttachedFollows(t *testing.T) {
	const (
		start = backend.Start
		media = backend.Media
		cable = backend.Cable
	)
	t.Run("a machine that takes the backends tells it what it holds, where the old one told it another", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		applied(t, from, hostOn, pull("host", "eth0", true))
		b.Orders(t, 2)
		snap := atRest(t, from)
		applied(t, from, pull("host", "eth0", false), attach("VirtualMedia1", isoA))
		b.Orders(t, 4)
		m := installed(t, snap, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		m.TakeBackends(from)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(cable, 1, "", `["eth0"]`), carrying(cable, 1, "", ""),
			carrying(media, 1, holdsA, ""), carrying(media, 1, "", `["eth0"]`), carrying(cable, 1, "", `["eth0"]`))
	})
	t.Run("one that holds what it was told is told nothing", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		applied(t, from, hostOn, attach("VirtualMedia1", isoA), pull("host", "eth0", true))
		b.Orders(t, 3)
		m := successor(t, from, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		m.TakeBackends(from)
		applied(t, m, nmi)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["eth0"]`),
			anOrder(backend.NMI, 1))
	})
	t.Run("a restore does the same, and tells a computer that is off nothing", func(t *testing.T) {
		m, _, b := backed(t, nil)
		off := saved(t, m)
		applied(t, m, hostOn, attach("VirtualMedia1", isoA), pull("host", "eth0", true))
		b.Orders(t, 3)
		mustRestore(t, m, off)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["eth0"]`),
			anOrder(backend.Kill, 1))
		applied(t, m, attach("VirtualMedia2", isoB), hostOn)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["eth0"]`),
			anOrder(backend.Kill, 1), carrying(start, 2, `{"VirtualMedia2":"`+isoB+`"}`, ""))
	})
	t.Run("a restore of a computer that runs gives it the state of the snapshot", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn)
		on := saved(t, m)
		applied(t, m, attach("VirtualMedia1", isoA), pull("host", "eth0", true))
		b.Orders(t, 3)
		mustRestore(t, m, on)
		wantOrders(t, b, carrying(start, 1, "", ""), carrying(media, 1, holdsA, ""), carrying(cable, 1, holdsA, `["eth0"]`),
			carrying(media, 1, "", ""), carrying(cable, 1, "", ""))
	})
}
