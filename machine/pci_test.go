// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

// busLines is the layout of the bus rig, each function by its address, what it is behind, its class and its part. Two switches
// are one behind the other, and a root port is a part of its own, as are a port of the first switch, the near side of a third
// switch behind that, and its port, in which is a card with a switch on it. The network card has a way by a switch and one by a
// port of its own. The port of the last card has no link in the hardware file. The bridge that a virtual function of card1 is
// behind is not known.
var busLines = []string{
	"40:01.0 root 060400",
	"41:00.0 40:01.0 060400 sw1",
	"42:00.0 41:00.0 060400 sw1",
	"42:01.0 41:00.0 060400 sw1",
	"42:02.0 41:00.0 060400",
	"43:00.0 42:00.0 030200 card1",
	"43:01.0 ? 030200 card1",
	"44:00.0 42:01.0 060400 sw2",
	"45:00.0 44:00.0 060400 sw2",
	"46:00.0 45:00.0 010802 drive1",
	"47:00.0 42:02.0 020000 nic1",
	"42:03.0 41:00.0 060400 port2",
	"48:00.0 42:03.0 060400 sw3",
	"49:00.0 48:00.0 060400 port3",
	"4a:00.0 49:00.0 060400 card3",
	"4b:00.0 4a:00.0 060400 card3",
	"4c:00.0 4b:00.0 030200 card3",
	"50:01.0 root 060400 port1",
	"51:00.0 50:01.0 030200 card2",
	"51:00.1 50:01.0 040300 sound1",
	"60:01.0 root 060400 port4",
	"61:00.0 60:01.0 020000 nic1",
	"70:01.0 root 060400 port5",
	"71:00.0 70:01.0 030200 card4",
}

func functions(t testing.TB, lines ...string) []platform.PCIFunction {
	t.Helper()
	address := func(s string) (a pci.Address) {
		if strings.Count(s, ":") == 1 {
			s = "0000:" + s
		}
		if err := a.UnmarshalText([]byte(s)); err != nil {
			t.Fatal(err)
		}
		return a
	}
	var out []platform.PCIFunction
	for _, l := range lines {
		w := append(strings.Fields(l), "")
		f := platform.PCIFunction{Part: w[3]}
		f.Address, f.Class = address(w[0]), new(pci.Class)
		if err := f.Class.UnmarshalText([]byte(w[2])); err != nil {
			t.Fatal(err)
		}
		switch w[1] {
		case "root":
			on := f.Address.On()
			f.Root = &on
		case "?":
		default:
			behind := address(w[1])
			f.Parent = &behind
		}
		out = append(out, f)
	}
	return out
}

func busTree(t testing.TB, lines ...string) *machine.PCITree {
	t.Helper()
	return machine.NewPCITree("host", functions(t, lines...))
}

// busHardware is one computer with what busLines has, and a board that carries the first switch. That switch has a power of its
// own, which a DC cycle leaves off, and firmware that a flash cut short leaves dark. Nothing says of any part behind it that it
// carries that part.
func busHardware() *platform.Hardware {
	const p = "propagate"
	power := []string{statekey.PowerRegion}
	follows := map[string]string{"ac-loss": p, "power-on": p, "power-off": p}
	return &platform.Hardware{
		SKU:       "bus",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{
			"base": {Kind: "board"}, "sw1": {Kind: "switch", Board: "base", Firmware: []string{"fw"}}, "sw2": {Kind: "switch"},
			"port1": {Kind: "port"}, "card1": {Kind: "card", Firmware: []string{"fw"}}, "card2": {Kind: "card"},
			"sound1": {Kind: "card"}, "port2": {Kind: "port"}, "sw3": {Kind: "switch-side"}, "port3": {Kind: "port"},
			"card3": {Kind: "card"}, "port4": {Kind: "port"}, "port5": {Kind: "port"}, "card4": {Kind: "card"},
			"nic1": {Kind: "nic"}, "drive1": {Kind: "drive"},
		},
		Links: map[string]platform.Link{"sw1": {Width: 16}, "sw2": {Width: 8}, "port1": {Width: 8}, "card1": {Width: 16},
			"card2": {Width: 16}, "nic1": {Width: 8}, "drive1": {Width: 4}, "port2": {Width: 8}, "sw3": {Width: 16},
			"port3": {Width: 16}, "card3": {Width: 16}, "port4": {Width: 8}, "card4": {Width: 8}},
		Power: platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}},
			Constraints: map[string]platform.Constraint{"card-min": {Require: "count(card, healthy) >= 5", For: "host-reset"}}},
		Signals: map[string]platform.Signal{"card1.temp": {From: "40"}},
		Wiring:  map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"sw1", "card1"}}},
		FirmwareRules: map[string]platform.FirmwareRule{"switch.fw": {RealisedBy: "ac-cycle", Interrupted: platform.Dark},
			"card.fw": {RealisedBy: "none"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion, statekey.BootProgress},
				map[string]string{"ac-loss": p, "host-reset": p, "dc-cycle": p}, nil),
			"sw1": chart("host", power, map[string]string{"ac-loss": p, "power-on": p, "power-off": p,
				"host-reset": "dc-cycle"}, map[string]string{"power-on": "mirror(sw1.health) != critical"}),
			"card1": chart("host", power, follows, nil),
		},
	}
}

