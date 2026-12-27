// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

// stated is a node of cfg, and what its guest is told.
func stated(t *testing.T, cfg rig) (*replay, func() (vm.State, <-chan struct{})) {
	t.Helper()
	cfg.Host.StatePort = true
	fs := hostsFaked(t)
	r := modelServed(t, cfg)
	return r, fs.opened()[0].cfg.State
}

func TestHostState(t *testing.T) {
	changes := func(t *testing.T, more <-chan struct{}) {
		t.Helper()
		select {
		case <-more:
		case <-time.After(failsafe):
			t.Fatal("no change was told")
		}
	}
	t.Run("a guest has the port only where the settings give it", func(t *testing.T) {
		if openedWith(t, hostCfg(t)).State != nil {
			t.Error("a guest that is given no port has the state")
		}
	})
	t.Run("T-HOST-089", func(t *testing.T) {
		cfg := levelRig(t, "counted")
		cfg.Host = hostCfg(t).Host
		r, state := stated(t, cfg)
		n := r.n
		told, more := state()
		is := told.All
		serial, held := n.Machine().View().Value(statekey.Serial("card1"))
		if !held || is["q:card1.serial"] != serial.Text || is["host.power"] != "on" || is["q:card1.temp0"] == "" {
			t.Fatalf("the guest is told %v", is)
		}
		if len(told.Unreadable) != 0 {
			t.Errorf("of a machine that is all on the guest is told %v as unreadable", told.Unreadable)
		}
		if _, faulty := is["f:card1.absent"]; faulty {
			t.Error("a part that is there is told as absent")
		}
		n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: statekey.FaultAbsent}})
		changes(t, more)
		told, _ = state()
		is = told.All
		if _, faulty := is["f:card1.absent"]; !faulty || is["q:card1.serial"] != serial.Text {
			t.Errorf("of a card that is out the guest is told the fault %v and the serial %q, want %q", faulty,
				is["q:card1.serial"], serial.Text)
		}
		if temp, read := is["q:card1.temp0"]; read {
			t.Errorf("the temperature of a card that is out is told as %q", temp)
		}
		if want := cardSignals("absent"); !maps.Equal(told.Unreadable, want) {
			t.Errorf("the guest is told %v as unreadable, want %v", told.Unreadable, want)
		}
	})
	t.Run("a move to another level tells of the change, and the state is the new machine's", func(t *testing.T) {
		r, state := stated(t, hostCfg(t))
		n := r.n
		_, more := state()
		was := n.modelNow()
		adminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if n.modelNow() == was {
			t.Fatal("the node kept its machine")
		}
		changes(t, more)
		if _, more = n.hostStateOf(was); more == nil {
			t.Fatal("a reading that the move overtook has no change to wait for")
		}
		n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Feed{Feed: "feed-a"}})
		changes(t, more)
		if is, _ := state(); is.All["host.power"] != "off" {
			t.Errorf("after the loss of AC the guest is told host.power %q", is.All["host.power"])
		}
	})
}

// cardSignals is why for each signal of the counted machine's card, and for these.
func cardSignals(why string, more ...string) map[string]string {
	out := map[string]string{}
	for _, name := range append(more, "temp0", "errors0", "retrains0", "lifetime0") {
		out["q:card1."+name] = why
	}
	return out
}

func TestHostUnreadable(t *testing.T) {
	// What a test put on a signal is in no word: what follows from it is told as it is where the same value came from outside.
	t.Run("T-HOST-111", func(t *testing.T) {
		const temp = "  card1.temp0: {from: \"noise(40.0, 1.0)\", kind: temperature}\n"
		past := map[string]string{"q:card1.total0": "not-sampled"}
		for name, c := range map[string]struct {
			act  machine.Act
			want map[string]string
		}{
			"a value from outside, too great for a sum": {machine.SetInput{Quantity: "card1.load0", Text: "999999999"}, past},
			"a hold, too great for a sum":               {machine.SetSignal{Quantity: "card1.load0", Text: "999999999"}, past},
			"an offset, too great for a sum":            {machine.Offset{Quantity: "card1.load0", By: "999999700"}, past},
			"a hold":                                    {machine.SetSignal{Quantity: "card1.load0", Text: "300"}, nil},
			"a freeze":                                  {machine.Freeze{Quantity: "card1.load0"}, nil},
		} {
			cfg := levelRig(t, "counted", machines.Replace("platforms/counted/hardware.yaml", temp, temp+
				"  card1.load0: {from: \"250.0\", input: true}\n  card1.total0: {from: \"sum(card1.load0, 50)\"}\n"))
			cfg.Host = hostCfg(t).Host
			r, state := stated(t, cfg)
			do := func(a machine.Act) {
				t.Helper()
				if got := r.n.Machine().Do(machine.Command{From: byOperator(), Act: a}); got.Outcome != machine.Applied {
					t.Fatalf("%s: %+v", name, got)
				}
				r.clk.Advance(time.Second)
			}
			do(c.act)
			if is, _ := state(); !maps.Equal(is.Unreadable, c.want) || is.All["q:card1.load0"] == "" {
				t.Errorf("%s: the guest is told %v as unreadable, want %v, and the load %q", name, is.Unreadable, c.want,
					is.All["q:card1.load0"])
			}
			for _, k := range []statekey.Key{statekey.Held("card1.load0"), statekey.Biased("card1.load0")} {
				is, _ := state()
				if _, told := is.All[k.String()]; told {
					t.Errorf("%s: the guest is told %s", name, k)
				}
			}
			do(machine.Fault{Target: "card1", Name: statekey.FaultAbsent})
			if is, _ := state(); !maps.Equal(is.Unreadable, cardSignals("absent", "load0", "total0")) {
				t.Errorf("%s, and the card out: the guest is told %v as unreadable", name, is.Unreadable)
			}
		}
	})
	t.Run("an image that its part's own reader found bad is told as failed", func(t *testing.T) {
		r, state := stated(t, hostCfg(t))
		found := machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
			Act: machine.Found{Component: "bmc", Firmware: "image"}}
		if got := r.n.Machine().Do(found); got.Outcome != machine.Applied {
			t.Fatalf("%+v", got)
		}
		if is, _ := state(); !maps.Equal(is.Unreadable, map[string]string{"bmc.image.active": "failed"}) {
			t.Errorf("the guest is told %v as unreadable", is.Unreadable)
		}
	})
}

