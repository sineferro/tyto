// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

func portLink(port string, down bool) machine.Command {
	return cmd(operator, machine.PortLink{Computer: "host", Port: port, Down: down})
}

// The link of a port is a fact of its own beside the port's cable: the port is up only where its cable is in and its link is up.
func TestPortLink(t *testing.T) {
	const port = "eth0"
	wantUp := func(t *testing.T, m *machine.Core, when string, want bool) {
		t.Helper()
		if got := machine.PortUp(m.View(), "host", port); got != want {
			t.Errorf("%s the port is up: %v, want %v", when, got, want)
		}
	}
	t.Run("a port is up only where its link and its cable both let it be, and neither undoes the other", func(t *testing.T) {
		m := build(t, rigOpts{})
		wantUp(t, m, "at the start", true)
		for _, step := range []struct {
			name string
			c    machine.Command
			up   bool
		}{
			{"with its link down", portLink(port, true), false},
			{"with its cable pulled too", pull("host", port, true), false},
			{"with its link up and its cable out", portLink(port, false), false},
			{"with its cable back", pull("host", port, false), true},
			{"with its cable pulled again", pull("host", port, true), false},
			{"with its link down again", portLink(port, true), false},
			{"with its cable back and its link down", pull("host", port, false), false},
			{"with another port's link up", portLink("eth1", false), false},
			{"with both", portLink(port, false), true},
		} {
			applied(t, m, step.c)
			wantUp(t, m, step.name, step.up)
		}
	})
	t.Run("a link set as it is changes nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, portLink(port, false), machine.Applied)
		nothingPublished(t, m, 0, "a link up that was up")
		applied(t, m, portLink(port, true))
		seq := m.View().Seq()
		mustDo(t, m, portLink(port, true), machine.Applied)
		nothingPublished(t, m, seq, "a link down that was down")
	})
	t.Run("many are set in one step with the links of parts, or none of them", func(t *testing.T) {
		defer machine.SetLinksDown(1)()
		m := build(t, rigOpts{})
		down := func(ports ...string) machine.Command {
			var a machine.Links
			for _, p := range ports {
				a.Ports = append(a.Ports, machine.PortLink{Computer: "host", Port: p, Down: true})
			}
			return cmd(operator, a)
		}
		refusedAll(t, m, machine.Invalid, down(port, "eth1"))
		wantUp(t, m, "after an act with one too many", true)
		applied(t, m, down(port))
		wantUp(t, m, "after an act that is taken", false)
	})
	t.Run("the bound is on what one act leaves down, in whatever order it lists its ports", func(t *testing.T) {
		defer machine.SetLinksDown(1)()
		up := machine.PortLink{Computer: "host", Port: port}
		one := machine.PortLink{Computer: "host", Port: "eth1", Down: true}
		two := machine.PortLink{Computer: "host", Port: "eth2", Down: true}
		for _, c := range []struct {
			ports []machine.PortLink
			fits  bool
		}{
			{[]machine.PortLink{up, one}, true}, {[]machine.PortLink{one, up}, true},
			{[]machine.PortLink{up, one, two}, false}, {[]machine.PortLink{one, two, up}, false},
		} {
			m := build(t, rigOpts{})
			applied(t, m, portLink(port, true))
			act := cmd(operator, machine.Links{Ports: c.ports})
			if c.fits {
				applied(t, m, act)
			} else {
				refusedAll(t, m, machine.Invalid, act)
			}
			wantUp(t, m, "after the act", c.fits)
			if got := machine.PortUp(m.View(), "host", "eth1"); got == c.fits {
				t.Errorf("%+v leaves eth1 up: %v", c.ports, got)
			}
		}
	})
	t.Run("it holds through a power-off, every reset and the loss of AC", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		applied(t, m, portLink(port, true))
		for _, step := range []struct {
			name string
			cs   []machine.Command
		}{
			{"after a power-off", []machine.Command{hostOff}},
			{"after a host reset", []machine.Command{hostOn, cmd(bmc, machine.Reset{Target: "host", Class: machine.HostReset})}},
			{"after an AC cycle", []machine.Command{cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle})}},
			{"after the loss of AC", []machine.Command{feedOff}},
			{"after its return", []machine.Command{acBack}},
		} {
			applied(t, m, step.cs...)
			clk.Advance(time.Hour)
			wantUp(t, m, step.name, false)
		}
	})
	t.Run("a snapshot holds it, and one that says nothing of it restores the link up", func(t *testing.T) {
		m := build(t, rigOpts{})
		before := saved(t, m)
		applied(t, m, portLink(port, true))
		down := saved(t, m)
		mustRestore(t, m, before)
		wantUp(t, m, "restored to a snapshot with no word of links", true)
		mustRestore(t, m, down)
		wantUp(t, m, "restored to one with the link down", false)
		if got := read(m.View(), portA); !maps.Equal(got, map[statekey.Key]machine.Value{}) {
			t.Errorf("the restore pulled the cable: %+v", got)
		}
	})
	t.Run("a snapshot with the link of a part's port down, with text, or past the bound is refused", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, portLink(port, true))
		blob := saved(t, m)
		add := func(k statekey.Key) []byte {
			return mutate(t, blob, func(v map[string]any) {
				stateOf(v)[k.String()] = map[string]any{"text": "", "validity": "valid"}
			})
		}
		tryRestore(t, add(statekey.LinkDown("gpu1", port)), machine.ErrSnapshot)
		tryRestore(t, withText(t, blob, statekey.LinkDown("host", port), "x"), machine.ErrSnapshot)
		defer machine.SetLinksDown(1)()
		tryRestore(t, blob)
		tryRestore(t, add(statekey.LinkDown("host", "eth1")), machine.ErrSnapshot)
	})
	t.Run("the computer's backend is told of the ports that are not up, each once and only as that changes", func(t *testing.T) {
		m, _, b := backed(t, nil)
		const cable = backend.Cable
		orders := []backend.Order{carrying(backend.Start, 1, "", `["eth1"]`)}
		applied(t, m, portLink("eth1", true), hostOn)
		// Each order is waited for, as a newer takes the place of one that waits.
		told := func(ports string, cs ...machine.Command) {
			t.Helper()
			b.Orders(t, len(orders))
			applied(t, m, cs...)
			orders = append(orders, carrying(cable, 1, "", ports))
		}
		told(`["eth0","eth1"]`, pull("host", port, true))
		applied(t, m, portLink(port, true), pull("host", port, false))
		told(`["eth0"]`, portLink("eth1", false))
		told("", portLink(port, false))
		wantOrders(t, b, orders...)
	})
}
