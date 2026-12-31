// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	// slow is a platform whose every power change of the host takes its own time.
	slow = map[string]machine.Delays{"host": {On: 5 * time.Second, Off: 3 * time.Second,
		Resets: map[machine.ResetClass]time.Duration{machine.HostReset: 2 * time.Second, machine.DCCycle: 4 * time.Second,
			machine.ACCycle: 6 * time.Second}}}

	armGuest = machine.Source{Kind: machine.Computer, ID: "arm"}
)

func anOrder(op backend.Op, start uint64) backend.Order { return backend.Order{Op: op, Start: start} }

// resetOrder is an order of a start of which the machine has ordered n resets, itself the last where it is one.
func resetOrder(op backend.Op, start, n uint64) backend.Order {
	return backend.Order{Op: op, Start: start, Resets: n}
}

// within is a device in the host asking for its reset in its first start, for the time numbered ask.
func within(ask uint64) machine.Command {
	return cmd(guest, machine.ResetWithin{Computer: "host", Start: 1, Ask: ask})
}

// askedReset is the n-th reset of the first start, which the asking numbered ask brought.
func askedReset(n, ask uint64) backend.Order {
	o := resetOrder(backend.Reset, 1, n)
	o.Asked = ask
	return o
}

// turnedOff and resetItself are what the guest of the host's start did of its own accord.
func turnedOff(start uint64) machine.Command {
	return cmd(guest, machine.GuestOff{Computer: "host", Start: start})
}

func resetItself(start uint64) machine.Command {
	return cmd(guest, machine.GuestReset{Computer: "host", Start: start})
}

// handed is the guest's firmware of the host's start n handing over to what it boots.
func handed(n uint64) machine.Command {
	return cmd(guest, machine.GuestBoot{Computer: "host", Start: n, Found: true})
}

// onceReset is a word of the guest as it says it after one reset that the machine ordered of its start.
func onceReset(c machine.Command) machine.Command {
	switch a := c.Act.(type) {
	case machine.GuestOff:
		a.Resets = 1
		c.Act = a
	case machine.GuestReset:
		a.Resets = 1
		c.Act = a
	case machine.GuestBoot:
		a.Resets = 1
		c.Act = a
	}
	return c
}

func hostOp(from machine.Source, op machine.PowerOp) machine.Command {
	return cmd(from, machine.Power{Computer: "host", Op: op})
}

func hostCycle(from machine.Source, class machine.ResetClass) machine.Command {
	return cmd(from, machine.Reset{Target: "host", Class: class})
}

// backed is a rig, its host off, whose host a fake backend runs.
func backed(t testing.TB, delays map[string]machine.Delays) (*machine.Core, *clock.Driven, *machinetest.Backend) {
	t.Helper()
	return backedBy(t, machine.OSHonours, delays)
}

// backedBy is backed, its OS answering a graceful request by os.
func backedBy(t testing.TB, os machine.Response, delays map[string]machine.Delays) (*machine.Core, *clock.Driven,
	*machinetest.Backend) {
	t.Helper()
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(os), delays: delays})
	b := machinetest.NewBackend()
	attachTo(t, m, "host", b)
	return m, clk, b
}

func attachTo(t testing.TB, m *machine.Core, computer string, b backend.Backend) {
	t.Helper()
	if err := m.Attach(computer, b); err != nil {
		t.Fatalf("Attach: %v", err)
	}
}

// wantOrders requires b's orders, once it has as many as want, to be exactly those. An order too many shows only before
// the last one wanted, so the last has to be one given after everything under test.
func wantOrders(t testing.TB, b *machinetest.Backend, want ...backend.Order) {
	t.Helper()
	if got := b.Orders(t, len(want)); !slices.Equal(got, want) {
		t.Errorf("the backend got %+v\nwant %+v", got, want)
	}
}