// pciOf is a PCI layout of a port at 0000:40:01.0 and, behind it, a function of each part at its number, for the firmware given.
func pciOf(firmware string, parts ...string) string {
	const unsaid = "unsaid: [subsystem, revision, numa, link, maxLink]}\n"
	head, functions, _ := strings.Cut(countedPCI, "functions:\n")
	port, _, _ := strings.Cut(functions, "  - {address: \"0000:41")
	out := head + firmware + "functions:\n" + port
	for i, part := range slices.Backward(parts) {
		out += fmt.Sprintf("  - {address: \"0000:41:00.%d\", parent: \"0000:40:01.0\", id: \"bbbb:0002\", class: \"030200\", ", i)
		if part != "" {
			out += "part: " + part + ", "
		}
		out += unsaid
	}
	return out
}

// The addresses are told though the guest is not shown the layout.
func TestHostFacts(t *testing.T) {
	type texts = map[string]string
	t.Run("T-HOST-112", func(t *testing.T) {
		cfg := levelRig(t, "counted", machines.Replace("platforms/counted/hardware.yaml", "  chassis: {kind: chassis}\n",
			"  chassis: {kind: chassis}\n  chip1: {kind: chip, board: card1}\n"),
			machines.Write("platforms/counted/pci/host/invented.yaml", strings.Replace(
				pciOf("", "", "card1", "chassis", "chip1", "card1"), `{address: "0000:40:01.0", `,
				`{address: "0000:40:01.0", part: card1, `, 1))) // the bridge, whose address is lower
		cfg.Host = hostCfg(t).Host
		_, state := stated(t, cfg)
		want := texts{"card1.pci-address": "0000:41:00.1", "chassis.pci-address": "0000:41:00.2",
			"chip1.pci-address": "0000:41:00.3"}
		if is, _ := state(); !maps.Equal(is.Facts, want) {
			t.Errorf("the guest is told %v, want %v", is.Facts, want)
		}
		cfg.Host.Slots = vm.Slots{1: {Socket: "card.sock", Part: "card1"}}
		_, state = stated(t, cfg)
		if is, _ := state(); !maps.Equal(is.Facts, texts{"chassis.pci-address": "0000:41:00.2"}) {
			t.Errorf("with the card in a slot the guest is told %v", is.Facts)
		}
	})
	t.Run("they are those of the bundle that the node moves to, and none where it has no layout", func(t *testing.T) {
		at := func(bundle string) string { return "firmware: {bmc.image: IMG-ALPHA-STD-L" + bundle + ".bin}\n" }
		cfg := levelRig(t, "levels", machines.Write("platforms/levels/pci/host/one.yaml", pciOf(at("1"), "bmc")),
			machines.Write("platforms/levels/pci/host/two.yaml", pciOf(at("2"), "", "bmc")))
		cfg.Host = hostCfg(t).Host
		r, state := stated(t, cfg)
		for i, want := range []texts{{"bmc.pci-address": "0000:41:00.0"}, {"bmc.pci-address": "0000:41:00.1"}, {}} {
			if i > 0 {
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", fmt.Sprintf(`{"bundle":"b%d"}`, i+1))
			}
			if is, _ := state(); !maps.Equal(is.Facts, want) {
				t.Errorf("at b%d the guest is told %v, want %v", i+1, is.Facts, want)
			}
		}
	})
}

// What a guest is told of is the machine as it stands, and nothing that may be a password or an address, or a test's own doing.
func TestGuestReads(t *testing.T) {
	told := []statekey.Key{statekey.Quantity("card1.temp0"), statekey.Serial("card1"), statekey.UnitPower,
		statekey.Region("host", statekey.PowerRegion), statekey.Region("card1", statekey.HealthRegion),
		statekey.Region("card1", statekey.LinkWidth), statekey.Slot("bios", "fw", statekey.Active),
		statekey.Faulted("card1", statekey.FaultAbsent), statekey.Faulted("card1", statekey.FaultMisseat),
		statekey.Faulted("card1", statekey.FaultDark), statekey.Faulted("card1", statekey.FaultFallback)}
	kept := []statekey.Key{statekey.Quantity("/redfish/v1/Systems/1/Bios#/Attributes/AdminPassword"),
		statekey.Setting("host", "AdminPassword"), statekey.Staged("host", "AdminPassword"), statekey.Attached("host", "cd1"),
		statekey.Unplugged("host", "1"), statekey.Input("shelf.output"), statekey.Region("host", statekey.BootTarget),
		statekey.Region("host", statekey.ApplyFailed), statekey.Region("host", statekey.BootProgress),
		statekey.Region("card1", statekey.LinkSet), statekey.Slot("bios", "fw", statekey.Pending), statekey.Held("card1.temp0"),
		statekey.Biased("card1.temp0"), statekey.Faulted("host", statekey.FaultPostHang)}
	for i, k := range slices.Concat(told, kept) {
		if k.Class() == 0 {
			t.Errorf("%s is no key", k)
		}
		if got, want := guestReads(k), i < len(told); got != want {
			t.Errorf("%s is told = %v, want %v", k, got, want)
		}
	}
}