func busOn() map[statekey.Key]machine.Value {
	return map[statekey.Key]machine.Value{
		nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn), hostBoot: valid(complete),
		pw("sw1"): valid(statekey.PowerOn), pw("card1"): valid(statekey.PowerOn),
		statekey.Serial("sw1"): valid("SN-1"), statekey.Region("sw1", statekey.HealthRegion): valid(statekey.HealthOK),
		statekey.Slot("sw1", "fw", statekey.Active): valid("1"), statekey.Slot("card1", "fw", statekey.Active): valid("1"),
	}
}

func busOpts(t testing.TB) rigOpts {
	return rigOpts{hw: busHardware(), state: busOn(), hosts: none(machine.OSHonours),
		pci: []*machine.PCITree{busTree(t, busLines...)}}
}

func out(part string) machine.Command {
	return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent})
}

func back(part string) machine.Command {
	return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent, Clear: true})
}

func linkAt(part string, width int) machine.Command {
	return cmd(operator, machine.Link{Component: part, Width: width})
}

func condition(part, health string) machine.Command {
	return cmd(operator, machine.Condition{Component: part, Health: health})
}

// busWidths are the widths of the links of the bus rig, but for those of but.
func busWidths(but map[string]string) map[statekey.Key]string {
	want := map[statekey.Key]string{}
	for part, w := range map[string]string{"sw1": "16", "sw2": "8", "port1": "8", "card1": "16", "card2": "16", "nic1": "8",
		"drive1": "4", "port2": "8", "sw3": "16", "port3": "16", "card3": "16", "port4": "8", "card4": "8"} {
		if n, ok := but[part]; ok {
			w = n
		}
		want[statekey.Region(part, statekey.LinkWidth)] = w
	}
	return want
}