// Each act on a computer gives its backend the orders it means, at the end of the platform's delay where the act has one.
// An NMI marks an instant: it reaches the backend only while the host runs, so one given just before a delay ends tells an
// order that came at its end from one that came early.
func TestBackendOrders(t *testing.T) {
	t.Run("T-HOST-001", func(t *testing.T) {
		const (
			start = backend.Start
			kill  = backend.Kill
			reset = backend.Reset
			press = backend.Press
			nmiOp = backend.NMI
		)
		for _, c := range []struct {
			name string
			on   bool // the host was started, its start the first order, and has booted
			acts []machine.Command
			wait time.Duration // the delay the acts begin
			want []backend.Order
		}{
			{"power on", false, []machine.Command{hostOn}, 5 * time.Second,
				[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
			{"the button of a host that is off", false, []machine.Command{hostOp(operator, machine.Button)}, 5 * time.Second,
				[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
			{"power off", true, []machine.Command{hostOff}, 3 * time.Second,
				[]backend.Order{anOrder(nmiOp, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
			{"graceful shutdown", true, []machine.Command{shutdown}, 0,
				[]backend.Order{anOrder(press, 1), anOrder(nmiOp, 1)}},
			{"graceful restart", true, []machine.Command{restart}, 0,
				[]backend.Order{anOrder(press, 1), anOrder(nmiOp, 1)}},
			{"an NMI", true, []machine.Command{nmi}, 0, []backend.Order{anOrder(nmiOp, 1), anOrder(nmiOp, 1)}},
			{"host reset", true, []machine.Command{hostCycle(bmc, machine.HostReset)}, 2 * time.Second,
				[]backend.Order{anOrder(nmiOp, 1), resetOrder(reset, 1, 1), resetOrder(nmiOp, 1, 1)}},
			{"DC cycle", true, []machine.Command{hostCycle(bmc, machine.DCCycle)}, 4 * time.Second,
				[]backend.Order{anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
			{"AC cycle", true, []machine.Command{hostCycle(operator, machine.ACCycle)}, 6 * time.Second,
				[]backend.Order{anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
			{"AC lost and restored", true, []machine.Command{feedOff, feedOn}, 0,
				[]backend.Order{anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
			{"AC lost in a DC cycle, its kill given already", true,
				[]machine.Command{hostCycle(bmc, machine.DCCycle), feedOff, feedOn}, 0,
				[]backend.Order{anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
			{"AC lost while powering on", false, []machine.Command{hostOn, feedOff, feedOn}, 0,
				[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
			{"acts on a host that is off", false, []machine.Command{hostOff, shutdown, restart, nmi,
				hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle), hostCycle(operator, machine.ACCycle)}, 0,
				[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		} {
			t.Run(c.name, func(t *testing.T) {
				m, clk, b := backed(t, slow)
				var want []backend.Order
				if c.on {
					applied(t, m, hostOn)
					clk.Advance(time.Hour)
					want = append(want, anOrder(start, 1))
				}
				applied(t, m, c.acts...)
				if c.wait > 0 {
					clk.Advance(c.wait - time.Nanosecond)
					applied(t, m, nmi)
					clk.Advance(time.Nanosecond)
				}
				applied(t, m, hostOn)
				clk.Advance(5 * time.Second)
				applied(t, m, nmi)
				wantOrders(t, b, append(want, c.want...)...)
			})
		}
		t.Run("with no delays a cycle's orders still come apart and in order", func(t *testing.T) {
			m, _, b := backed(t, nil)
			applied(t, m, hostOn, hostCycle(bmc, machine.DCCycle), hostCycle(bmc, machine.HostReset), hostOff)
			wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), resetOrder(reset, 2, 1),
				resetOrder(kill, 2, 1))
		})
		t.Run("a graceful request before the OS is up is pressed too", func(t *testing.T) {
			m, _, b := backed(t, nil)
			applied(t, m, hostOn, shutdown)
			wantOrders(t, b, anOrder(start, 1), anOrder(press, 1))
		})
		t.Run("the OS is the backend's: a press turns nothing off by itself", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, shutdown)
			clk.Advance(time.Hour)
			wantValue(t, m, hostPower, statekey.PowerOn, "an hour after a press no guest answered")
		})
		t.Run("a loss of AC is a kill whatever the computer's chart makes of it", func(t *testing.T) {
			untold, guarded := rigHardware(), rigHardware()
			delete(untold.Statechart["host"].ParentEvents, "ac-loss")
			guarded.Statechart["host"].Guards["ac-loss"] = "mirror(psu1.power) == off"
			for name, hw := range map[string]*platform.Hardware{"it takes none": untold, "its guard fails": guarded} {
				t.Run(name, func(t *testing.T) {
					m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
					b := machinetest.NewBackend()
					attachTo(t, m, "host", b)
					applied(t, m, hostOn, feedOff, feedOn, hostOn, nmi)
					wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
				})
			}
		})
		t.Run("power that comes back with AC is a start", func(t *testing.T) {
			hw := rigHardware()
			hw.Statechart["host"].ParentEvents["ac-restore"] = "power-on"
			delete(hw.Statechart["host"].Guards, "power-on")
			m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
			b := machinetest.NewBackend()
			attachTo(t, m, "host", b)
			applied(t, m, hostOn, feedOff, feedOn, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		})
		t.Run("an order comes once readers see the step it came of, and in the order of the steps", func(t *testing.T) {
			// Only a bubble tells that no order is on its way while the hook holds the step open.
			synctest.Test(t, func(t *testing.T) {
				m, _, b := backed(t, nil)
				m.Hook("bmc", &landing{t: t, b: b})
				applied(t, m, hostOn)
				wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1))
			})
		})
		t.Run("a refused act gives none", func(t *testing.T) {
			m, clk, b := backed(t, slow)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hostCycle(bmc, machine.HostReset))
			for _, c := range []machine.Command{hostOn, shutdown, hostCycle(bmc, machine.DCCycle)} {
				refusedBy(t, m, c, "transition")
			}
			clk.Advance(2 * time.Second)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), resetOrder(reset, 1, 1), resetOrder(nmiOp, 1, 1))
		})
		t.Run("an act a hook keeps from the machine gives none", func(t *testing.T) {
			m, _, b := backed(t, nil)
			applied(t, m, hostOn)
			m.Hook("bmc", &recorder{decline: func(machine.Command) bool { return true }})
			applied(t, m, hostOff, hostCycle(bmc, machine.DCCycle), hostOp(operator, machine.NMI))
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1))
		})
	})
	t.Run("only a computer that has a host, and has no backend, takes one", func(t *testing.T) {
		for name, m := range map[string]*machine.Core{
			"no host":           build(t, rigOpts{state: standby()}),
			"a backend already": func() *machine.Core { m, _, _ := backed(t, nil); return m }(),
			"no computer":       build(t, rigOpts{hw: twinHardware(), state: twinOff()}),
		} {
			computer := "host"
			if name == "no computer" {
				computer = "gpu1"
			}
			if err := m.Attach(computer, machinetest.NewBackend()); !errors.Is(err, machine.ErrConfig) {
				t.Errorf("%s: Attach = %v, want ErrConfig", name, err)
			}
		}
		if err := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)}).Attach("host", nil); !errors.Is(err,
			machine.ErrConfig) {
			t.Errorf("a nil backend: Attach = %v, want ErrConfig", err)
		}
	})
}

// A backend that does not return from an order holds up nothing but its own orders.
func TestBackendStalls(t *testing.T) {
	t.Run("T-HOST-002", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		wantValue(t, m, hostBoot, cpuInit, "with the backend held in its start")
		clk.Advance(2 * time.Second)
		wantValue(t, m, hostBoot, memInit, "after a POST step's time")
		applied(t, m, nmi, shutdown, hostOff)
		wantValue(t, m, hostPower, statekey.PowerOff, "after a power-off its backend has not seen")
		m.Stop()
	})
	t.Run("orders given before a stop still reach it", func(t *testing.T) {
		m, _, b := backed(t, nil)
		release := b.Stall()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		applied(t, m, hostOff)
		m.Stop()
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1))
	})
	t.Run("what waits for it is bounded, and a kill is never lost", func(t *testing.T) {
		defer machine.SetOrders(2)()
		m, _, b := backed(t, nil)
		release := b.Stall()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		applied(t, m, nmi, nmi, nmi, nmi)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), anOrder(backend.NMI, 1))
		release = b.Stall()
		applied(t, m, nmi)
		b.Orders(t, 4)
		applied(t, m, nmi, nmi, nmi, hostOff, hostOn)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), anOrder(backend.NMI, 1), anOrder(backend.NMI, 1),
			anOrder(backend.Kill, 1), anOrder(backend.Start, 2))
	})
	t.Run("a start goes in past the bound", func(t *testing.T) {
		defer machine.SetOrders(1)()
		m, _, b := backed(t, nil)
		release := b.Stall()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		applied(t, m, hostOff, hostOn)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2))
	})
	t.Run("a reset is never lost, and takes the place of what is of no use after it", func(t *testing.T) {
		defer machine.SetOrders(2)()
		m, _, b := backed(t, nil)
		release := b.Stall()
		applied(t, m, hostOn)
		b.Orders(t, 1)
		applied(t, m, hostOff, hostOn, nmi, hostCycle(bmc, machine.HostReset), nmi)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2),
			resetOrder(backend.Reset, 2, 1))
		refusedBy(t, m, turnedOff(2), "stale-start")
		applied(t, m, onceReset(turnedOff(2)))
	})
	t.Run("it may report from within an order", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		b := &answering{m: m, Backend: machinetest.NewBackend()}
		attachTo(t, m, "host", b)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, shutdown)
		wantOrders(t, b.Backend, anOrder(backend.Start, 1), anOrder(backend.Press, 1), anOrder(backend.Kill, 1))
		wantValue(t, m, hostPower, statekey.PowerOff, "once the guest answered the press")
	})
}

// answering is a backend whose guest turns off as its button is pressed.
type answering struct {
	m *machine.Core
	*machinetest.Backend
}

func (a *answering) Do(o backend.Order) {
	a.Backend.Do(o)
	if o.Op == backend.Press {
		a.m.Do(turnedOff(o.Start))
	}
}

// landing is a hook that lands a power-off on a power-on, and requires that b has no order before the step ends.
type landing struct {
	t *testing.T
	b *machinetest.Backend
}

func (*landing) Take([]machine.Asked, time.Time) ([]int, func()) { return nil, nil }

func (h *landing) Took(c machine.Command, _ time.Time, _ []statekey.Key, _ machine.Instant,
	apply func(machine.Command) machine.Result) {
	if c != hostOn {
		return
	}
	apply(hostOff)
	synctest.Wait()
	if got := h.b.Orders(h.t, 0); len(got) != 0 {
		h.t.Errorf("the backend got %+v of a step no reader sees yet", got)
	}
}

func (*landing) Shown() {}

