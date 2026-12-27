// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine/vm"
)

// The program of a slot is told the numbers that the machine shows of the slot's part, in one notation, as they are at that time.
func TestPartIdentityOfSlot(t *testing.T) {
	const (
		file    = "machines/integrity.yaml"
		set     = "platforms/integrity/controllers/bmc/L1.yaml"
		replace = "/admin/v1/machine/replace"
		address = `MACAddress: "02:00:5E:00:20:01", LinkStatus`
	)
	// one leaves the card one port with a GUID, as it has one with a MAC address.
	one := machines.Replace(set, "    source: \"q:nic1.guid.2\"}", "    source: \"q:accel1.guid.2\"}")
	first := vm.PartIdentity{Serial: "SYN-NIC-0001", PartNumber: "NIC-100", MAC: "02:00:5e:00:20:01",
		GUID: "02:00:5e:03:00:00:20:01", NodeGUID: "02:00:5e:03:00:00:20:00"}
	read := func(t *testing.T, changes ...machines.Change) (*replay, func(string) vm.PartIdentity) {
		t.Helper()
		cfg := modelledCfg(t, machines.CraftedNamed(t, "integrity", changes...), "b1")
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
		fs := hostsFaked(t)
		r := modelServed(t, cfg)
		return r, fs.opened()[0].cfg.PartIdentity
	}
	want := func(t *testing.T, what string, got, want vm.PartIdentity) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %+v, want %+v", what, got, want)
		}
	}
	t.Run("T-HOST-119", func(t *testing.T) {
		r, now := read(t, one)
		want(t, "as it starts", now("nic1"), first)
		want(t, "a part with other numbers", now("accel1"), vm.PartIdentity{Serial: "SYN-ACC-0001", PartNumber: "ACC-100",
			GUID: "02:00:5e:03:00:00:20:02"})
		want(t, "a part with none", now("chassis"), vm.PartIdentity{})
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
		hostSettled(t, r)
		snap := snapshotOf(t, r.n)
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0002","identity":`+
			`{"part-number":" NIC-200  ","mac.P1":"02:00:5E:00:30:0A","guid.P1":"02005E030000300A","guid":"02005E0300003009"}}`)
		want(t, "replaced", now("nic1"), vm.PartIdentity{Serial: "SYN-NIC-0002", PartNumber: "NIC-200",
			MAC: "02:00:5e:00:30:0a", GUID: "02:00:5e:03:00:00:30:0a", NodeGUID: "02:00:5e:03:00:00:30:09"})
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		want(t, "after a restore", now("nic1"), first)
		const held = `"q:nic1.part-number"`
		at := strings.Index(snap, held)
		if at < 0 {
			t.Fatal("the snapshot does not hold the part number")
		}
		unread := snap[:at] + strings.Replace(snap[at:], `"valid"`, `"not-sampled"`, 1)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", unread)
		left := first
		left.PartNumber = ""
		want(t, "with a part number that cannot be read", now("nic1"), left)
		padded := snap[:at] + strings.Replace(snap[at:], "NIC-100", "NIC-100  ", 1)
		padded = strings.ReplaceAll(padded, "SYN-NIC-0001", "SYN-NIC-0001 ")
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", padded)
		want(t, "with numbers that a snapshot has padded", now("nic1"), first)
	})
	t.Run("of several ports the first one's are told", func(t *testing.T) {
		_, now := read(t)
		want(t, "the GUID of the port that the MAC address is of", now("nic1"), first)
		second := first
		second.GUID = "02:00:5e:03:00:00:20:02"
		_, now = read(t, machines.Replace(set, `"q:nic1.guid.P1"`, `"q:nic1.guid.10"`))
		want(t, "ports 2 and 10 with a GUID, and none that the MAC address is of", now("nic1"), second)
		_, now = read(t, machines.Replace(set, `P1#/MACAddress", source: "q:nic1.mac.P1"`,
			`P1#/MACAddress", source: "q:nic1.mac.2"`))
		want(t, "ports 2 and P1 with both", now("nic1"), second)
	})
	t.Run("a number that is no address is left out", func(t *testing.T) {
		permanent := `PermanentMACAddress: "02:00:5E:00:20:01"`
		for _, text := range []string{"N/A", "00:00:00:00:00:00", "03:00:5E:00:20:01"} {
			none := first
			none.MAC = ""
			_, now := read(t, one, machines.Replace(file, address, `MACAddress: "`+text+`", LinkStatus`),
				machines.Replace(file, permanent, `PermanentMACAddress: "`+text+`"`))
			want(t, text, now("nic1"), none)
		}
	})
	t.Run("a number in another notation, and one that is padded, are told as any", func(t *testing.T) {
		_, now := read(t, one, machines.Replace(file, address, `MACAddress: "eth0 02-00-5e-00-20-01", LinkStatus`),
			machines.Replace(file, `"02005e0300002001"`, `"0x0200:5E03:0000:2001"`),
			machines.Replace(file, "SerialNumber: SYN-NIC-0001", `SerialNumber: "SYN-NIC-0001  "`),
			machines.Replace(file, "PartNumber: NIC-100", `PartNumber: "  NIC-100 "`))
		want(t, "the card", now("nic1"), first)
	})
	t.Run("the numbers of a part are those of its own name, whatever carries it", func(t *testing.T) {
		_, now := read(t, one, machines.Replace("platforms/integrity/hardware.yaml", "  nic1: {kind: nic, firmware: [fw]}",
			"  tray1: {kind: tray}\n  nic1: {kind: nic, firmware: [fw], board: tray1}"))
		want(t, "the part", now("nic1"), first)
		want(t, "the one that carries it", now("tray1"), vm.PartIdentity{})
	})
}

// A number that another level shows is told once the node is at that level, and one that it does not show is not.
func TestPartIdentityAcrossLevels(t *testing.T) {
	changes := []machines.Change{machines.Replace("platforms/levels/hardware.yaml", "firmware: [image]}",
		"firmware: [image]}\n  card1: {kind: card}")}
	changes = append(changes, listing(0, nic{"a", `, MACAddress: "02:00:5E:00:10:01"`})...)
	row := "source: host.power}\n  - {at: \"" + nicsAt + "/a#/Name\", source: \"q:card1.serial\"}"
	changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/L1.yaml", "source: host.power}", row),
		machines.Replace("platforms/levels/controllers/bmc/L2.yaml", "source: host.power}",
			row+"\n  - {at: \""+nicsAt+"/a#/MACAddress\", source: \"q:card1.mac.a\"}"))
	fs := hostsFaked(t)
	cfg := levelRig(t, "levels", changes...)
	cfg.Host = hostCfg(t).Host
	r := modelServed(t, cfg)
	for _, c := range []struct{ to, mac string }{{"", ""}, {"b2", "02:00:5e:00:10:01"}, {"b1", ""}} {
		if c.to != "" {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+c.to+`"}`)
		}
		if got := fs.opened()[0].cfg.PartIdentity("card1"); got != (vm.PartIdentity{Serial: "Interface", MAC: c.mac}) {
			t.Errorf("at %q: %+v, want the address %q", c.to, got, c.mac)
		}
	}
}