func TestPCIBridge(t *testing.T) {
	type texts = map[string]string
	hostReset := cmd(bmc, machine.Reset{Target: "host", Class: machine.HostReset})
	behind := texts{"sw2": "0", "card1": "0", "drive1": "0", "port2": "0", "sw3": "0", "port3": "0",
		"card3": "0"} // the network card has another way
	broken := maps.Clone(behind)
	broken["sw1"] = "0"
	all := slices.Collect(maps.Keys(broken))
	with := func(a, b texts) texts {
		a = maps.Clone(a)
		maps.Copy(a, b)
		return a
	}
	misseat := func(part string) machine.Command { return cmd(operator, machine.Misseat{Component: part}) }
	reseat := func(part string) machine.Command { return cmd(operator, machine.Reseat{Component: part}) }
	for _, c := range []struct {
		name  string
		acts  []machine.Command
		want  texts    // the widths that are others than at the start
		fails []string // the parts that do not work
		mends []machine.Command
	}{
		{"whole", nil, nil, nil, nil},
		{"out", []machine.Command{out("sw1")}, broken, all, []machine.Command{back("sw1")}},
		{"out with the board that carries it", []machine.Command{out("base")}, broken,
			append([]string{"base"}, all...), []machine.Command{reseat("base")}},
		{"its link down", []machine.Command{linkAt("sw1", 0)}, broken, all,
			[]machine.Command{linkAt("sw1", 16)}},
		{"dark", []machine.Command{flash(bmc, "sw1", "2", time.Minute), reseat("sw1")}, behind,
			all,
			[]machine.Command{cmd(operator, machine.Replace{Component: "sw1", Serial: "SN-2"})}},
		{"without power while the computer has it", []machine.Command{condition("sw1", statekey.HealthCritical), hostOff, hostOn},
			behind, all,
			[]machine.Command{condition("sw1", statekey.HealthOK), hostOff, hostOn}},
		{"the inner of two", []machine.Command{out("sw2")}, texts{"sw2": "0", "drive1": "0"}, []string{"sw2", "drive1"},
			[]machine.Command{back("sw2")}},
		{"both of two, the outer mended", []machine.Command{out("sw2"), out("sw1"), back("sw1")},
			texts{"sw2": "0", "drive1": "0"}, []string{"sw2", "drive1"}, []machine.Command{back("sw2")}},
		{"a switch in fewer lanes, whose ports have links of their own", []machine.Command{linkAt("sw1", 2), misseat("sw2")},
			texts{"sw1": "2", "sw2": "4"}, nil, []machine.Command{linkAt("sw1", 16), reseat("sw2")}},
		{"a port in fewer lanes, whose link is that of what is in it", []machine.Command{misseat("port1")},
			texts{"port1": "4", "card2": "4"}, nil, []machine.Command{reseat("port1")}},
		{"one of two ways narrower than the other", []machine.Command{misseat("port4")}, texts{"port4": "4"}, nil,
			[]machine.Command{reseat("port4")}},
		{"both ways of a card out", []machine.Command{out("sw1"), out("port4")}, with(broken, texts{"port4": "0", "nic1": "0"}),
			append([]string{"port4", "nic1"}, all...), []machine.Command{back("sw1"), back("port4")}},
		{"out, and the computer off", []machine.Command{hostOff, out("sw1")}, broken, all,
			[]machine.Command{back("sw1"), hostOn}},
		{"a switch's port in fewer lanes, and no more than the link in it", []machine.Command{misseat("port2")},
			texts{"port2": "4", "sw3": "4"}, nil, []machine.Command{reseat("port2")}},
		{"the near side of a switch in fewer lanes", []machine.Command{linkAt("sw3", 1)}, texts{"sw3": "1"}, nil,
			[]machine.Command{linkAt("sw3", 16)}},
		{"a port in fewer lanes, with a card in it that has a switch", []machine.Command{misseat("port3")},
			texts{"port3": "8", "card3": "8"}, nil, []machine.Command{reseat("port3")}},
		{"a port wider than what is in it is set to", []machine.Command{linkAt("card2", 2)}, texts{"card2": "2"}, nil,
			[]machine.Command{linkAt("card2", 16)}},
		{"a port out", []machine.Command{out("port1")}, texts{"port1": "0", "card2": "0"}, []string{"port1", "card2", "sound1"},
			[]machine.Command{back("port1")}},
		{"the first function of a device out, of whose parts another stays",
			[]machine.Command{out("card2")}, texts{"card2": "0"}, []string{"card2"}, []machine.Command{back("card2")}},
		{"an endpoint out", []machine.Command{out("card1")}, texts{"card1": "0"}, []string{"card1"},
			[]machine.Command{back("card1")}},
		{"the computer off, which takes the power of the switch too", []machine.Command{hostOff}, nil, []string{"sw1", "card1"},
			[]machine.Command{hostOn}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, busOpts(t))
			is := func(when string, want texts, fails []string) {
				t.Helper()
				wantTexts(t, m, when, busWidths(want))
				for part := range busHardware().Components {
					if works := m.Works("host", part); works == slices.Contains(fails, part) {
						t.Errorf("%s: %s works = %t", when, part, works)
					}
				}
			}
			applied(t, m, c.acts...)
			is("broken", c.want, c.fails)
			restoresInto(t, m, busOpts(t), c.name)
			applied(t, m, c.mends...)
			is("mended", nil, nil)
		})
	}
	t.Run("what is behind one that is out is in and has power, is read, flashed and counted, and nothing of it was cut",
		func(t *testing.T) {
			m := build(t, busOpts(t))
			before := maps.Collect(everything(m))
			applied(t, m, flash(bmc, "card1", "2", time.Minute))
			seq := m.View().Seq()
			applied(t, m, out("sw1"))
			got := map[statekey.Key]string{}
			for _, e := range since(t, m, seq)[0].Events {
				got[e.Key] = e.Value.Text
			}
			want := map[statekey.Key]string{statekey.Faulted("sw1", statekey.FaultAbsent): ""}
			for part := range broken {
				want[statekey.Region(part, statekey.LinkWidth)] = "0"
			}
			if !maps.Equal(got, want) {
				t.Errorf("a switch taken out changes %v, want %v", got, want)
			}
			applied(t, m, hostReset) // which its constraint lets by for five healthy cards
			applied(t, m, back("sw1"))
			delete(before, statekey.Slot("card1", "fw", statekey.Applying))
			for k, v := range before {
				if k != hostResets && k.Owner() != "host" {
					wantValue(t, m, k, v.Text, "mended")
				}
			}
		})
	t.Run("a width set while the switch is out shows once it is back", func(t *testing.T) {
		m := build(t, busOpts(t))
		applied(t, m, out("sw1"), linkAt("card1", 4))
		wantValue(t, m, card1Link, "0", "set under a switch that is out")
		applied(t, m, back("sw1"))
		wantValue(t, m, card1Link, "4", "the switch back")
	})
	t.Run("a machine with no layout has nothing behind a switch", func(t *testing.T) {
		o := busOpts(t)
		o.pci = nil
		m := build(t, o)
		applied(t, m, out("sw1"))
		wantTexts(t, m, "no layout", busWidths(texts{"sw1": "0", "card2": "16", "sw3": "16"}))
	})
	t.Run("a layout that names a part or a computer that there is none of is refused", func(t *testing.T) {
		with := func(tree *machine.PCITree) machine.Config {
			return machine.Config{SKU: "bus", Hardware: busHardware(), State: busOn(), PCI: []*machine.PCITree{tree}}
		}
		tryNew(t, "the layout", with(busTree(t, busLines...)), true)
		tryNew(t, "another part", with(busTree(t, "41:00.0 root 060400 sw9")), false)
		tryNew(t, "another computer", with(machine.NewPCITree("arm", functions(t, busLines...))), false)
	})
}