// What the guest does of its own accord reaches the machine as what an OS of the timers does, and no other way.
func TestBackendEvents(t *testing.T) {
	t.Run("T-HOST-003", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn, hostOff)
		seq := m.View().Seq()
		mustDo(t, m, turnedOff(1), machine.Refused)
		nothingPublished(t, m, seq, "an off of a start that was killed, with the host off")
		applied(t, m, hostOn)
		seq = m.View().Seq()
		for _, c := range []machine.Command{turnedOff(1), resetItself(1), turnedOff(3), turnedOff(0)} {
			mustDo(t, m, c, machine.Refused)
		}
		nothingPublished(t, m, seq, "events of other starts")
		wantValue(t, m, hostPower, statekey.PowerOn, "after events of other starts")
		applied(t, m, turnedOff(2))
		wantValue(t, m, hostPower, statekey.PowerOff, "after an off of this start")
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2), anOrder(backend.Kill, 2))
	})
	t.Run("T-HOST-004", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff(), hosts: map[string]machine.Host{
			"host": {OS: machine.OSHonours}, "arm": {OS: machine.OSHonours}}})
		attachTo(t, m, "host", machinetest.NewBackend())
		attachTo(t, m, "arm", machinetest.NewBackend())
		armOn := cmd(armBMC, machine.Power{Computer: "arm", Op: machine.On})
		applied(t, m, hostOn, armOn)
		seq := m.View().Seq()
		for _, from := range []machine.Source{operator, bmc, armBMC, armGuest, sched, {Kind: machine.Computer}} {
			for _, act := range []machine.Act{turnedOff(1).Act, resetItself(1).Act} {
				if got := m.Do(cmd(from, act)); got.Outcome == machine.Applied {
					t.Errorf("%+v from %+v = %+v, want it refused", act, from, got)
				}
			}
		}
		mustDo(t, m, cmd(guest, machine.Power{Computer: "host", Op: machine.Off}), machine.Unreachable)
		nothingPublished(t, m, seq, "what others than its backend say of the host")
		applied(t, m, turnedOff(1))
		wantValue(t, m, hostPower, statekey.PowerOff, "after its own backend's word")
		t.Run("nor is one taken for a computer the timers run", func(t *testing.T) {
			m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			for _, c := range []machine.Command{turnedOff(0), turnedOff(1), resetItself(0), resetItself(1)} {
				if got := m.Do(c); got.Outcome == machine.Applied {
					t.Errorf("%+v = %+v, want it refused", c, got)
				}
			}
			wantValue(t, m, hostPower, statekey.PowerOn, "with no backend to turn it off")
		})
	})
	t.Run("an answered request reads as the timers' does, batch for batch", func(t *testing.T) {
		for _, c := range []struct {
			name     string
			ask, did machine.Command
		}{{"shutdown", shutdown, turnedOff(1)}, {"restart", restart, resetItself(1)}} {
			t.Run(c.name, func(t *testing.T) {
				timed, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
				m, mclk, _ := backed(t, nil)
				for _, x := range []struct {
					m   *machine.Core
					clk *clock.Driven
				}{{timed, clk}, {m, mclk}} {
					applied(t, x.m, hostOn)
					x.clk.Advance(5 * time.Second)
					if x.m == m {
						applied(t, m, handed(1))
					}
					x.clk.Advance(time.Hour)
					applied(t, x.m, c.ask)
					x.clk.Advance(shutdownFor)
				}
				applied(t, m, c.did)
				clk.Advance(5 * time.Second)
				mclk.Advance(5 * time.Second)
				if c.name == "restart" {
					applied(t, m, handed(1))
				}
				clk.Advance(time.Minute)
				mclk.Advance(time.Minute)
				wantBatches(t, allBatches(t, m), allBatches(t, timed)...)
			})
		}
	})
	t.Run("a guest's own reset is over when it is told of, and gives no order", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		n := read(m.View(), hostResets)[hostResets].Text
		applied(t, m, resetItself(1), nmi)
		wantValue(t, m, hostBoot, cpuInit, "as the guest resets")
		if got := read(m.View(), hostResets)[hostResets].Text; got == n || got == "" {
			t.Errorf("resets %q after the guest's, want one more than %q", got, n)
		}
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
	})
	t.Run("a device within asks for a reset, which takes its time and is an order of the machine's", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		n := read(m.View(), hostResets)[hostResets].Text
		applied(t, m, within(1))
		wantOrders(t, b, anOrder(backend.Start, 1))
		want := machine.Result{Outcome: machine.Applied, Constraint: machine.InTransition}
		if got := m.Do(within(2)); got != want {
			t.Errorf("a second one meanwhile: %+v, want %+v", got, want)
		}
		clk.Advance(slow["host"].Resets[machine.HostReset])
		wantOrders(t, b, anOrder(backend.Start, 1), askedReset(1, 2))
		wantValue(t, m, hostBoot, cpuInit, "once the reset is over")
		if got := read(m.View(), hostResets)[hostResets].Text; got == n || got == "" {
			t.Errorf("resets %q after it, want one more than %q", got, n)
		}
		applied(t, m, within(3)) // the device outlives the reset
	})
	t.Run("a guest that is off is off, whatever holds the computer's power on", func(t *testing.T) {
		guarded, short := rigHardware(), rigHardware()
		guarded.Statechart["host"].Guards["power-off"] = "mirror(psu1.power) == off"
		short.Power.Constraints = map[string]platform.Constraint{"psu-min": {For: "power-off",
			Require: "count(psu, healthy) >= 2"}}
		for name, hw := range map[string]*platform.Hardware{"a guard": guarded, "a constraint": short} {
			t.Run(name, func(t *testing.T) {
				m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
				b := machinetest.NewBackend()
				attachTo(t, m, "host", b)
				applied(t, m, hostOn)
				mustDo(t, m, hostOff, machine.Refused)
				applied(t, m, turnedOff(1))
				wantValue(t, m, hostPower, statekey.PowerOff, "after the guest turned off")
				wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1))
			})
		}
	})
	t.Run("a guest's off takes the platform's time, and its power goes at the end of it", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, turnedOff(1))
		wantValue(t, m, hostPower, statekey.PoweringOff, "as the guest turns off")
		clk.Advance(3*time.Second - time.Nanosecond)
		applied(t, m, nmi)
		clk.Advance(time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the end of the platform's time")
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), anOrder(backend.Kill, 1))
	})
	t.Run("a guest's reset or off under a reset of the machine's is the machine's", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		seq := m.View().Seq()
		for _, c := range []machine.Command{resetItself(1), turnedOff(1)} {
			refusedBy(t, m, c, "transition")
		}
		nothingPublished(t, m, seq, "what a guest does while the machine holds it in a reset")
		clk.Advance(2 * time.Second)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.NMI, 1, 1))
	})
}

// The reset that a device within asked for carries the number of the asking, by which its backend knows it from any other, and
// one that a restore took away is told to have lapsed.
func TestResetWithinNumber(t *testing.T) {
	again := hostCycle(bmc, machine.HostReset)
	t.Run("a client's reset whose order waits yet is another", func(t *testing.T) {
		m, _, b := backed(t, nil)
		release := b.Stall()
		applied(t, m, hostOn, again, within(7), again)
		release()
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), askedReset(2, 7),
			resetOrder(backend.Reset, 1, 3))
	})
	t.Run("a client's reset under way is the one", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, again, within(7))
		clk.Advance(time.Hour)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), askedReset(1, 7), resetOrder(backend.NMI, 1, 1))
	})
	t.Run("one that is refused marks no later reset", func(t *testing.T) {
		hw := rigHardware()
		hw.Power.Constraints = map[string]platform.Constraint{"psu-min": {For: "host-reset", Require: "count(psu, healthy) >= 1"}}
		m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, hostOn, cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthCritical}))
		refusedBy(t, m, within(7), "psu-min")
		applied(t, m, cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthOK}), again)
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1))
	})
	t.Run("a power cycle that comes before it ends it", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, within(7), hostOff)
		clk.Advance(time.Hour)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, again)
		clk.Advance(time.Hour)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2),
			resetOrder(backend.Reset, 2, 1), resetOrder(backend.NMI, 2, 1))
	})
	t.Run("a restore from before it has it lapse, once, and a later reset is another", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		before := saved(t, m)
		applied(t, m, within(7))
		mustRestore(t, m, before)
		mustRestore(t, m, before)
		clk.Advance(time.Hour)
		applied(t, m, again)
		clk.Advance(time.Hour)
		lapse := backend.Order{Op: backend.Lapse, Start: 1, Asked: 7}
		wantOrders(t, b, anOrder(backend.Start, 1), lapse, resetOrder(backend.Reset, 1, 1))
	})
	t.Run("one goes over to a machine whose computer is off with the kill that ends it", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, within(7))
		next, _ := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		next.TakeBackends(m)
		applied(t, next, hostOn, again)
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2),
			resetOrder(backend.Reset, 2, 1))
	})
	t.Run("one under way goes over with the backend", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, within(7))
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk, delays: slow})
		next.TakeBackends(m)
		clk.Advance(time.Hour)
		applied(t, next, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), askedReset(1, 7), resetOrder(backend.NMI, 1, 1))
	})
}

