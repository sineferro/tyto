// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"slices"
	"testing"
)

// The table of the guest's devices is refused where the program would not start with it, or where a boot entry's path would
// name two devices.
func TestPCITable(t *testing.T) {
	at := func(slot, function int) pciAddress { return pciAddress{rootBus, slot, function} }
	for name, c := range map[string]struct {
		rows []pciRow
		want error
	}{
		"two devices at one address":             {[]pciRow{{rngDevice, at(3, 0), 1}, {mediaUSB, at(3, 0), 1}}, errPCITwice},
		"a device in the run of another":         {[]pciRow{{diskDevice, at(3, 0), 10}, {rngDevice, at(4, 1), 1}}, errPCITwice},
		"a device past the end of another's run": {[]pciRow{{diskDevice, at(3, 0), 10}, {rngDevice, at(4, 2), 1}}, nil},
		"two functions of one slot":              {[]pciRow{{rngDevice, at(3, 0), 1}, {mediaUSB, at(3, 1), 1}}, nil},
		"one slot and function on two buses":     {[]pciRow{{rngDevice, at(3, 0), 1}, {mediaUSB, pciAddress{"b", 3, 0}, 1}}, nil},
		"the host bridge's":                      {[]pciRow{{rngDevice, at(0, 0), 1}}, errPCITaken},
		"the SATA controller's":                  {[]pciRow{{rngDevice, at(0x1f, 2), 1}}, errPCITaken},
		"a run that reaches the chipset's":       {[]pciRow{{diskDevice, at(0x1e, 0), 9}}, errPCITaken},
		"the chipset's slot, on another bus":     {[]pciRow{{rngDevice, pciAddress{"b", 0x1f, 2}, 1}}, nil},
	} {
		if _, err := newPCITable(c.rows); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// Every function of a slot that the table shares out says that the slot has several, and a device with a slot to itself does
// not. A kind's second row goes on where its first ended.
func TestPCIOption(t *testing.T) {
	table, err := newPCITable([]pciRow{{diskDevice, pciAddress{rootBus, 3, 0}, 2}, {rngDevice, pciAddress{rootBus, 4, 0}, 1},
		{slotPort, pciAddress{rootBus, 5, 0}, 1}, {slotPort, pciAddress{rootBus, 6, 0}, 1}})
	must(t, err)
	for want, p := range map[string]pciPlace{",addr=0x3.0,multifunction=on": {diskDevice, 0},
		",addr=0x3.1,multifunction=on": {diskDevice, 1}, ",addr=0x4": {rngDevice, 0}, ",addr=0x5": {slotPort, 0},
		",addr=0x6": {slotPort, 1}} {
		if got := table.option(p.device, p.index); got != want {
			t.Errorf("%+v: %q, want %q", p, got, want)
		}
	}
}

// A kind of device without a row fails as the package loads, and an index past a row's count as it is asked for: neither is
// given an address that nobody chose.
func TestPCIAddressMissing(t *testing.T) {
	var rows []pciRow
	for d := range pciDevices {
		rows = append(rows, pciRow{d, pciAddress{rootBus, 3 + int(d), 0}, 1})
	}
	for left := range pciDevices + 1 { // the last leaves none out
		table, err := newPCITable(slices.DeleteFunc(slices.Clone(rows), func(r pciRow) bool { return r.device == left }))
		must(t, err)
		if err := table.whole(); errors.Is(err, errPCINone) != (left < pciDevices) {
			t.Errorf("without the row of kind %d: %v", left, err)
		}
	}
	defer func() {
		if r := recover(); r != errPCINone { //nolint:errorlint // the very value that it panics with
			t.Errorf("a card past the row: %v, want %v", r, errPCINone)
		}
	}()
	t.Errorf("a card past the row has %q", guestPCI.option(netCard, MaxCards))
}