func everything(m *machine.Core) func(func(statekey.Key, machine.Value) bool) {
	return func(yield func(statekey.Key, machine.Value) bool) {
		_, held := m.State()
		for _, h := range held {
			if !yield(h.Key, h.Value) {
				return
			}
		}
	}
}

// A start shows the links as its faults have them, and keeps each set at what it had before.
func TestPCIBridgeStart(t *testing.T) {
	absent := statekey.Faulted("sw1", statekey.FaultAbsent)
	for _, c := range []struct {
		name  string
		start map[statekey.Key]string
		want  string // the link's width with the switch as it starts
		whole string // and once the switch is in, and has power and its link
	}{
		{"nothing said of the link", map[statekey.Key]string{absent: ""}, "0", "16"},
		{"the link seen down, as one behind a switch that is out is", map[statekey.Key]string{absent: "", card1Link: "0"},
			"0", "16"},
		{"the link seen as it was with the switch in", map[statekey.Key]string{absent: "", card1Link: "8"}, "0", "8"},
		{"the link down by itself", map[statekey.Key]string{card1Link: "0"}, "0", "0"},
		{"the switch off under a computer that is on", map[statekey.Key]string{pw("sw1"): statekey.PowerOff, card1Link: "16"},
			"0", "16"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := busOpts(t)
			for k, text := range c.start {
				o.state[k] = valid(text)
			}
			m := build(t, o)
			wantValue(t, m, card1Link, c.want, "at the start")
			applied(t, m, back("sw1"), hostOff, hostOn)
			wantValue(t, m, card1Link, c.whole, "whole")
		})
	}
	t.Run("a capture's machine with the switch out and the link as it was with it in, which is started and not refused",
		func(t *testing.T) {
			o := busOpts(t)
			o.hw.Statechart["sw1"] = o.hw.Statechart["card1"] // with no guard, for which a settled machine has it off
			delete(o.state, hostBoot)
			o.state[statekey.Region("sw1", statekey.LinkWidth)], o.state[card1Link] = valid("0"), valid("16")
			state, _, err := machine.Start(machine.Config{SKU: "bus", Hardware: o.hw, State: o.state, Hosts: o.hosts,
				PCI: o.pci}, "host")
			if err != nil {
				t.Fatal(err)
			}
			o.state = state
			wantTexts(t, build(t, o), "started", map[statekey.Key]string{card1Link: "0", card1Set: "16"})
		})
	t.Run("a link seen in fewer lanes for its own seat is set at them", func(t *testing.T) {
		o := busOpts(t)
		o.state[statekey.Faulted("card1", statekey.FaultMisseat)], o.state[card1Link] = valid(""), valid("8")
		wantValue(t, build(t, o), card1Set, "8", "at the start")
	})
	t.Run("a port that sits badly, and the link as it is seen for it", func(t *testing.T) {
		o := busOpts(t)
		o.state[statekey.Faulted("port1", statekey.FaultMisseat)], o.state[card2Link] = valid(""), valid("4")
		m := build(t, o)
		wantValue(t, m, card2Link, "4", "at the start")
		applied(t, m, cmd(operator, machine.Reseat{Component: "port1"}))
		wantValue(t, m, card2Link, "16", "the port seated")
	})
}