// What a guest did before a reset that the machine ordered is not of the boot after it: the machine counts the resets of a start,
// and takes no word of the guest that was said before the last of them.
func TestWordsFromBeforeReset(t *testing.T) {
	again := hostCycle(bmc, machine.HostReset)
	t.Run("a handover neither completes the new boot nor consumes its request, and the new boot's own does", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, m, bootReq("Pxe", "", false), hostOn)
		clk.Advance(time.Hour)
		applied(t, m, again)
		seq := m.View().Seq()
		for _, c := range []machine.Command{found, nowhere, resetItself(1)} {
			refusedBy(t, m, c, "stale-start")
		}
		nothingPublished(t, m, seq, "words from before the reset")
		clk.Advance(time.Hour)
		applied(t, m, onceReset(found))
		wantValue(t, m, hostBoot, complete, "at the new boot's handover")
		wantValue(t, m, bootConsumed, "Pxe", "the request that it consumed")
	})
	t.Run("an off leaves the new boot on, and one after it does not", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		applied(t, m, hostOn, again)
		lost := cmd(guest, machine.GuestOff{Computer: "host", Start: 1, Lost: true})
		refusedBy(t, m, turnedOff(1), "stale-start")
		refusedBy(t, m, lost, "stale-start")
		wantValue(t, m, hostPower, statekey.PowerOn, "after the off of the boot before the reset")
		applied(t, m, onceReset(turnedOff(1)))
		wantValue(t, m, hostPower, statekey.PowerOff, "after an off of the boot that runs")
	})
	t.Run("each reset counts, and a new start counts from none", func(t *testing.T) {
		m, _, b := backed(t, nil)
		applied(t, m, hostOn, again, again)
		refusedBy(t, m, onceReset(turnedOff(1)), "stale-start")
		applied(t, m, hostOff, hostOn, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.Reset, 1, 2),
			resetOrder(backend.Kill, 1, 2), anOrder(backend.Start, 2), anOrder(backend.NMI, 2))
		refusedBy(t, m, onceReset(turnedOff(2)), "stale-start")
		applied(t, m, turnedOff(2))
	})
	t.Run("a kill ends the count, so that a start by a machine that takes the backend counts from none", func(t *testing.T) {
		opts := func(clk clock.Clock) rigOpts {
			return rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk}
		}
		for name, killed := range map[string]func(m *machine.Core, clk clock.Clock) *machine.Core{
			"a power-off": func(m *machine.Core, _ clock.Clock) *machine.Core {
				applied(t, m, hostOff)
				return m
			},
			"a machine that takes it with its computer off": func(m *machine.Core, clk clock.Clock) *machine.Core {
				off := build(t, opts(clk))
				off.TakeBackends(m)
				return off
			},
		} {
			t.Run(name, func(t *testing.T) {
				m, clk, b := backed(t, nil)
				applied(t, m, hostOn, again)
				from := killed(m, clk)
				next := successor(t, from, opts(clk))
				applied(t, next, hostOn)
				next.TakeBackends(from)
				applied(t, next, again, onceReset(turnedOff(2)))
				wantOrders(t, b, anOrder(backend.Start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(backend.Kill, 1, 1),
					anOrder(backend.Start, 2), resetOrder(backend.Reset, 2, 1), resetOrder(backend.Kill, 2, 1))
			})
		}
	})
	t.Run("the count goes over with the backend", func(t *testing.T) {
		m, clk, _ := backed(t, nil)
		applied(t, m, hostOn, again)
		next := successor(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
		next.TakeBackends(m)
		refusedBy(t, next, turnedOff(1), "stale-start")
		applied(t, next, onceReset(turnedOff(1)))
	})
}

// The operator's button and hold, on a computer off and on one that runs, whichever runs its host: a press asks the OS, a
// hold turns the computer off at once.
func TestPowerButton(t *testing.T) {
	type rig struct {
		m   *machine.Core
		clk *clock.Driven
		b   *machinetest.Backend // nil where the timers run the host
	}
	rigs := map[string]func(t *testing.T, os machine.Response) rig{
		"timers": func(t *testing.T, os machine.Response) rig {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(os)})
			return rig{m, clk, nil}
		},
		"backend": func(t *testing.T, os machine.Response) rig {
			m, clk, b := backedBy(t, os, nil)
			return rig{m, clk, b}
		},
	}
	t.Run("T-HOST-006", func(t *testing.T) {
		for name, mk := range rigs {
			t.Run(name+" a computer that is off", func(t *testing.T) {
				for _, op := range []machine.PowerOp{machine.Button, machine.ButtonHold} {
					r := mk(t, machine.OSHonours)
					applied(t, r.m, hostOp(operator, op))
					wantValue(t, r.m, hostPower, statekey.PowerOn, string(op)+" of a computer that is off")
					if r.b != nil {
						applied(t, r.m, nmi)
						wantOrders(t, r.b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
					}
				}
			})
			for _, os := range []machine.Response{machine.OSHonours, machine.OSIgnores} {
				run := func(t *testing.T) rig {
					r := mk(t, os)
					applied(t, r.m, hostOn)
					r.clk.Advance(time.Hour)
					return r
				}
				t.Run(name+" a computer that runs, its OS "+string(os)+": the button asks it", func(t *testing.T) {
					r := run(t)
					applied(t, r.m, hostOp(operator, machine.Button))
					wantValue(t, r.m, hostPower, statekey.PowerOn, "just after the press")
					switch {
					case os == machine.OSHonours && r.b == nil:
						r.clk.Advance(shutdownFor - time.Nanosecond)
						wantValue(t, r.m, hostPower, statekey.PowerOn, "before the OS's time")
						r.clk.Advance(time.Nanosecond)
						wantValue(t, r.m, hostPower, statekey.PowerOff, "at the OS's time")
					case os == machine.OSHonours:
						applied(t, r.m, nmi)
						wantOrders(t, r.b, anOrder(backend.Start, 1), anOrder(backend.Press, 1), anOrder(backend.NMI, 1))
					case r.b != nil:
						applied(t, r.m, nmi)
						wantOrders(t, r.b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
					}
					if os == machine.OSIgnores || r.b != nil {
						r.clk.Advance(time.Hour)
						wantValue(t, r.m, hostPower, statekey.PowerOn, "an hour after a press the OS did not answer")
					}
				})
				t.Run(name+" a computer that runs, its OS "+string(os)+": the hold turns it off at once", func(t *testing.T) {
					r := run(t)
					applied(t, r.m, hostOp(operator, machine.ButtonHold))
					wantValue(t, r.m, hostPower, statekey.PowerOff, "just after the hold")
					if r.b != nil {
						applied(t, r.m, hostOn)
						wantOrders(t, r.b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2))
					}
				})
			}
		}
		t.Run("a controller's press of a computer that runs asks the OS too, and is refused in a transition", func(t *testing.T) {
			m, clk, b := backed(t, slow)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, hostOp(bmc, machine.Button))
			clk.Advance(time.Hour)
			wantValue(t, m, hostPower, statekey.PowerOn, "after a press no guest answered")
			applied(t, m, hostCycle(bmc, machine.HostReset))
			refusedBy(t, m, hostOp(bmc, machine.Button), "transition")
			seq := m.View().Seq()
			applied(t, m, hostOp(operator, machine.ButtonHold), hostOp(operator, machine.Button))
			nothingPublished(t, m, seq, "an operator's button and hold in a reset")
			clk.Advance(2 * time.Second)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Press, 1), resetOrder(backend.Reset, 1, 1),
				resetOrder(backend.NMI, 1, 1))
		})
		t.Run("a computer with no host turns off at the button, and at the hold", func(t *testing.T) {
			for _, op := range []machine.PowerOp{machine.Button, machine.ButtonHold} {
				m := build(t, rigOpts{})
				applied(t, m, hostOp(operator, op))
				wantValue(t, m, hostPower, statekey.PowerOff, string(op)+" of a computer with no OS to ask")
			}
		})
	})
}

