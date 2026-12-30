// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	outBMC  = cmd(operator, machine.Fault{Target: "bmc0", Name: statekey.FaultAbsent})
	backBMC = cmd(operator, machine.Reseat{Component: "bmc0"})
	swapBMC = cmd(operator, machine.Replace{Component: "bmc0", Serial: "BMC-2",
		Places: map[statekey.Key]string{statekey.Quantity(bmcMAC): "02:5A:5A:00:00:01"}})
	bmcHolds = statekey.Serial("bmc0")
)

// A part that is a controller is a board with a processor, power and flash of its own, and the machine knows it as one.
func TestControllerPart(t *testing.T) {
	rig := func(t *testing.T) *machine.Core {
		return build(t, rigOpts{hw: fwHardware(), state: fwState(), seed: 7, hosts: map[string]machine.Host{"host": {
			OS: machine.OSHonours, SettingsPart: "bmc0", SettingsFirmware: "image", KeepSettings: true}}})
	}
	reach := func(t *testing.T, m *machine.Core, want machine.Result) {
		t.Helper()
		if r := m.Do(cmd(bmc, machine.Power{Computer: "host", Op: machine.Off})); r != want {
			t.Errorf("a power-off by the controller is %+v, want %+v", r, want)
		}
	}
	t.Run("one that is out reaches nothing, and the computer runs on", func(t *testing.T) {
		m := rig(t)
		mustDo(t, m, outBMC, machine.Applied)
		reach(t, m, machine.Result{Outcome: machine.Refused, Constraint: statekey.FaultAbsent})
		if v := read(m.View(), hostPower); v[hostPower] != valid(statekey.PowerOn) {
			t.Errorf("the computer's power is %+v", v)
		}
		mustDo(t, m, cmd(operator, machine.Fault{Target: "cpld1", Name: statekey.FaultAbsent}), machine.Applied)
		mustDo(t, m, backBMC, machine.Applied)
		reach(t, m, machine.Result{Outcome: machine.Applied})
	})
	t.Run("another part that is out takes no controller's reach", func(t *testing.T) {
		m := rig(t)
		mustDo(t, m, cmd(operator, machine.Fault{Target: "cpld1", Name: statekey.FaultAbsent}), machine.Applied)
		reach(t, m, machine.Result{Outcome: machine.Applied})
	})
	for _, c := range []struct {
		name string
		act  machine.Command
		cut  bool
	}{{"its removal", outBMC, true}, {"its reseat", backBMC, true}, {"its replacement", swapBMC, true},
		{"the reseat of another part", cmd(operator, machine.Reseat{Component: "gpu1"}), false}} {
		t.Run(c.name+" and what it was writing into another part", func(t *testing.T) {
			hw := fwHardware()
			hw.Components["gpu1"] = platform.Component{Kind: "gpu"}
			m := build(t, rigOpts{hw: hw, state: fwState()})
			mustDo(t, m, cmd(bmc, machine.Flash{Images: []machine.FlashImage{{Component: "cpld1", Firmware: "fw", Version: "2",
				For: time.Minute}}}), machine.Applied)
			mustDo(t, m, c.act, machine.Applied)
			applying, marked := statekey.Slot("cpld1", "fw", statekey.Applying), statekey.Faulted("cpld1", statekey.FaultFallback)
			v := read(m.View(), applying, marked)
			_, writes := v[applying]
			_, fell := v[marked]
			if writes == c.cut || fell != c.cut {
				t.Errorf("the write and its mark are %+v, want it cut: %t", v, c.cut)
			}
		})
	}
	t.Run("another one needs no row, and holds its numbers", func(t *testing.T) {
		m := rig(t)
		mustDo(t, m, cmd(operator, machine.Replace{Component: "cpld1", Serial: "C-2"}), machine.Invalid)
		mustDo(t, m, swapBMC, machine.Applied)
		want := map[string]string{bmcHolds.Name(): "BMC-2", bmcMAC: "02:5A:5A:00:00:01"}
		differs(t, "replaced", m, nil, want)
		var b bytes.Buffer
		if err := m.Save(&b, nil); err != nil {
			t.Fatal(err)
		}
		mustDo(t, m, cmd(operator, machine.Replace{Component: "bmc0", Serial: "BMC-3"}), machine.Applied)
		differs(t, "replaced again", m, nil, map[string]string{bmcHolds.Name(): "BMC-3"})
		img, err := m.Prepare(&b)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Install(img, nil); err != nil {
			t.Fatal(err)
		}
		differs(t, "restored", m, nil, want)
	})
	t.Run("another one brings no more numbers than a snapshot can hold", func(t *testing.T) {
		m := rig(t)
		_, held := m.State()
		quantities := 0
		for _, c := range held {
			if c.Key.Class() == statekey.QuantityKey {
				quantities++
			}
		}
		defer machine.SetQuantities(quantities + 4)() // its serial number, a place's, and the mark of each
		mustDo(t, m, swapBMC, machine.Applied)
		mustRestore(t, m, saved(t, m))
		seq := m.View().Seq()
		r := m.Do(cmd(operator, machine.Replace{Component: "bmc0", Serial: "BMC-3",
			Places: map[statekey.Key]string{statekey.Quantity(bmcSerial): "BMC-3"}}))
		if r.Outcome != machine.Refused || r.Constraint != machine.TooManyNumbers {
			t.Errorf("one that brings another number is %+v", r)
		}
		nothingPublished(t, m, seq, "one that is refused")
		mustDo(t, m, cmd(operator, machine.Replace{Component: "bmc0", Serial: "BMC-3"}), machine.Applied)
	})
	for name, act := range map[string]machine.Replace{
		"no serial number": {Component: "bmc0"},
		"a place that shows no number": {Component: "bmc0", Serial: "S",
			Places: map[statekey.Key]string{"q:/redfish/v1#/Name": "x"}},
		"a place's number of another kind": {Component: "bmc0", Serial: "S",
			Places: map[statekey.Key]string{statekey.Quantity(bmcMAC): "x"}},
		"a place, for one no controller is": {Component: "cpld1", Serial: "S",
			Places: map[statekey.Key]string{statekey.Quantity(bmcMAC): "02:5A:5A:00:00:01"}},
	} {
		t.Run("a replacement refuses "+name, func(t *testing.T) {
			m := rig(t)
			seq := m.View().Seq()
			mustDo(t, m, cmd(operator, act), machine.Invalid)
			nothingPublished(t, m, seq, name)
		})
	}
	t.Run("what it held for its computer stays with it, and goes with it", func(t *testing.T) {
		m := rig(t)
		staged, media := statekey.Staged("host", "Quiet"), statekey.Attached("host", "Slot1")
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"Quiet": "On"}}), machine.Applied)
		mustDo(t, m, cmd(bmc, machine.Media{Computer: "host", Slot: "Slot1", Image: isoA}), machine.Applied)
		mustDo(t, m, outBMC, machine.Applied)
		mustDo(t, m, backBMC, machine.Applied)
		if v := read(m.View(), staged, media); len(v) != 2 {
			t.Fatalf("the same one, put back, holds %+v", v)
		}
		mustDo(t, m, swapBMC, machine.Applied)
		if v := read(m.View(), staged, media); len(v) != 0 {
			t.Errorf("another one holds %+v", v)
		}
	})
	t.Run("the media it serves are gone while it is out", func(t *testing.T) {
		hw := rigHardware()
		hw.Components["bmc"] = platform.Component{Kind: "bmc"}
		m, b := build(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)}), machinetest.NewBackend()
		attachTo(t, m, "host", b)
		start, gone, again := carrying(backend.Start, 1, holdsA, ""), carrying(backend.Media, 1, "", ""),
			carrying(backend.Media, 1, holdsA, "")
		applied(t, m, attach("VirtualMedia1", isoA), hostOn,
			cmd(operator, machine.Fault{Target: "bmc", Name: statekey.FaultAbsent}))
		wantOrders(t, b, start, gone)
		applied(t, m, cmd(operator, machine.Reseat{Component: "bmc"}))
		wantOrders(t, b, start, gone, again)
		applied(t, m, cmd(operator, machine.Fault{Target: "bmc", Name: statekey.FaultAbsent}))
		wantOrders(t, b, start, gone, again, gone)
		applied(t, m, cmd(operator, machine.Fault{Target: "bmc", Name: statekey.FaultAbsent, Clear: true}))
		wantOrders(t, b, start, gone, again, gone, again)
	})
}

