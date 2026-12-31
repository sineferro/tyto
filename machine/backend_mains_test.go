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

// mains is a backend that follows the machine's AC, or says that it does not.
type mains struct {
	*machinetest.Backend
	follows bool
}

func (m mains) FollowsAC() bool { return m.follows }

func TestBackendFollowsAC(t *testing.T) {
	on := func(t *testing.T, follows bool, delays map[string]machine.Delays) (*machine.Core, *machinetest.Backend,
		func(time.Duration)) {
		t.Helper()
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), delays: delays})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", mains{b, follows})
		return m, b, clk.Advance
	}
	const start, kill, dark, lit = backend.Start, backend.Kill, backend.Dark, backend.Lit
	acCycle := hostCycle(operator, machine.ACCycle)
	for name, c := range map[string]struct {
		acts []machine.Command
		want []backend.Order
	}{
		"a loss is told after the kill, and its end ahead of the start": {[]machine.Command{hostOn, feedOff, feedOn, hostOn},
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2)}},
		"a loss under a computer that is off is told too": {[]machine.Command{hostOn, hostOff, feedOff, feedOn, hostOn},
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2)}},
		"a feed that is off, or on, already tells nothing": {[]machine.Command{feedOn, feedOff, feedOff, feedOn, feedOn, hostOn},
			[]backend.Order{anOrder(dark, 0), anOrder(lit, 0), anOrder(start, 1)}},
		"an AC cycle is both": {[]machine.Command{hostOn, acCycle},
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2)}},
		"so is that of a computer that is off": {[]machine.Command{acCycle, hostOn},
			[]backend.Order{anOrder(dark, 0), anOrder(lit, 0), anOrder(start, 1)}},
		"a DC cycle, a reset and a power-off are none": {[]machine.Command{hostOn, hostCycle(bmc, machine.DCCycle),
			hostCycle(bmc, machine.HostReset), hostOff},
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), resetOrder(backend.Reset, 2, 1),
				resetOrder(kill, 2, 1)}},
	} {
		t.Run(name, func(t *testing.T) {
			m, b, _ := on(t, true, nil)
			applied(t, m, c.acts...)
			wantOrders(t, b, c.want...)
			quiet, q, _ := on(t, false, nil)
			applied(t, quiet, c.acts...)
			wantOrders(t, q, slices.DeleteFunc(slices.Clone(c.want), func(o backend.Order) bool {
				return o.Op == dark || o.Op == lit
			})...)
		})
	}
	t.Run("the AC of a cycle that takes time is back at its end", func(t *testing.T) {
		m, b, advance := on(t, true, map[string]machine.Delays{"host": {
			Resets: map[machine.ResetClass]time.Duration{machine.ACCycle: 10 * time.Second}}})
		applied(t, m, hostOn, acCycle)
		if got := b.Orders(t, 3); len(got) != 3 || got[2] != anOrder(dark, 1) {
			t.Fatalf("the backend got %+v", got)
		}
		advance(10 * time.Second)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2))
	})
	t.Run("a power-off in a cycle ends it, with the AC back", func(t *testing.T) {
		m, b, _ := on(t, true, map[string]machine.Delays{"host": {
			Resets: map[machine.ResetClass]time.Duration{machine.ACCycle: 10 * time.Second}}})
		applied(t, m, hostOn, acCycle, hostOff, hostOn)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2))
	})
	t.Run("the backend of another computer, whose chart takes no loss, is given a kill and both", func(t *testing.T) {
		hw := twinHardware()
		hw.Statechart["arm"] = chart("", []string{statekey.PowerRegion, statekey.BootProgress}, nil, nil)
		state := twinOff()
		state[nodePower], state[hostPower] = valid(statekey.Main), valid(statekey.PowerOn)
		state[armPower], state[statekey.Region("arm", statekey.BootProgress)] = valid(statekey.PowerOn), valid(complete)
		m := build(t, rigOpts{hw: hw, state: state, hosts: map[string]machine.Host{"arm": none(machine.OSHonours)["host"]}})
		b := machinetest.NewBackend()
		attachTo(t, m, "arm", mains{b, true})
		applied(t, m, acCycle, ofArm(armBMC, machine.On))
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(start, 2))
	})
	t.Run("of the losses that wait the last stays, past the bound too", func(t *testing.T) {
		defer machine.SetOrders(1)()
		m, b, _ := on(t, true, nil)
		release := b.Stall()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		applied(t, m, feedOff, feedOn, feedOff, feedOn, hostOn, hostOff, hostOn)
		release()
		wantOrders(t, b, anOrder(start, 1), anOrder(dark, 1), anOrder(lit, 1), anOrder(kill, 2), anOrder(start, 3))
	})
}