// A graceful request of a backend's OS is a press at once, at the end of the OS's delay, or never.
func TestBackendOS(t *testing.T) {
	const (
		start = backend.Start
		press = backend.Press
		nmiOp = backend.NMI
	)
	// up is a backend host that has booted, its OS answering by os.
	up := func(t *testing.T, os machine.Response) (*machine.Core, *clock.Driven, *machinetest.Backend) {
		m, clk, b := backedBy(t, os, nil)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, handed(1))
		return m, clk, b
	}
	t.Run("T-HOST-012", func(t *testing.T) {
		t.Run("an OS that ignores it is given no order, and the computer stays on", func(t *testing.T) {
			m, clk, b := up(t, machine.OSIgnores)
			applied(t, m, shutdown, restart)
			clk.Advance(time.Hour)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1))
			wantValue(t, m, hostPower, statekey.PowerOn, "an hour after the request")
		})
		t.Run("an OS that ignores it is given none before it has booted either", func(t *testing.T) {
			m, _, b := backedBy(t, machine.OSIgnores, nil)
			applied(t, m, hostOn, shutdown, restart, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1))
		})
		t.Run("an OS that delays it is given the press at the end of the delay, no sooner", func(t *testing.T) {
			m, clk, b := up(t, machine.OSDelays)
			applied(t, m, shutdown)
			clk.Advance(delayFor - time.Nanosecond)
			applied(t, m, nmi)
			clk.Advance(time.Nanosecond)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1), anOrder(press, 1), anOrder(nmiOp, 1))
		})
		t.Run("a delay set by the operator is the one that holds", func(t *testing.T) {
			m, clk, b := up(t, machine.OSHonours)
			applied(t, m, cmd(operator, machine.OS{Computer: "host", Response: machine.OSDelays, Delay: time.Minute}), shutdown)
			clk.Advance(time.Minute - time.Nanosecond)
			applied(t, m, nmi)
			clk.Advance(time.Nanosecond)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1), anOrder(press, 1), anOrder(nmiOp, 1))
		})
	})
	t.Run("an OS that is not up yet cannot delay the press", func(t *testing.T) {
		m, _, b := backedBy(t, machine.OSDelays, nil)
		applied(t, m, hostOn, shutdown, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(nmiOp, 1))
	})
	t.Run("a second request while one waits has no effect", func(t *testing.T) {
		m, clk, b := up(t, machine.OSDelays)
		applied(t, m, shutdown, restart, shutdown)
		clk.Advance(delayFor)
		applied(t, m, nmi)
		clk.Advance(time.Hour)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(nmiOp, 1), anOrder(nmiOp, 1))
		applied(t, m, turnedOff(1))
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "a restart asked while a shutdown waited is no restart")
	})
	for name, c := range map[string]machine.Command{"a host reset": hostCycle(bmc, machine.HostReset), "a kill": hostOff} {
		t.Run("a request that waits is gone with "+name+": no press follows", func(t *testing.T) {
			m, clk, b := up(t, machine.OSDelays)
			applied(t, m, shutdown, c)
			clk.Advance(time.Hour)
			applied(t, m, hostOn, nmi)
			want := []backend.Order{anOrder(start, 1), resetOrder(backend.Reset, 1, 1), resetOrder(nmiOp, 1, 1)}
			if c == hostOff {
				want = []backend.Order{anOrder(start, 1), anOrder(backend.Kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}
			}
			wantOrders(t, b, want...)
		})
	}
	t.Run("a delayed request lapses with the guest's own reset too", func(t *testing.T) {
		m, clk, b := up(t, machine.OSDelays)
		applied(t, m, shutdown, resetItself(1))
		clk.Advance(time.Hour)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1))
	})
}

