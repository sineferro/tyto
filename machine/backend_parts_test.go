// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

// partsBackend is a backend with devices of parts, one of which no machine has.
type partsBackend struct{ *machinetest.Backend }

func (partsBackend) Parts() []string { return []string{"card1", "card2", "m2", "accel1", "ghost"} }

// A backend that names parts is told which of them work, and has a number that is another for one that went and came back.
func TestBackendParts(t *testing.T) {
	const p = "propagate"
	hw := func() *platform.Hardware {
		h := seatHardware(platform.Faults{})
		// The accelerator, and the riser with the cards on it, lose their power for a moment as the host is reset.
		for part, takes := range map[string]string{"host": p, "accel1": "dc-cycle", "riser": "dc-cycle"} {
			c := h.Statechart[part]
			c.ParentEvents = maps.Clone(c.ParentEvents)
			c.ParentEvents["host-reset"] = takes
			h.Statechart[part] = c
		}
		// The drive on the card has a power of its own.
		h.Statechart["m2"] = chart("host", []string{statekey.PowerRegion}, map[string]string{"power-on": p, "power-off": p}, nil)
		h.Components["accel1"] = platform.Component{Kind: "accelerator", Firmware: []string{"fw"}}
		h.Wiring["bmc"] = platform.Wiring{Power: "host", Flash: []string{"accel1"}}
		h.FirmwareRules = map[string]platform.FirmwareRule{"accelerator.fw": {RealisedBy: "ac-cycle", Interrupted: platform.Dark}}
		return h
	}
	seated := func() map[statekey.Key]machine.Value {
		s := seatOn()
		s[hostBoot], s[pw("m2")] = valid(complete), valid(statekey.PowerOn)
		s[statekey.Slot("accel1", "fw", statekey.Active)] = valid("1")
		return s
	}
	opts := func(state map[statekey.Key]machine.Value, clk clock.Clock) rigOpts {
		return rigOpts{hw: hw(), state: state, hosts: none(machine.OSHonours), clk: clk}
	}
	rig := func(t *testing.T, state map[statekey.Key]machine.Value) (*machine.Core, *clock.Driven, *machinetest.Backend) {
		t.Helper()
		clk := clock.NewDriven(epoch)
		m, b := build(t, opts(state, clk)), machinetest.NewBackend()
		attachTo(t, m, "host", partsBackend{b})
		return m, clk, b
	}
	absent := func(part string, back bool) machine.Command {
		return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent, Clear: back})
	}
	link := func(part string, width int) machine.Command {
		return cmd(operator, machine.Link{Component: part, Width: width})
	}
	const all = `{"accel1":0,"card1":0,"card2":0,"m2":0}`
	part := func(op backend.Op, n uint64, parts string) backend.Order {
		return backend.Order{Op: op, Start: n, Attached: backend.Attached{Parts: parts}}
	}
	reseat := func(part string) machine.Command { return cmd(operator, machine.Reseat{Component: part}) }
	replace := cmd(operator, machine.Replace{Component: "accel1", Serial: "SN-2"})
	type step struct {
		act   machine.Command
		parts string // of the order that it gives; "" for none
	}
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"a part taken out and put back", []step{{absent("card1", false), `{"accel1":0,"card2":0}`},
			{absent("card1", true), `{"accel1":0,"card1":1,"card2":0,"m2":1}`}}},
		{"one that goes with the part that carries it", []step{{absent("riser", false), `{"accel1":0}`},
			{absent("riser", true), `{"accel1":0,"card1":1,"card2":1,"m2":1}`}}},
		{"a reseat, which is one act", []step{{reseat("card1"), `{"accel1":0,"card1":1,"card2":0,"m2":1}`}}},
		{"a replacement", []step{{replace, `{"accel1":1,"card1":0,"card2":0,"m2":0}`}}},
		{"a part that a flash cut short leaves dark, until another is in its place", []step{
			{flash(bmc, "accel1", "2", time.Minute), ""}, {reseat("accel1"), `{"card1":0,"card2":0,"m2":0}`},
			{reseat("accel1"), ""}, {replace, `{"accel1":1,"card1":0,"card2":0,"m2":0}`}}},
		{"a link that is down, and up again", []step{{link("card1", 0), `{"accel1":0,"card2":0,"m2":0}`},
			{link("card1", 8), `{"accel1":0,"card1":1,"card2":0,"m2":0}`}}},
		{"a link of fewer lanes", []step{{link("card1", 1), ""}, {link("card1", 16), ""},
			{cmd(operator, machine.Misseat{Component: "card1"}), ""}}},
		{"a seat that leaves a link no lane", []step{
			{cmd(operator, machine.Misseat{Component: "card2"}), `{"accel1":0,"card1":0,"m2":0}`},
			{reseat("card2"), `{"accel1":0,"card1":0,"card2":1,"m2":0}`}}},
		{"a part that the backend does not name", []step{{absent("nic1", false), ""}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, b := rig(t, seated())
			want := []backend.Order{part(backend.Start, 1, all)}
			for _, s := range c.steps {
				applied(t, m, s.act)
				if s.parts != "" {
					want = append(want, part(backend.Part, 1, s.parts))
					b.Orders(t, len(want)) // or the next would be given in its place
				}
				told := want[len(want)-1].Attached.Parts
				for _, p := range (partsBackend{}).Parts() {
					if works := strings.Contains(told, strconv.Quote(p)); m.Works("host", p) != works {
						t.Errorf("after %+v %s works = %t, and the backend is told %s", s.act.Act, p, !works, told)
					}
				}
			}
			applied(t, m, nmi)
			wantOrders(t, b, append(want, anOrder(backend.NMI, 1))...)
		})
	}
	t.Run("a part that is out or off is none that works, each as it is", func(t *testing.T) {
		for name, c := range map[string]struct {
			key  statekey.Key
			text string
			want string
		}{
			"out": {statekey.Faulted("accel1", statekey.FaultAbsent), "", `{"card1":0,"card2":0,"m2":0}`},
			"off": {pw("accel1"), statekey.PowerOff, `{"card1":0,"card2":0,"m2":0}`},
			"off by what carries it, but for one with its own power": {pw("riser"), statekey.PowerOff,
				`{"accel1":0,"m2":0}`},
		} {
			state := seated()
			state[c.key] = valid(c.text)
			_, _, b := rig(t, state)
			if got := b.Orders(t, 1)[0].Attached.Parts; got != c.want {
				t.Errorf("%s: %s, want %s", name, got, c.want)
			}
		}
	})
	t.Run("of the orders that wait the last alone is given, with all that went meanwhile", func(t *testing.T) {
		m, _, b := rig(t, seated())
		b.Orders(t, 1)
		release := b.Stall()
		applied(t, m, nmi) // which is being given
		b.Orders(t, 2)
		applied(t, m, absent("card1", false), absent("card1", true), reseat("card1"))
		release()
		applied(t, m, nmi)
		wantOrders(t, b, part(backend.Start, 1, all), anOrder(backend.NMI, 1),
			part(backend.Part, 1, `{"accel1":0,"card1":2,"card2":0,"m2":2}`), anOrder(backend.NMI, 1))
	})
	t.Run("a power cycle takes nothing out ahead of the kill, and the next start has it all", func(t *testing.T) {
		m, _, b := rig(t, seated())
		applied(t, m, hostOff, absent("m2", false), hostOn)
		wantOrders(t, b, part(backend.Start, 1, all), anOrder(backend.Kill, 1),
			part(backend.Start, 2, `{"accel1":1,"card1":1,"card2":1}`))
	})
	t.Run("a reset that a part has its power cut for a moment by is told with the reset", func(t *testing.T) {
		m, _, b := rig(t, seated())
		applied(t, m, hostCycle(bmc, machine.HostReset))
		want := resetOrder(backend.Reset, 1, 1)
		want.Attached.Parts = `{"accel1":1,"card1":1,"card2":1,"m2":0}`
		wantOrders(t, b, part(backend.Start, 1, all), want)
	})
	t.Run("a machine that takes the backend goes on with the numbers", func(t *testing.T) {
		from, clk, b := rig(t, seated())
		applied(t, from, cmd(operator, machine.Reseat{Component: "accel1"}))
		b.Orders(t, 2)
		snap := atRest(t, from)
		applied(t, from, absent("card1", false))
		b.Orders(t, 3)
		m := installed(t, snap, opts(seated(), clk))
		m.TakeBackends(from)
		wantOrders(t, b, part(backend.Start, 1, all), part(backend.Part, 1, `{"accel1":1,"card1":0,"card2":0,"m2":0}`),
			part(backend.Part, 1, `{"accel1":1,"card2":0}`),
			part(backend.Part, 1, `{"accel1":1,"card1":1,"card2":0,"m2":1}`))
	})
	t.Run("a backend that names none is told of none", func(t *testing.T) {
		m, b := build(t, opts(seated(), clock.NewDriven(epoch))), machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, cmd(operator, machine.Reseat{Component: "card1"}), nmi)
		if got := b.Orders(t, 2); !slices.Equal(got, []backend.Order{anOrder(backend.Start, 1), anOrder(backend.NMI, 1)}) {
			t.Errorf("the backend got %+v", got)
		}
	})
}