// The numbers of a new controller that no row binds are drawn as a new part's are.
func TestDrawnNumbers(t *testing.T) {
	const nics = "/redfish/v1/Managers/1/EthernetInterfaces/"
	at := func(of, member string) statekey.Key { return statekey.Quantity(of + "#/" + member) }
	one, two, id := at(nics+"1", "MACAddress"), at(nics+"2", "MACAddress"), at("/redfish/v1/Managers/1", "UUID")
	first := map[statekey.Key]string{one: "02:00:5E:00:10:01", two: "02-00-5e-00-10-03",
		id: "6F1C9D2E-3A4B-4C5D-8E7F-0A1B2C3D4E5F"}
	m := build(t, rigOpts{hw: fwHardware(), state: fwState(), seed: 7})
	none := func(string) bool { return false }
	count := func(mac string) uint32 {
		a, ok := identity.CardAddressIn(identity.Digits(mac), identity.Digits(mac))
		if !ok {
			t.Fatalf("%q is no address", mac)
		}
		return a.Count
	}
	got := m.Drawn("bmc0", "A-1", first, nil, none)
	if len(got) != 3 || !strings.HasPrefix(got[one], "02:5A:5A:") || !strings.HasPrefix(got[two], "02-5a-5a-") ||
		count(got[two])-count(got[one]) != 2 {
		t.Errorf("drawn %v, want two locally administered addresses, two apart, each written as at its place", got)
	}
	if got[id] == first[id] || got[id] != strings.ToUpper(got[id]) || len(identity.Digits(got[id])) != identity.UUIDDigits {
		t.Errorf("drew the UUID %s", got[id])
	}
	if again := m.Drawn("bmc0", "A-1", first, nil, none); !maps.Equal(again, got) {
		t.Errorf("the same serial number gives %v and then %v", got, again)
	}
	if other := m.Drawn("bmc0", "A-2", first, nil, none); other[one] == got[one] || other[id] == got[id] {
		t.Errorf("another serial number gives %v too", other)
	}
	held := identity.Digits(got[two])
	if free := m.Drawn("bmc0", "A-1", first, nil, func(a string) bool { return a == held }); identity.Digits(free[two]) == held ||
		count(free[two])-count(free[one]) != 2 {
		t.Errorf("drew %v, where another has the address %s", free, held)
	}
	stated := m.Drawn("bmc0", "A-1", first, map[statekey.Key]string{one: "02:00:5e:00:40:01"}, none)
	if stated[one] != "02:00:5E:00:40:01" || stated[two] != "02-00-5e-00-40-03" || stated[id] != got[id] {
		t.Errorf("one address stated gives %v, want the other to follow it and the UUID as drawn", stated)
	}
}