// A graceful restart of a backend's host is a press, the guest turning off, and a power-on.
func TestBackendRestart(t *testing.T) {
	const (
		start = backend.Start
		kill  = backend.Kill
		press = backend.Press
		nmiOp = backend.NMI
	)
	up := func(t *testing.T, delays map[string]machine.Delays) (*machine.Core, *clock.Driven, *machinetest.Backend) {
		m, clk, b := backed(t, delays)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, handed(1))
		return m, clk, b
	}
	t.Run("the computer powers on again once the guest's power-off has ended, with the platform's delays", func(t *testing.T) {
		m, clk, b := up(t, slow)
		applied(t, m, restart, turnedOff(1))
		wantValue(t, m, hostPower, statekey.PoweringOff, "as the guest turns off")
		clk.Advance(3*time.Second - time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PoweringOff, "just before the power-off ends")
		clk.Advance(time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PoweringOn, "as the power-off ends")
		clk.Advance(5*time.Second - time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PoweringOn, "just before the power-on ends")
		clk.Advance(time.Nanosecond)
		applied(t, m, nmi)
		wantValue(t, m, hostPower, statekey.PowerOn, "when the power-on ends")
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("with no delay it is one step, the start one more", func(t *testing.T) {
		m, _, b := up(t, nil)
		applied(t, m, restart, turnedOff(1), nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		applied(t, m, restart, turnedOff(2), nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2),
			anOrder(press, 2), anOrder(kill, 2), anOrder(start, 3), anOrder(nmiOp, 3))
	})
	t.Run("a delayed restart asks at its press, and lapses five minutes after that", func(t *testing.T) {
		m, clk, b := backedBy(t, machine.OSDelays, nil)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, handed(1), restart)
		clk.Advance(delayFor + 5*time.Minute - time.Nanosecond)
		applied(t, m, turnedOff(1), nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("it lapses five minutes after the press", func(t *testing.T) {
		m, clk, b := up(t, nil)
		applied(t, m, restart)
		clk.Advance(5 * time.Minute)
		applied(t, m, turnedOff(1), nmi)
		wantValue(t, m, hostPower, statekey.PowerOn, "a guest off as the ask lapses")
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		m, clk, _ = up(t, nil)
		applied(t, m, restart)
		clk.Advance(5*time.Minute + time.Nanosecond)
		applied(t, m, turnedOff(1))
		wantValue(t, m, hostPower, statekey.PowerOff, "a guest off after the ask lapsed")
	})
	// Each of these ends the ask: the guest that turns off of the start after it stays off.
	for name, c := range map[string]struct {
		acts []machine.Command
		off  machine.Command
	}{
		"a host reset":          {[]machine.Command{hostCycle(bmc, machine.HostReset)}, onceReset(turnedOff(1))},
		"a DC cycle":            {[]machine.Command{hostCycle(bmc, machine.DCCycle)}, turnedOff(2)},
		"the guest's own reset": {[]machine.Command{resetItself(1)}, turnedOff(1)},
		"a forced off":          {[]machine.Command{hostOff, hostOn}, turnedOff(2)},
		"a loss of AC":          {[]machine.Command{feedOff, feedOn, hostOn}, turnedOff(2)},
		"a later shutdown":      {[]machine.Command{shutdown}, turnedOff(1)},
	} {
		t.Run("not after "+name, func(t *testing.T) {
			m, _, _ := up(t, nil)
			applied(t, m, restart)
			applied(t, m, c.acts...)
			applied(t, m, c.off)
			wantValue(t, m, hostPower, statekey.PowerOff, "the guest's off after "+name)
		})
	}
	t.Run("not after a kill that is not of the guest's power-off", func(t *testing.T) {
		m, clk, b := up(t, slow)
		applied(t, m, restart, turnedOff(1), feedOff, feedOn)
		clk.Advance(time.Hour)
		applied(t, m, hostOn)
		clk.Advance(5 * time.Second)
		applied(t, m, hostOff)
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "after a forced off of a later start")
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(kill, 2))
	})
	t.Run("not after the operator's AC cycle takes the power under the guest's power-off", func(t *testing.T) {
		m, clk, b := up(t, slow)
		applied(t, m, restart, turnedOff(1), hostCycle(operator, machine.ACCycle))
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "after the cycle")
		applied(t, m, hostOn)
		clk.Advance(5 * time.Second)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("a lost host turns off as a guest's off does, and is not restarted", func(t *testing.T) {
		m, clk, b := up(t, slow)
		applied(t, m, restart, cmd(guest, machine.GuestOff{Computer: "host", Start: 1, Lost: true}))
		wantValue(t, m, hostPower, statekey.PoweringOff, "as the host is lost")
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "after the host was lost")
		applied(t, m, hostOn)
		clk.Advance(5 * time.Second)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		mustDo(t, m, cmd(guest, machine.GuestOff{Computer: "host", Start: 1, Lost: true}), machine.Refused)
	})
	t.Run("a power-on a constraint refuses leaves the computer off", func(t *testing.T) {
		hw := rigHardware()
		hw.Power.Constraints = map[string]platform.Constraint{"psu-up": {Require: "count(psu, healthy) >= 1", For: "power-on"}}
		m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, hostOn, restart, cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthCritical}),
			turnedOff(1))
		wantValue(t, m, hostPower, statekey.PowerOff, "once the guest is off and the PSU is not healthy")
		wantValue(t, m, nodePower, statekey.Standby, "the node, with the power-on refused")
		applied(t, m, cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthOK}), hostOn, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("a hook that declines the request arms nothing", func(t *testing.T) {
		m, _, b := up(t, nil)
		m.Hook("bmc", &recorder{decline: func(c machine.Command) bool { return c == restart }})
		applied(t, m, restart, turnedOff(1))
		wantValue(t, m, hostPower, statekey.PowerOff, "the guest's off after a restart the hook declined")
		applied(t, m, hostOn, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
}

// A backend attached to a computer in any state is given a start at once if the computer is powered, and the machine's
// state does not change.
func TestAttachAnyState(t *testing.T) {
	const (
		start = backend.Start
		kill  = backend.Kill
		reset = backend.Reset
		nmiOp = backend.NMI
	)
	for _, c := range []struct {
		name   string
		before []machine.Command // applied, and waited out
		during []machine.Command // applied, and attached in the middle of
		wait   time.Duration     // after the attach
		then   []machine.Command // after the wait
		wait2  time.Duration
		want   []backend.Order // the last of them an NMI, given after the wait2
	}{
		{"off", nil, nil, 0, []machine.Command{hostOn}, 5 * time.Second,
			[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		{"on", []machine.Command{hostOn}, nil, 0, nil, 0, []backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		{"powering on", nil, []machine.Command{hostOn}, 5 * time.Second, nil, 0,
			[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		{"powering off", []machine.Command{hostOn}, []machine.Command{hostOff}, 3 * time.Second,
			[]machine.Command{hostOn}, 5 * time.Second,
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
		{"in a host reset", []machine.Command{hostOn}, []machine.Command{hostCycle(bmc, machine.HostReset)}, 2 * time.Second,
			nil, 0, []backend.Order{anOrder(start, 1), resetOrder(reset, 1, 1), resetOrder(nmiOp, 1, 1)}},
		{"off in a DC cycle", []machine.Command{hostOn}, []machine.Command{hostCycle(bmc, machine.DCCycle)}, 4 * time.Second,
			nil, 0, []backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		{"off with no AC", []machine.Command{hostOn}, []machine.Command{feedOff}, 0, []machine.Command{feedOn, hostOn},
			5 * time.Second, []backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), delays: slow})
			applied(t, m, c.before...)
			clk.Advance(time.Hour)
			applied(t, m, c.during...)
			seq, b := m.View().Seq(), machinetest.NewBackend()
			attachTo(t, m, "host", b)
			nothingPublished(t, m, seq, "Attach")
			clk.Advance(c.wait)
			applied(t, m, c.then...)
			clk.Advance(c.wait2)
			applied(t, m, nmi)
			wantOrders(t, b, c.want...)
		})
	}
}

// atRest is the snapshot of m that leaves it at rest.
func atRest(t testing.TB, m *machine.Core) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := m.SaveAtRest(&b, nil); err != nil {
		t.Fatalf("SaveAtRest: %v", err)
	}
	return b.Bytes()
}

// installed is a machine built with o, at rest with the state snap holds.
func installed(t testing.TB, snap []byte, o rigOpts) *machine.Core {
	t.Helper()
	m := build(t, o)
	img, err := m.Prepare(bytes.NewReader(snap))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := m.InstallAtRest(img, nil); err != nil {
		t.Fatalf("InstallAtRest: %v", err)
	}
	return m
}

// successor is a machine built with o that goes on from the state of from, as a machine does that replaces another, up to
// the taking of its backends.
func successor(t testing.TB, from *machine.Core, o rigOpts) *machine.Core {
	t.Helper()
	return installed(t, atRest(t, from), o)
}

// A machine that replaces another goes on with its backends: the orders, the starts, what was asked of the OS.
func TestTakeBackends(t *testing.T) {
	const (
		start = backend.Start
		kill  = backend.Kill
		press = backend.Press
		nmiOp = backend.NMI
	)
	next := func(clk clock.Clock, os machine.Response, delays map[string]machine.Delays) rigOpts {
		return rigOpts{state: standby(), hosts: none(os), delays: delays, clk: clk}
	}
	t.Run("the guest's off of the old start reaches the new machine, and the old one gives no order after", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		applied(t, from, hostOn)
		clk.Advance(time.Hour)
		m := successor(t, from, next(clk, machine.OSHonours, nil))
		m.TakeBackends(from)
		applied(t, from, nmi)
		mustDo(t, from, turnedOff(1), machine.Unreachable)
		applied(t, m, turnedOff(1), hostOn, nmi)
		wantValue(t, m, hostPower, statekey.PowerOn, "after the guest's off and a power-on")
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
	t.Run("the backends of a machine already stopped are taken all the same", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		applied(t, from, hostOn)
		clk.Advance(time.Hour)
		m := successor(t, from, next(clk, machine.OSHonours, nil))
		from.Stop()
		m.TakeBackends(from)
		applied(t, m, hostOff)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1))
	})
	t.Run("a stopped machine takes nothing, and the backends stay with the one it was to replace", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		applied(t, from, hostOn)
		clk.Advance(time.Hour)
		m := successor(t, from, next(clk, machine.OSHonours, nil))
		m.Stop()
		m.TakeBackends(from)
		from.Resume()
		applied(t, from, hostOff)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1))
	})
	t.Run("what waits for a stalled backend still arrives, in order, before the new machine's", func(t *testing.T) {
		from, clk, b := backed(t, nil)
		release := b.Stall()
		defer release()
		applied(t, from, hostOn)
		b.Orders(t, 1)
		applied(t, from, nmi)
		m := successor(t, from, next(clk, machine.OSHonours, nil))
		m.TakeBackends(from)
		applied(t, m, hostOff)
		release()
		wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1), anOrder(kill, 1))
	})
	t.Run("a delayed press and a restart asked for go over", func(t *testing.T) {
		t.Run("a delayed press", func(t *testing.T) {
			from, clk, b := backedBy(t, machine.OSDelays, nil)
			applied(t, from, hostOn)
			clk.Advance(time.Hour)
			applied(t, from, shutdown)
			m := successor(t, from, next(clk, machine.OSDelays, nil))
			m.TakeBackends(from)
			clk.Advance(delayFor)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(nmiOp, 1))
		})
		t.Run("a restart asked of the OS", func(t *testing.T) {
			from, clk, b := backed(t, nil)
			applied(t, from, hostOn)
			clk.Advance(time.Hour)
			applied(t, from, restart)
			m := successor(t, from, next(clk, machine.OSHonours, nil))
			m.TakeBackends(from)
			applied(t, m, turnedOff(1), nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		})
		t.Run("a delayed restart", func(t *testing.T) {
			from, clk, b := backedBy(t, machine.OSDelays, nil)
			applied(t, from, hostOn)
			clk.Advance(time.Hour)
			applied(t, from, restart)
			m := successor(t, from, next(clk, machine.OSDelays, nil))
			m.TakeBackends(from)
			clk.Advance(delayFor)
			applied(t, m, turnedOff(1), nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		})
	})
	t.Run("a computer the new machine lacks, or has no host for, has its backend killed", func(t *testing.T) {
		hosts := map[string]machine.Host{"host": {OS: machine.OSHonours}, "arm": {OS: machine.OSHonours}}
		twin := func(t *testing.T) (*machine.Core, *machinetest.Backend, *machinetest.Backend) {
			from := build(t, rigOpts{hw: twinHardware(), state: twinOff(), hosts: hosts})
			host, arm := machinetest.NewBackend(), machinetest.NewBackend()
			attachTo(t, from, "host", host)
			attachTo(t, from, "arm", arm)
			applied(t, from, cmd(armBMC, machine.Power{Computer: "arm", Op: machine.On}))
			return from, host, arm
		}
		t.Run("hostless", func(t *testing.T) {
			from, host, arm := twin(t)
			m := build(t, rigOpts{hw: twinHardware(), state: twinOff(), hosts: map[string]machine.Host{"host": hosts["host"]}})
			m.TakeBackends(from)
			applied(t, m, hostOn)
			wantOrders(t, arm, anOrder(start, 1), anOrder(kill, 1))
			wantOrders(t, host, anOrder(start, 1))
		})
		t.Run("absent", func(t *testing.T) {
			from, host, arm := twin(t)
			m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			m.TakeBackends(from)
			applied(t, m, hostOn)
			wantOrders(t, arm, anOrder(start, 1), anOrder(kill, 1))
			wantOrders(t, host, anOrder(start, 1))
		})
	})
	t.Run("where the computer's power and the start disagree, a start or a kill is given", func(t *testing.T) {
		t.Run("the old start runs and the new machine's computer is off", func(t *testing.T) {
			from, _, b := backed(t, nil)
			applied(t, from, hostOn)
			m := build(t, next(clock.NewDriven(epoch), machine.OSHonours, nil))
			m.TakeBackends(from)
			applied(t, m, hostOn)
			wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2))
		})
		t.Run("the old start is killed, and a restart asked of it goes with it", func(t *testing.T) {
			from, clk, b := backed(t, slow)
			applied(t, from, hostOn)
			clk.Advance(time.Hour)
			applied(t, from, restart, turnedOff(1))
			m := build(t, next(clk, machine.OSHonours, slow))
			m.TakeBackends(from)
			applied(t, m, hostOn)
			clk.Advance(5 * time.Second)
			applied(t, m, hostOff)
			clk.Advance(time.Hour)
			wantValue(t, m, hostPower, statekey.PowerOff, "after a forced off of the start that followed")
			wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(kill, 2))
		})
		t.Run("the old start runs and the new machine's computer is about to power on", func(t *testing.T) {
			from, clk, b := backed(t, nil)
			applied(t, from, hostOn)
			other := build(t, next(clk, machine.OSHonours, slow))
			applied(t, other, hostOn)
			m := successor(t, other, next(clk, machine.OSHonours, slow))
			clk.Advance(5 * time.Second)
			m.TakeBackends(from)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
		})
		t.Run("none runs and the new machine's computer is on", func(t *testing.T) {
			from, _, b := backed(t, nil)
			m := build(t, rigOpts{hosts: none(machine.OSHonours)})
			m.TakeBackends(from)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(start, 1), anOrder(nmiOp, 1))
		})
	})
	t.Run("what is installed is aligned too", func(t *testing.T) {
		m, clk, b := backed(t, nil)
		off := saved(t, m)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		on := saved(t, m)
		mustRestore(t, m, off)
		mustRestore(t, m, on)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
}

// A transition that falls due while a machine is replaced by another is ordered once, whether it falls due before the new
// machine has the state or before it has the backends, and by the old one where the replacing fails.
func TestHandOverInTransition(t *testing.T) {
	const (
		start = backend.Start
		kill  = backend.Kill
		reset = backend.Reset
		press = backend.Press
		nmiOp = backend.NMI
		short = time.Millisecond // what is left of the transition as the old machine is saved
	)
	type replacing func(t *testing.T, from *machine.Core, o rigOpts, due func()) *machine.Core
	ways := map[string]replacing{
		"due before the state is installed": func(t *testing.T, from *machine.Core, o rigOpts, due func()) *machine.Core {
			snap := atRest(t, from)
			due()
			m := installed(t, snap, o)
			m.TakeBackends(from)
			return m
		},
		"due before the backends are taken": func(t *testing.T, from *machine.Core, o rigOpts, due func()) *machine.Core {
			m := successor(t, from, o)
			due()
			m.TakeBackends(from)
			return m
		},
		"due before the replacing fails": func(t *testing.T, from *machine.Core, o rigOpts, due func()) *machine.Core {
			successor(t, from, o).Stop()
			due()
			from.Resume()
			return from
		},
	}
	for _, c := range []struct {
		name   string
		os     machine.Response
		before []machine.Command // applied, and waited out
		during []machine.Command // applied, the transition begun
		wait   time.Duration     // how long it takes
		then   []machine.Command // an hour after the replacing, and waited out
		want   []backend.Order   // the last of them an NMI, given at the end
	}{
		{"a power-off", machine.OSHonours, []machine.Command{hostOn}, []machine.Command{hostOff}, 3 * time.Second,
			[]machine.Command{hostOn},
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
		{"a power-on", machine.OSHonours, nil, []machine.Command{hostOn}, 5 * time.Second, nil,
			[]backend.Order{anOrder(start, 1), anOrder(nmiOp, 1)}},
		{"a host reset", machine.OSHonours, []machine.Command{hostOn},
			[]machine.Command{hostCycle(bmc, machine.HostReset)}, 2 * time.Second, nil,
			[]backend.Order{anOrder(start, 1), resetOrder(reset, 1, 1), resetOrder(nmiOp, 1, 1)}},
		{"a DC cycle", machine.OSHonours, []machine.Command{hostOn},
			[]machine.Command{hostCycle(bmc, machine.DCCycle)}, 4 * time.Second, nil,
			[]backend.Order{anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
		{"the power-off of a graceful restart", machine.OSHonours, []machine.Command{hostOn},
			[]machine.Command{restart, turnedOff(1)}, 3 * time.Second, nil,
			[]backend.Order{anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2)}},
		{"a delayed shutdown", machine.OSDelays, []machine.Command{hostOn}, []machine.Command{shutdown}, delayFor, nil,
			[]backend.Order{anOrder(start, 1), anOrder(press, 1), anOrder(nmiOp, 1)}},
		{"a delayed restart", machine.OSDelays, []machine.Command{hostOn}, []machine.Command{restart}, delayFor, nil,
			[]backend.Order{anOrder(start, 1), anOrder(press, 1), anOrder(nmiOp, 1)}},
	} {
		for way, replace := range ways {
			t.Run(c.name+" "+way, func(t *testing.T) {
				from, clk, b := backedBy(t, c.os, slow)
				applied(t, from, c.before...)
				clk.Advance(time.Hour)
				applied(t, from, c.during...)
				clk.Advance(c.wait - short)
				m := replace(t, from, rigOpts{state: standby(), hosts: none(c.os), delays: slow, clk: clk},
					func() { clk.Advance(short) })
				clk.Advance(time.Hour)
				applied(t, m, c.then...)
				clk.Advance(time.Hour)
				applied(t, m, nmi)
				wantOrders(t, b, c.want...)
			})
		}
	}
	t.Run("a restart asked after its delay still powers the computer on again", func(t *testing.T) {
		from, clk, b := backedBy(t, machine.OSDelays, slow)
		applied(t, from, hostOn)
		clk.Advance(time.Hour)
		applied(t, from, restart)
		clk.Advance(delayFor - short)
		m := successor(t, from, rigOpts{state: standby(), hosts: none(machine.OSDelays), delays: slow, clk: clk})
		clk.Advance(short)
		m.TakeBackends(from)
		b.Orders(t, 2) // the press, with nothing more asked of the new machine
		applied(t, m, turnedOff(1))
		clk.Advance(time.Hour)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(press, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(nmiOp, 2))
	})
}

// A machine at rest publishes nothing as time passes, and answers as of the instant it was saved at. Resume has it go on,
// each thing that fell due meanwhile at its own instant, and changes nothing of a machine that runs.
func TestRest(t *testing.T) {
	t.Run("no transition falls due until Resume, which applies it at its instant", func(t *testing.T) {
		m, clk, b := backed(t, slow)
		applied(t, m, hostOn)
		clk.Advance(time.Hour)
		applied(t, m, hostOff)
		atRest(t, m)
		seq, due := m.View().Seq(), clk.Now().Add(3*time.Second)
		clk.Advance(time.Minute)
		refusedBy(t, m, hostOn, "transition")
		if !m.Powered("host") {
			t.Error("a computer whose power-off has not ended is not powered")
		}
		if err := m.Attach("host", b); !errors.Is(err, machine.ErrConfig) {
			t.Errorf("Attach of a computer that has a backend = %v", err)
		}
		atRest(t, m)
		nothingPublished(t, m, seq, "a minute at rest")
		m.Resume()
		wantValue(t, m, hostPower, statekey.PowerOff, "after the rest")
		batches, _, _ := m.Events(seq)
		if len(batches) == 0 || !batches[0].At.Equal(due) {
			t.Errorf("the rest ended with %+v, want the power-off at %v", batches, due)
		}
		applied(t, m, hostOn)
		clk.Advance(5 * time.Second)
		seq = m.View().Seq()
		m.Resume()
		nothingPublished(t, m, seq, "Resume of a machine that runs")
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2))
	})
	t.Run("what a command begins at rest begins at that instant, and goes on after it", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: slow})
		atRest(t, m)
		clk.Advance(4 * time.Second)
		applied(t, m, hostOn)
		m.Resume()
		wantValue(t, m, hostPower, statekey.PoweringOn, "4 s into a power-on of 5 s")
		clk.Advance(time.Second)
		wantValue(t, m, hostPower, statekey.PowerOn, "at its end")
	})
	t.Run("no tick is sampled at rest, and each is after it", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		clk.Advance(time.Second)
		atRest(t, m)
		seq := m.View().Seq()
		clk.Advance(3 * time.Second)
		nothingPublished(t, m, seq, "3 s at rest")
		m.Resume()
		clk.Advance(time.Second)
		batches, _, _ := m.Events(seq)
		var at []time.Time
		for _, b := range batches {
			at = append(at, b.At)
		}
		if want := []time.Time{tickAt(2), tickAt(3), tickAt(4), tickAt(5)}; !slices.EqualFunc(at, want, time.Time.Equal) {
			t.Errorf("the ticks came at %v, want %v", at, want)
		}
	})
	t.Run("a machine that takes over late on its ticks samples them before the state it takes", func(t *testing.T) {
		old, clk := sigRig(t, rigOpts{})
		clk.Advance(time.Minute)
		snap := atRest(t, old)
		lag := &laggard{now: epoch}
		m := build(t, rigOpts{clk: lag, hw: sigHardware(), state: sigOn()})
		lag.set(epoch.Add(2500 * time.Millisecond))
		img, err := m.Prepare(bytes.NewReader(snap))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.InstallAtRest(img, nil); err != nil {
			t.Fatal(err)
		}
		lag.set(epoch.Add(3 * time.Second))
		m.TakeBackends(old)
		batches, _, _ := m.Events(0)
		var at []time.Time
		for _, b := range batches {
			at = append(at, b.At)
		}
		want := []time.Time{tickAt(1), tickAt(2), epoch.Add(2500 * time.Millisecond), tickAt(3)}
		if !slices.EqualFunc(at, want, time.Time.Equal) {
			t.Errorf("the batches came at %v, want %v", at, want)
		}
	})
	t.Run("a machine stops at rest, and its Resume then returns", func(t *testing.T) {
		m, _, _ := backed(t, nil)
		atRest(t, m)
		m.Stop()
		m.Resume()
	})
}