// A snapshot may come from a level with another layout, or none: its links are shown as this machine's layout has them.
func TestPCIBridgeRestore(t *testing.T) {
	bare := busOpts(t)
	bare.pci = nil
	for _, c := range []struct {
		name     string
		from, to rigOpts
		want     map[string]string
	}{
		{"to a layout from none", bare, busOpts(t), map[string]string{"sw1": "0", "sw2": "0", "card1": "0", "drive1": "0",
			"port2": "0", "sw3": "0", "port3": "0", "card3": "0"}},
		{"to none from a layout", busOpts(t), bare, map[string]string{"sw1": "0", "card2": "16", "sw3": "16"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			from, to := build(t, c.from), build(t, c.to)
			applied(t, from, out("sw1"))
			mustRestore(t, to, saved(t, from))
			wantTexts(t, to, "restored", busWidths(c.want))
		})
	}
	t.Run("a width that no layout could give is refused", func(t *testing.T) {
		m := build(t, busOpts(t))
		applied(t, m, linkAt("card1", 4))
		for _, text := range []string{"8", "-1", "none"} {
			bad := regexp.MustCompile(`("card1\.link-width":\{"text":)"4"`).ReplaceAll(saved(t, m), []byte(`$1"`+text+`"`))
			if err := m.Restore(bytes.NewReader(bad)); err == nil {
				t.Errorf("a restore took a link shown at %q that is set at 4", text)
			}
		}
	})
}

// What a computer finds as it starts is the machine's own rule, by function.
func TestPCIGone(t *testing.T) {
	const behindSw2 = "44:00.0 45:00.0 46:00.0"
	for _, c := range []struct {
		name string
		acts []machine.Command
		want string
	}{
		{"whole", nil, ""},
		{"a switch out", []machine.Command{out("sw1")},
			"41:00.0 42:00.0 42:01.0 42:02.0 42:03.0 43:00.0 " + behindSw2 + " 47:00.0 48:00.0 49:00.0 4a:00.0 4b:00.0 4c:00.0"},
		{"the inner switch out", []machine.Command{out("sw2")}, behindSw2},
		{"the first function of a device out, and so the device", []machine.Command{out("card2")}, "51:00.0 51:00.1"},
		{"another function of it out", []machine.Command{out("sound1")}, "51:00.1"},
		{"the ways of a card, one of them cut", []machine.Command{out("port4")}, "60:01.0 61:00.0"},
		{"fewer lanes", []machine.Command{linkAt("sw1", 1)}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, busOpts(t))
			applied(t, m, c.acts...)
			var got []string
			for a := range m.Gone(busTree(t, slices.DeleteFunc(slices.Clone(busLines), func(l string) bool {
				return strings.Contains(l, "?")
			})...)) {
				got = append(got, strings.TrimPrefix(a.String(), "0000:"))
			}
			slices.Sort(got)
			if s := strings.Join(got, " "); s != c.want {
				t.Errorf("gone are %s, want %s", s, c.want)
			}
		})
	}
	t.Run("a device behind the first function of another, which is out, is gone with it", func(t *testing.T) {
		m := build(t, busOpts(t))
		applied(t, m, out("port1"))
		gone := m.Gone(busTree(t, "50:01.0 root 060400 port1", "50:01.1 root 060400", "51:00.0 50:01.1 030200"))
		if len(gone) != 3 {
			t.Errorf("gone are %v, want all three", gone)
		}
	})
}

