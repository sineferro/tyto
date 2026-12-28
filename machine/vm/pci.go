// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
)

// pciDevice is what a device of the guest that has a place on a PCI bus is there for.
type pciDevice int

const (
	netCard     pciDevice = iota // the network cards
	diskDevice                   // the disks, each an NVMe controller
	redirectUSB                  // the USB controller whose ports another program exports
	mediaUSB                     // the USB controller that the images are plugged into
	rngDevice                    // the source of random numbers
	slotPort                     // the root ports of the slots, each with a slot of the bus to itself
	statePort                    // the controller of the port that the guest reads its machine's state on, and of a console more
	layoutRoot                   // the root buses of the PCI layout, each a device on this one
	pciDevices                   // how many kinds there are
)

const (
	// MaxCards is the most network cards a VM holds.
	MaxCards = 8
	// MaxDisks is the most disks a VM holds.
	MaxDisks = 64
	// maxRoots is the most root buses of a PCI layout that a VM shows beside its own.
	maxRoots = 32
)

// pciRow gives count devices of a kind the consecutive functions from first on, the next slot's after a slot's last. Where a kind
// has a row already they are the devices after that one's.
type pciRow struct {
	device pciDevice
	first  pciAddress
	count  int
}

// guestPCI is where every device that we give the guest is on its PCI buses: the one place that says so, for the command line
// and for the device paths of the firmware's boot entries. A place is the device's whether or not a guest has the device, so
// that the others keep theirs.
//
// Not in it, as they get their place elsewhere:
//   - from the machine type: the host bridge, the ISA bridge, the SATA controller and the SMBus controller (machineSlots), the
//     flash of the firmware, and, at the ports of a PC, the serial ports and the KCS interface of IPMI, which an Arm
//     machine has at the slot of the chipset that it lacks (architectures);
//   - from their own bus: a USB device is at a port of its controller, and IPMI's SMBus device at the address that IPMI gives.
var guestPCI = func() pciTable {
	rows := []pciRow{
		{netCard, pciAddress{rootBus, 0x10, 0}, MaxCards},
		{diskDevice, pciAddress{rootBus, 0x11, 0}, MaxDisks},
		{layoutRoot, pciAddress{rootBus, 0x19, 0}, 16},
		{layoutRoot, pciAddress{rootBus, 0x06, 0}, maxRoots - 16}, // the layout's own places, so for those past the others alone
		{statePort, pciAddress{rootBus, 0x1b, 0}, 1},
		{redirectUSB, pciAddress{rootBus, 0x1c, 0}, 1},
		{mediaUSB, pciAddress{rootBus, 0x1d, 0}, 1},
		{rngDevice, pciAddress{rootBus, 0x1e, 0}, 1},
	}
	for i := range MaxSlots { // a function that is not 0 is found only where its slot has a function 0, which may not be given
		rows = append(rows, pciRow{slotPort, pciAddress{rootBus, 0x08 + i, 0}, 1})
	}
	t, err := newPCITable(rows)
	if err == nil {
		err = t.whole()
	}
	if err != nil {
		panic(err)
	}
	return t
}()

// rootBus is the program's name of the bus that a device is on where its argument names none.
const rootBus = "pcie.0"

// machineSlots are the slots of the root bus that the machine type q35 has devices of its own in: the host bridge at 00.0, which
// leaves no other function of its slot free, and the chipset at 1f.0 (ISA), 1f.2 (SATA) and 1f.3 (SMBus). The chipset's slot is
// taken whole, as the functions that it leaves free are the chipset's too.
var machineSlots = map[int]bool{0x00: true, 0x1f: true}

var (
	errPCITwice = errors.New("vm: two devices at one PCI address")
	errPCITaken = errors.New("vm: a device at a PCI address of the machine type's own")
	errPCINone  = errors.New("vm: a device with no PCI address")
)

const slotFunctions = 8

type pciAddress struct {
	bus            string
	slot, function int
}

// pciPlace is a device of a kind by its index.
type pciPlace struct {
	device pciDevice
	index  int
}

type pciTable struct {
	addresses map[pciPlace]pciAddress
	places    map[pciAddress]pciPlace
}

// newPCITable is the table of the rows, or an error where two devices have one address or one has the machine type's.
func newPCITable(rows []pciRow) (pciTable, error) {
	t := pciTable{map[pciPlace]pciAddress{}, map[pciAddress]pciPlace{}}
	held := map[pciDevice]int{}
	for _, r := range rows {
		for i := range r.count {
			n := r.first.function + i
			a := pciAddress{r.first.bus, r.first.slot + n/slotFunctions, n % slotFunctions}
			if a.bus == rootBus && machineSlots[a.slot] {
				return pciTable{}, errPCITaken
			}
			if _, taken := t.places[a]; taken {
				return pciTable{}, errPCITwice
			}
			p := pciPlace{r.device, held[r.device]}
			held[r.device]++
			t.addresses[p], t.places[a] = a, p
		}
	}
	return t, nil
}

// whole refuses a table that lacks a kind of device, which a guest would otherwise be given at no address of ours.
func (t pciTable) whole() error {
	for d := range pciDevices {
		if _, ok := t.addresses[pciPlace{d, 0}]; !ok {
			return errPCINone
		}
	}
	return nil
}

// free says whether neither the machine type nor a device of ours that the guest has takes a function of the root bus's slot.
func (t pciTable) free(slot int, has func(pciPlace) bool) bool {
	for f := range slotFunctions {
		if p, ours := t.places[pciAddress{rootBus, slot, f}]; ours && has(p) {
			return false
		}
	}
	return !machineSlots[slot]
}

// at is the address of the device. One that the table does not give is a mistake of ours, and never the address zero.
func (t pciTable) at(d pciDevice, index int) pciAddress {
	a, ok := t.addresses[pciPlace{d, index}]
	if !ok {
		panic(errPCINone)
	}
	return a
}

// option is the end of a -device argument that puts the device at its address. A slot that the table gives to several devices
// is said to have several functions by each of them, also where the guest has one of them alone.
func (t pciTable) option(d pciDevice, index int) string {
	a := t.at(d, index)
	for f := 1; f < slotFunctions; f++ {
		if _, shared := t.places[pciAddress{a.bus, a.slot, f}]; shared {
			return fmt.Sprintf(",addr=0x%x.%d,multifunction=on", a.slot, a.function)
		}
	}
	return fmt.Sprintf(",addr=0x%x", a.slot)
}