// What a machine says of whether a computer is powered, it and a snapshot of it say alike.
func TestPowered(t *testing.T) {
	on := []machine.Command{hostOn}
	for _, c := range []struct {
		name   string
		before []machine.Command // applied, and waited out
		then   []machine.Command
		wait   time.Duration
		want   bool
	}{
		{"off", nil, nil, 0, false},
		{"powering on", nil, on, 0, true},
		{"on", on, nil, 0, true},
		{"powering off", on, []machine.Command{hostOff}, 0, true},
		{"in a host reset", on, []machine.Command{hostCycle(bmc, machine.HostReset)}, 0, true},
		{"off in a DC cycle", on, []machine.Command{hostCycle(bmc, machine.DCCycle)}, 0, true},
		{"off for good", on, []machine.Command{hostOff}, 3 * time.Second, false},
		{"off with no AC", on, []machine.Command{feedOff}, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), delays: slow})
			applied(t, m, c.before...)
			clk.Advance(time.Hour)
			applied(t, m, c.then...)
			clk.Advance(c.wait)
			img, err := m.Prepare(bytes.NewReader(saved(t, m)))
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := img.Powered("host"); got != c.want {
				t.Errorf("the snapshot's Powered = %v, want %v", got, c.want)
			}
			if got := m.Powered("host"); got != c.want {
				t.Errorf("the machine's Powered = %v, want %v", got, c.want)
			}
			if img.Powered("nowhere") || m.Powered("nowhere") {
				t.Error("a computer there is not is powered")
			}
		})
	}
}