// oneCard names card1 alone.
type oneCard struct{ *machinetest.Backend }

func (oneCard) Parts() []string { return []string{"card1"} }

type behindBackend struct{ *machinetest.Backend }

func (behindBackend) Parts() []string { return []string{"card1", "nic1", "drive1"} }

// A guest's device of a part goes and comes back with the switch that the part is behind.
func TestPCIBridgeBackend(t *testing.T) {
	rig := func(t *testing.T) (*machine.Core, *machinetest.Backend) {
		t.Helper()
		o := busOpts(t)
		o.clk = clock.NewDriven(epoch)
		m, b := build(t, o), machinetest.NewBackend()
		attachTo(t, m, "host", behindBackend{b})
		return m, b
	}
	part := func(op backend.Op, parts string) backend.Order {
		return backend.Order{Op: op, Start: 1, Attached: backend.Attached{Parts: parts}}
	}
	const all = `{"card1":0,"drive1":0,"nic1":0}`
	t.Run("a switch taken out, and put back", func(t *testing.T) {
		m, b := rig(t)
		applied(t, m, out("sw1"))
		b.Orders(t, 2) // or the next would be given in its place
		applied(t, m, back("sw1"))
		wantOrders(t, b, part(backend.Start, all), part(backend.Part, `{"nic1":0}`),
			part(backend.Part, `{"card1":1,"drive1":1,"nic1":0}`))
	})
	t.Run("a reseat of the switch, which is one act", func(t *testing.T) {
		m, b := rig(t)
		applied(t, m, cmd(operator, machine.Reseat{Component: "sw2"}))
		wantOrders(t, b, part(backend.Start, all), part(backend.Part, `{"card1":0,"drive1":1,"nic1":0}`))
	})
}

