// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

// software is a fake backend that has no firmware.
type software struct{ *machinetest.Backend }

func (software) NoFirmware() {}

// softwareBacked is a rig, its host off, whose host software alone runs.
func softwareBacked(t testing.TB) (*machine.Core, *clock.Driven, software) {
	t.Helper()
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	b := software{machinetest.NewBackend()}
	attachTo(t, m, "host", b)
	return m, clk, b
}

// The machine walks the POST of a backend with no firmware by its timers, and gives the handover at boot complete.
func TestSoftwareHandover(t *testing.T) {
	const start, reset, kill, handover, press = backend.Start, backend.Reset, backend.Kill, backend.Handover, backend.Press
	t.Run("the software begins as the POST ends, which takes the boot request that stands then", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, hostOn, bootReq("Pxe", "", false))
		clk.Advance(3 * time.Second)
		wantBoot(t, m, memInit, "in the POST")
		wantOrders(t, b.Backend, anOrder(start, 1))
		clk.Advance(2 * time.Second)
		wantBoot(t, m, complete, "after the POST")
		wantValue(t, m, bootConsumed, "Pxe", "the boot request")
		wantOrders(t, b.Backend, anOrder(start, 1), anOrder(handover, 1))
	})
	t.Run("a reset has it begin again after a POST, and a kill ends it", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		clk.Advance(time.Hour)
		applied(t, m, hostOff)
		wantOrders(t, b.Backend, anOrder(start, 1), anOrder(handover, 1), resetOrder(reset, 1, 1), resetOrder(handover, 1, 1),
			resetOrder(kill, 1, 1))
	})
	t.Run("a POST that hangs hands over once it is cleared", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, hang(memInit), hostOn)
		clk.Advance(time.Hour)
		wantOrders(t, b.Backend, anOrder(start, 1))
		applied(t, m, unhang())
		clk.Advance(time.Hour)
		wantOrders(t, b.Backend, anOrder(start, 1), anOrder(handover, 1))
	})
	t.Run("a boot that finds nothing hands over to nothing", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultNoBoot}), hostOn)
		clk.Advance(time.Hour)
		wantBoot(t, m, noBoot, "with nothing to boot")
		applied(t, m, hostOff)
		wantOrders(t, b.Backend, bootOf(1, 0, backend.Boot{Nothing: true}), anOrder(kill, 1))
	})
	t.Run("a graceful request in the POST reaches nothing, and one after it the software", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, hostOn, restart)
		clk.Advance(5 * time.Second)
		applied(t, m, shutdown)
		wantOrders(t, b.Backend, anOrder(start, 1), anOrder(handover, 1), anOrder(press, 1))
	})
	t.Run("a host with no POST hands over at once", func(t *testing.T) {
		m, _ := driven(t, rigOpts{state: standby(), hosts: map[string]machine.Host{"host": {OS: machine.OSHonours}}})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", software{b})
		applied(t, m, hostOn)
		wantOrders(t, b, anOrder(start, 1), anOrder(handover, 1))
	})
	t.Run("a machine that takes over in the POST hands over at its end, once", func(t *testing.T) {
		m, clk, b := softwareBacked(t)
		applied(t, m, hostOn)
		clk.Advance(3 * time.Second)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		clk.Advance(time.Hour)
		wantBoot(t, next, complete, "in the machine that took over")
		wantOrders(t, b.Backend, anOrder(start, 1), anOrder(handover, 1))
	})
	for name, hosts := range map[string]map[string]machine.Host{"has booted": none(machine.OSHonours),
		"is on and has no POST": {"host": {OS: machine.OSHonours}}} {
		t.Run("one attached to a computer that "+name+" begins at once", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: hosts})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			b := machinetest.NewBackend()
			attachTo(t, m, "host", software{b})
			wantOrders(t, b, anOrder(start, 1), anOrder(handover, 1))
		})
	}
}