// marking is a backend that tells when it is given an NMI, which no command of the test below gives but its last.
type marking struct {
	*machinetest.Backend
	marked chan struct{}
}

func (k *marking) Do(o backend.Order) {
	k.Backend.Do(o)
	if o.Op == backend.NMI {
		close(k.marked)
	}
}

// Commands and guests' words on both machines while one takes the backends of the other leave the backend as the new
// machine's computer is: every start numbered in turn, each kill of the start that runs, and a start running at the end.
func TestTakeBackendsConcurrent(t *testing.T) {
	from, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	b := &marking{Backend: machinetest.NewBackend(), marked: make(chan struct{})}
	attachTo(t, from, "host", b)
	applied(t, from, hostOn)
	m := successor(t, from, rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk})
	var wg sync.WaitGroup
	drive := func(c *machine.Core) {
		defer wg.Done()
		for i := range 40 {
			c.Do(hostOff)
			c.Do(hostOn)
			c.Do(turnedOff(uint64(i%5 + 1)))
			c.Do(hostOn)
		}
	}
	wg.Add(3)
	go drive(from)
	go drive(m)
	go func() {
		defer wg.Done()
		m.TakeBackends(from)
	}()
	wg.Wait()
	applied(t, m, hostOn, nmi)
	await.Within(t, b.marked, "the last NMI")
	var running bool
	var last uint64
	for _, o := range b.Orders(t, 0) {
		switch {
		case o.Op == backend.Start && !running && o.Start == last+1:
			running, last = true, o.Start
		case o.Op == backend.Kill && running && o.Start == last:
			running = false
		case o.Op == backend.NMI && running && o.Start == last:
		default:
			t.Fatalf("the backend was given %+v with start %d running %v: orders %+v", o, last, running, b.Orders(t, 0))
		}
	}
	if !running {
		t.Errorf("no start runs, but the computer is on: orders %+v", b.Orders(t, 0))
	}
}

// doomed is a backend that is told of a kill that waits.
type doomed struct {
	*machinetest.Backend
	of chan uint64
}

func (d doomed) Doom(start uint64) { d.of <- start }

func TestBackendDoomed(t *testing.T) {
	m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	b := doomed{machinetest.NewBackend(), make(chan uint64, 8)}
	attachTo(t, m, "host", b)
	release := b.Stall()
	defer release()
	applied(t, m, hostOn)
	b.Orders(t, 1)
	applied(t, m, nmi, hostCycle(bmc, machine.HostReset))
	if len(b.of) != 0 {
		t.Error("told of a kill as a reset waits")
	}
	applied(t, m, hostOff, hostOn, hostOff)
	for _, want := range []uint64{1, 2} { // the start in front of them is under way still
		if len(b.of) == 0 {
			t.Fatalf("not told of the kill of start %d as it waits", want)
		}
		if got := <-b.of; got != want {
			t.Errorf("told of the kill of start %d, want %d", got, want)
		}
	}
	release()
	wantOrders(t, b.Backend, anOrder(backend.Start, 1), anOrder(backend.NMI, 1), resetOrder(backend.Reset, 1, 1),
		resetOrder(backend.Kill, 1, 1), anOrder(backend.Start, 2), anOrder(backend.Kill, 2))
}