// Power takes the links with it for as long as the computer has its bus: from the end of its power-on to that of its power-off,
// a host reset included.
func TestPCIBridgeTransition(t *testing.T) {
	rig := func(t *testing.T, delays map[string]machine.Delays) (*machine.Core, *clock.Driven, *machinetest.Backend, rigOpts) {
		t.Helper()
		o := busOpts(t)
		o.delays = delays
		m, clk := driven(t, o)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", behindBackend{b})
		return m, clk, b, o
	}
	start := func(n uint64, parts string) backend.Order {
		return backend.Order{Op: backend.Start, Start: n, Attached: backend.Attached{Parts: parts}}
	}
	lost := busWidths(map[string]string{"sw2": "0", "card1": "0", "drive1": "0", "port2": "0", "sw3": "0", "port3": "0",
		"card3": "0"})
	whole := busWidths(nil)
	const all, one = `{"card1":0,"drive1":0,"nic1":0}`, `{"nic1":0}`
	t.Run("a switch without power", func(t *testing.T) {
		m, clk, b, o := rig(t, slow)
		applied(t, m, condition("sw1", statekey.HealthCritical))
		for _, c := range []struct {
			name   string
			act    machine.Command
			takes  time.Duration
			during map[statekey.Key]string
			after  map[statekey.Key]string
		}{
			{"a power-off with the switch on", hostOff, slow["host"].Off, whole, whole},
			{"a power-on", hostOn, slow["host"].On, whole, lost},
			{"a host reset", hostCycle(bmc, machine.HostReset), slow["host"].Resets[machine.HostReset], lost, lost},
			{"a DC cycle, in which the computer is off", hostCycle(bmc, machine.DCCycle),
				slow["host"].Resets[machine.DCCycle], whole, lost},
			{"an AC cycle", hostCycle(operator, machine.ACCycle), slow["host"].Resets[machine.ACCycle], whole, lost},
			{"a power-off", hostOff, slow["host"].Off, lost, whole},
		} {
			applied(t, m, c.act)
			wantTexts(t, m, "in "+c.name, c.during)
			restoresInto(t, m, o, "in "+c.name)
			clk.Advance(c.takes)
			wantTexts(t, m, "after "+c.name, c.after)
			restoresInto(t, m, o, "after "+c.name)
		}
		reset := start(2, one)
		reset.Op, reset.Resets = backend.Reset, 1
		wantOrders(t, b, start(1, all), anOrder(backend.Kill, 1), start(2, one), reset,
			resetOrder(backend.Kill, 2, 1), start(3, one), anOrder(backend.Kill, 3), start(4, one), anOrder(backend.Kill, 4))
	})
	t.Run("a whole machine shows its links as they are throughout", func(t *testing.T) {
		m, clk, _, _ := rig(t, slow)
		seq := m.View().Seq()
		for _, act := range []machine.Command{hostOff, hostOn, hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle),
			hostCycle(operator, machine.ACCycle)} {
			applied(t, m, act)
			clk.Advance(time.Minute)
		}
		for _, b := range since(t, m, seq) {
			for _, e := range b.Events {
				if e.Key.Name() == statekey.LinkWidth {
					t.Errorf("%s shows %q", e.Key, e.Value.Text)
				}
			}
		}
	})
	t.Run("a power-on that ends a restart asked of the guest", func(t *testing.T) {
		m, _, b, o := rig(t, nil)
		applied(t, m, condition("sw1", statekey.HealthCritical), restart, turnedOff(1))
		wantTexts(t, m, "restarted", lost)
		restoresInto(t, m, o, "restarted")
		wantOrders(t, b, start(1, all), anOrder(backend.Press, 1), anOrder(backend.Kill, 1), start(2, one))
	})
}

// A card in the layouts of two computers has its link by either, and is a device of the one's guest by that one's way alone.
func TestPCIBridgeOfTwoComputers(t *testing.T) {
	hw := twinHardware()
	hw.Components = map[string]platform.Component{"port1": {Kind: "port"}, "port2": {Kind: "port"}, "card1": {Kind: "card"}}
	hw.Links = map[string]platform.Link{"card1": {Width: 16}}
	hw.Statechart["host"] = busHardware().Statechart["host"]
	o := rigOpts{hw: hw, hosts: none(machine.OSHonours), state: map[statekey.Key]machine.Value{nodePower: valid(statekey.Main),
		hostPower: valid(statekey.PowerOn), hostBoot: valid(complete), armPower: valid(statekey.PowerOn)}}
	ofHost := []string{"40:01.0 root 060400 port1", "41:00.0 40:01.0 030200 card1"}
	ofArm := []string{"00:01.0 root 060400 port2", "01:00.0 00:01.0 030200 card1"}
	for _, c := range []struct {
		name      string
		arm, host []string
		act       machine.Command
		link      string
		parts     string // that the host's guest is told of then, "" for no word
	}{
		{"the guest's way cut", ofArm, ofHost, out("port1"), "16", `{}`},
		{"the other's", ofArm, ofHost, out("port2"), "16", ""},
		{"the guest's, where none can cut the other's", []string{"00:01.0 root 060400", ofArm[1]}, ofHost, out("port1"),
			"16", `{}`},
		{"the guest's, where the other has none", ofArm[:1], ofHost, out("port1"), "0", `{}`},
		{"the guest's port out and in again in one act", ofArm, ofHost, cmd(operator, machine.Reseat{Component: "port1"}), "16",
			`{"card1":1}`},
		{"the other's, where the layout of the guest's computer says of none", ofArm, ofHost[:1], out("port2"), "0", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := o
			o.pci = []*machine.PCITree{machine.NewPCITree("arm", functions(t, c.arm...)), busTree(t, c.host...)}
			m, b := build(t, o), machinetest.NewBackend()
			attachTo(t, m, "host", oneCard{b})
			applied(t, m, c.act)
			wantValue(t, m, card1Link, c.link, "after the act")
			applied(t, m, nmi)
			parts := func(op backend.Op, parts string) backend.Order {
				return backend.Order{Op: op, Start: 1, Attached: backend.Attached{Parts: parts}}
			}
			want := []backend.Order{parts(backend.Start, `{"card1":0}`)}
			if c.parts != "" {
				want = append(want, parts(backend.Part, c.parts))
			}
			wantOrders(t, b, append(want, anOrder(backend.NMI, 1))...)
		})
	}
}