// What a new part is given is drawn while a restore puts another machine in place, whose seed may be another.
func TestDrawnBesideRestore(t *testing.T) {
	o := rigOpts{hw: fwHardware(), state: fwState(), seed: 7}
	m := build(t, o)
	o.seed = 8
	other := build(t, o)
	serials := map[string]bool{m.NextSerial("bmc0", ""): true, other.NextSerial("bmc0", ""): true}
	if len(serials) != 2 {
		t.Fatalf("the seeds draw one serial number: %v", serials)
	}
	images := [2]string{string(saved(t, m)), string(saved(t, other))}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			if err := m.Restore(strings.NewReader(images[(i+1)%2])); err != nil {
				t.Error(err)
			}
		}
	}()
	place := map[statekey.Key]string{statekey.Quantity(bmcMAC): "02:00:5E:00:60:01"}
	for going := true; going; {
		select {
		case <-done:
			going = false
		default:
		}
		if next := m.NextSerial("bmc0", ""); !serials[next] {
			t.Fatalf("drew %q, which neither machine does", next)
		}
		m.Drawn("bmc0", "A-1", place, nil, func(string) bool { return false })
	}
}

// Of the few serial numbers that have the form of a short one, none that a part started with is drawn, whichever is in now.
func TestNextSerialIsNoFirstOne(t *testing.T) {
	t.Parallel()
	for seed := range uint64(400) {
		o := numbered(map[string]string{"gpu1.serial": "S07", "nic1.serial": "S31"})
		o.seed = seed
		m := build(t, o)
		for part, was := range map[string]string{"gpu1": "S07", "nic1": "S31"} {
			mustDo(t, m, cmd(operator, machine.Replace{Component: part, Serial: "T" + was[1:]}), machine.Applied)
		}
		for range 20 {
			next := m.NextSerial("gpu1", "")
			if len(next) != 3 || next == "S07" || next == "S31" || next == "T31" || next == numberOf(m, "gpu1.serial") {
				t.Fatalf("of the seed %d, after %s, comes %s", seed, numberOf(m, "gpu1.serial"), next)
			}
			mustDo(t, m, swapped(next), machine.Applied)
		}
	}
}

// A serial number is drawn from the one before it, so that each new part of a chain has another, and always the same.
func TestNextSerial(t *testing.T) {
	m, twin := build(t, rigOpts{hw: fwHardware(), state: fwState(), seed: 7}), build(t, rigOpts{hw: fwHardware(),
		state: fwState(), seed: 7})
	seen := map[string]bool{"SYN-BMC-0001": true}
	for range 4 {
		next := m.NextSerial("bmc0", "SYN-BMC-0001")
		if seen[next] || len(next) != len("SYN-BMC-0001") {
			t.Errorf("drew %q after %v", next, seen)
		}
		if same := twin.NextSerial("bmc0", "SYN-BMC-0001"); same != next {
			t.Errorf("a machine of the same seed drew %q, want %q", same, next)
		}
		seen[next] = true
		for _, x := range []*machine.Core{m, twin} {
			mustDo(t, x, cmd(operator, machine.Replace{Component: "bmc0", Serial: next}), machine.Applied)
		}
	}
	for _, was := range []string{"", "1", "-"} {
		m := build(t, rigOpts{hw: fwHardware(), state: fwState(), seed: 7})
		if got := m.NextSerial("bmc0", was); got == "" || got == was {
			t.Errorf("after the serial number %q comes %q", was, got)
		}
	}
}
