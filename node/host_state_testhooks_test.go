// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
)

func TestHostState(t *testing.T) {
	stated := func(t *testing.T, cfg rig) (*Node, func() (map[string]string, <-chan struct{})) {
		t.Helper()
		cfg.Host.StatePort = true
		fs := hostsFaked(t)
		r := modelServed(t, cfg)
		return r.n, fs.opened()[0].cfg.State
	}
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
		n, state := stated(t, cfg)
		is, more := state()
		serial, held := n.Machine().View().Value(machine.Serial("card1"))
		if !held || is["q:card1.serial"] != serial.Text || is["host.power"] != "on" || is["q:card1.temp0"] == "" {
			t.Fatalf("the guest is told %v", is)
		}
		if _, faulty := is["f:card1.absent"]; faulty {
			t.Error("a part that is there is told as absent")
		}
		n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: machine.FaultAbsent}})
		changes(t, more)
		is, _ = state()
		if _, faulty := is["f:card1.absent"]; !faulty || is["q:card1.serial"] != serial.Text {
			t.Errorf("of a card that is out the guest is told the fault %v and the serial %q, want %q", faulty,
				is["q:card1.serial"], serial.Text)
		}
		if temp, read := is["q:card1.temp0"]; read {
			t.Errorf("the temperature of a card that is out is told as %q", temp)
		}
	})
	t.Run("a move to another level tells of the change, and the state is the new machine's", func(t *testing.T) {
		n, state := stated(t, hostCfg(t))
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
		if is, _ := state(); is["host.power"] != "off" {
			t.Errorf("after the loss of AC the guest is told host.power %q", is["host.power"])
		}
	})
}

// What a guest is told of is the machine as it stands, and nothing that may be a password or an address, or a test's own doing.
func TestGuestReads(t *testing.T) {
	told := []machine.Key{machine.Quantity("card1.temp0"), machine.Serial("card1"), machine.UnitPower,
		machine.Region("host", machine.PowerRegion), machine.Region("card1", machine.HealthRegion),
		machine.Region("card1", machine.LinkWidth), machine.Slot("bios", "fw", machine.Active),
		machine.Faulted("card1", machine.FaultAbsent), machine.Faulted("card1", machine.FaultMisseat),
		machine.Faulted("card1", machine.FaultDark), machine.Faulted("card1", machine.FaultFallback)}
	kept := []machine.Key{machine.Quantity("/redfish/v1/Systems/1/Bios#/Attributes/AdminPassword"),
		machine.Setting("host", "AdminPassword"), machine.Staged("host", "AdminPassword"), machine.Attached("host", "cd1"),
		machine.Unplugged("host", "1"), machine.Input("shelf.output"), machine.Region("host", machine.BootTarget),
		machine.Region("host", machine.ApplyFailed), machine.Region("host", machine.BootProgress),
		machine.Region("card1", machine.LinkSet), machine.Slot("bios", "fw", machine.Pending), machine.Held("card1.temp0"),
		machine.Biased("card1.temp0"), machine.Faulted("host", machine.FaultPostHang)}
	for i, k := range slices.Concat(told, kept) {
		if k.Class() == 0 {
			t.Errorf("%s is no key", k)
		}
		if got, want := guestReads(k), i < len(told); got != want {
			t.Errorf("%s is told = %v, want %v", k, got, want)
		}
	}
}