// A card has its link by the best of its ways, whatever their order: by one on which no bridge is a part nothing cuts it.
func TestPCIBridgeWays(t *testing.T) {
	const free, freeEnd = "30:01.0 root 060400", "31:00.0 30:01.0 030200 card1"
	const late, lateEnd = "70:01.0 root 060400", "71:00.0 70:01.0 030200 card1"
	const port, portEnd = "50:01.0 root 060400 port1", "51:00.0 50:01.0 030200 card1"
	narrow := cmd(operator, machine.Misseat{Component: "port1"})
	for _, c := range []struct {
		name  string
		act   machine.Command
		lines []string
		want  string
	}{
		{"one way, cut", out("port1"), []string{port, portEnd}, "0"},
		{"and one before it that nothing cuts", out("port1"), []string{free, freeEnd, port, portEnd}, "16"},
		{"and one after it that nothing cuts", out("port1"), []string{port, portEnd, late, lateEnd}, "16"},
		{"one way, by a port in fewer lanes", narrow, []string{port, portEnd}, "4"},
		{"and a wider one after it", narrow, []string{port, portEnd, late + " port4", lateEnd}, "16"},
		{"one way, by a port that is one of two of its part", narrow, []string{port, portEnd, "50:02.0 root 060400 port1"}, "16"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := busOpts(t)
			o.pci = []*machine.PCITree{busTree(t, c.lines...)}
			m := build(t, o)
			applied(t, m, c.act)
			wantValue(t, m, card1Link, c.want, "after the act")
		})
	}
}

// BenchmarkPCILayout is an act on one link of a machine of over a thousand, with no PCI layout, with one that names the cards
// alone, and with one that names the switches that they are behind too.
func BenchmarkPCILayout(b *testing.B) {
	const switches, ports = 32, 32
	hw := busHardware()
	var plain, named []string
	for s := range switches {
		sw := fmt.Sprintf("switch%d", s)
		hw.Components[sw], hw.Links[sw] = platform.Component{Kind: "switch"}, platform.Link{Width: 16}
		at := func(bus, device int) string { return fmt.Sprintf("%04x:%02x:%02x.0", s/4, s%4*40+bus, device) }
		plain = append(plain, at(0, 1)+" root 060400", at(1, 0)+" "+at(0, 1)+" 060400")
		named = append(named, at(0, 1)+" root 060400", at(1, 0)+" "+at(0, 1)+" 060400 "+sw)
		for p := range ports {
			card := fmt.Sprintf("card%d-%d", s, p)
			hw.Components[card], hw.Links[card] = platform.Component{Kind: "card"}, platform.Link{Width: 16}
			port, end := at(2, p)+" "+at(1, 0)+" 060400", at(3+p, 0)+" "+at(2, p)+" 030200 "+card
			plain, named = append(plain, port, end), append(named, port+" "+sw, end)
		}
	}
	for _, c := range []struct {
		name  string
		lines []string
	}{{"none", nil}, {"cards", plain}, {"switches", named}} {
		b.Run(c.name, func(b *testing.B) {
			o := busOpts(b)
			o.hw, o.pci = hw, []*machine.PCITree{busTree(b, c.lines...)}
			m := build(b, o)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				applied(b, m, linkAt("card3-7", 4+i%2*4))
			}
		})
	}
}
