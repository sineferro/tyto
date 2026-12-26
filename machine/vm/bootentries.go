// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"slices"

	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// Device is what a boot option of the computer stands for in the VM. The k-th option of a kind stands for the k-th device of it:
// each disk is one, each network card is a network device and an HTTP boot, and the images that the VM has plugged in are CDs
// where they hold an ISO 9660 volume and USB disks where they do not, each kind counted in the order of the USB ports. A drive
// at a port that another program exports is a USB device past them, by its port, whatever it holds.
type Device string

const (
	DeviceDisk    Device = "disk"
	DeviceNetwork Device = "network"
	DeviceHTTP    Device = "http"
	DeviceCD      Device = "cd"
	DeviceUSB     Device = "usb"
)

// BootOption is a boot option the computer shows, and the device of the VM it stands for, "" where it stands for none.
type BootOption struct {
	Reference string
	Device    Device
}

// The nodes of a device path that a boot entry of the guest's firmware has, by type and subtype.
const (
	typeACPI, subACPI = 2, 1
	typePCI, subPCI   = 1, 1
	typeMessage       = 3
	subNVMe, subMAC   = 0x17, 0x0b
	subIPv4, subURI   = 0x0c, 0x18
	subUSB, subUnit   = 0x05, 0x11
	typeMedia, subFV  = 4, 7
	subFile, subCDROM = 6, 2
	macNode           = 33 // bytes of a MAC node: the address padded to 32, and the interface type
)

// shellGUID is the shell's file in the firmware's volume, as a device path holds it.
var shellGUID = []byte{0x83, 0xa5, 0x04, 0x7c, 0x3e, 0x9e, 0x1c, 0x4f, 0xad, 0x65, 0xe0, 0x52, 0x68, 0xd0, 0xb4, 0xd1}

// device is one device of the VM: a disk, or a card's network or HTTP boot, by its index.
type device struct {
	kind  Device
	index int
}

func is(n efivars.Node, typ, sub byte) bool { return n.Type == typ && n.Sub == sub }

// rootNode is the root bus that every device of ours is on, by its number in the last four bytes.
var rootNode = []byte{0xd0, 0x41, 0x03, 0x0a, 0, 0, 0, 0}

// placeOf is the nodes of a boot entry's path that begins at the root and one of our PCI functions, and what is at that.
func placeOf(p efivars.Path) (nodes []efivars.Node, at pciPlace, ok bool) {
	nodes, err := p.Nodes()
	if err != nil || len(nodes) < 3 || !is(nodes[0], typeACPI, subACPI) || !bytes.Equal(nodes[0].Data, rootNode) ||
		!is(nodes[1], typePCI, subPCI) || len(nodes[1].Data) != 2 {
		return nil, at, false
	}
	at, ok = guestPCI.places[pciAddress{rootBus, int(nodes[1].Data[1]), int(nodes[1].Data[0])}]
	return nodes, at, ok
}

// deviceOf is the device that a boot entry's path stands for: the root, a PCI function, and one NVMe node for a disk, or a
// card's MAC and an IPv4 node, with a URI node for HTTP. Any other path is known to no controller.
func (s *store) deviceOf(p efivars.Path) (device, bool) {
	nodes, at, ok := placeOf(p)
	if !ok || len(nodes) > 5 {
		return device{}, false
	}
	switch at.device {
	case mediaUSB, redirectUSB:
		return s.usbDevice(at.device, nodes[2:])
	case diskDevice:
		return device{DeviceDisk, at.index}, len(nodes) == 3 && is(nodes[2], typeMessage, subNVMe) && at.index < s.disks
	case netCard:
		if len(nodes) < 4 || at.index >= len(s.cards) || !is(nodes[2], typeMessage, subMAC) || len(nodes[2].Data) < 6 ||
			!bytes.Equal(nodes[2].Data[:6], s.cards[at.index].MAC[:]) || !is(nodes[3], typeMessage, subIPv4) {
			return device{}, false
		}
		if len(nodes) == 4 {
			return device{DeviceNetwork, at.index}, true
		}
		return device{DeviceHTTP, at.index}, is(nodes[4], typeMessage, subURI)
	}
	return device{}, false
}

// usbDevice is the device that the nodes of a path past the controller's stand for: the port of a USB device, the logical unit
// that the mass storage class makes of it, and for an optical disk the boot catalogue's own node, the port being one of an image
// that the VM has plugged in or one that is joined to an exported port.
func (s *store) usbDevice(on pciDevice, nodes []efivars.Node) (device, bool) {
	if len(nodes) == 0 || len(nodes) > 3 || !is(nodes[0], typeMessage, subUSB) || len(nodes[0].Data) != 2 ||
		nodes[0].Data[1] != 0 {
		return device{}, false
	}
	rest := nodes[1:]
	if len(rest) > 0 && is(rest[0], typeMessage, subUnit) {
		rest = rest[1:]
	}
	if len(rest) > 0 && (len(rest) != 1 || !is(rest[0], typeMedia, subCDROM)) {
		return device{}, false
	}
	port := int(nodes[0].Data[0]) + usbPortBase
	if on == redirectUSB {
		return device{DeviceUSB, MaxMedia + port - usbPortBase}, port <= s.redirects
	}
	return s.mediaAt(port)
}

// redirected is the drive at the first exported port that st has an entry the firmware takes for; the VM cannot know what the
// other program puts there, so the firmware's entry is what says it is there.
func (s *store) redirected(st *efivars.Store) (device, bool) {
	var first device
	found := false
	if st == nil {
		return first, false
	}
	for _, o := range st.Options() {
		if d, ok := s.deviceOf(o.Path); ok && active(o) && d.index >= MaxMedia && (!found || d.index < first.index) {
			first, found = d, true
		}
	}
	return first, found
}

// pathOf is the path of a boot entry that the firmware would start the device by, with a disk's namespace identifier zero and
// an HTTP boot's address where the network states one. An image that the VM does not have has none.
func (s *store) pathOf(d device) (efivars.Path, bool) {
	root := efivars.Node{Type: typeACPI, Sub: subACPI, Data: rootNode}
	pci := func(on pciDevice, index int) efivars.Node {
		a := guestPCI.at(on, index)
		return efivars.Node{Type: typePCI, Sub: subPCI, Data: []byte{byte(a.function), byte(a.slot)}} //nolint:gosec // ours
	}
	if d.kind == DeviceCD || d.kind == DeviceUSB {
		on, port, ok := redirectUSB, d.index-MaxMedia+usbPortBase, true
		if d.index < MaxMedia {
			on = mediaUSB
			port, ok = s.mediaPort(d)
		}
		if !ok {
			return nil, false
		}
		return efivars.PathOf(root, pci(on, 0), efivars.Node{Type: typeMessage, Sub: subUSB,
			Data: []byte{byte(port - usbPortBase), 0}}), true //nolint:gosec // 1 to 7
	}
	if d.kind == DeviceDisk {
		nvme := efivars.Node{Type: typeMessage, Sub: subNVMe, Data: []byte{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}}
		return efivars.PathOf(root, pci(diskDevice, d.index), nvme), true
	}
	card := s.cards[d.index].MAC
	mac := append(slices.Clone(card[:]), make([]byte, macNode-len(card))...)
	mac[macNode-1] = 1
	nodes := []efivars.Node{root, pci(netCard, d.index), {Type: typeMessage, Sub: subMAC, Data: mac},
		{Type: typeMessage, Sub: subIPv4, Data: make([]byte, 23)}}
	if d.kind == DeviceHTTP {
		nodes = append(nodes, efivars.Node{Type: typeMessage, Sub: subURI, Data: []byte(s.address(d.index))})
	}
	return efivars.PathOf(nodes...), true
}

// firmwareFile says whether a path is a file in the firmware's own volume, and whether it is the shell.
func firmwareFile(p efivars.Path) (own, shell bool) {
	nodes, err := p.Nodes()
	if err != nil || len(nodes) != 2 || !is(nodes[0], typeMedia, subFV) || !is(nodes[1], typeMedia, subFile) {
		return false, false
	}
	return true, bytes.Equal(nodes[1].Data, shellGUID)
}

// setupTarget is the boot request that opens the firmware's setup.
const setupTarget = "BiosSetup"

// usbPortBase is the first port as the program numbers them; the firmware's path counts the same ports from zero.
const usbPortBase = 1

// target is the device that a boot request names, and whether it names one that the VM has. A request for media that the VM
// has no image of takes a drive at an exported port, which only st, where it is given, can show.
func (s *store) target(st *efivars.Store, target, next string) (device, bool) {
	switch target {
	case "Cd", "UsbCd", "Usb":
		kind := DeviceCD
		if target == "Usb" {
			kind = DeviceUSB
		}
		if d := (device{kind, 0}); s.exists(d) {
			return d, true
		}
		return s.redirected(st)
	case "Pxe":
		return device{DeviceNetwork, 0}, len(s.cards) > 0
	case "UefiHttp":
		return device{DeviceHTTP, 0}, len(s.cards) > 0
	case "Hdd":
		return device{DeviceDisk, 0}, s.disks > 0
	case "UefiBootNext":
		d, ok := s.dev[next]
		return d, ok && s.exists(d)
	}
	return device{}, false
}

// mediaBoot says whether a boot is asked to start from an image, so that it has to wait for one that is on its way.
func (s *store) mediaBoot(b backend.Boot) bool {
	switch b.Target {
	case "Cd", "UsbCd", "Usb":
		return true
	case "UefiBootNext":
		d, ok := s.dev[b.Next]
		return ok && (d.kind == DeviceCD || d.kind == DeviceUSB)
	}
	return false
}

// refsOf and refsText read and write an order of boot options in the form the machine has it in.
var refsOf, refsText = backend.ParseEntries, backend.EntriesText

// base is the options in the order that the machine and the guest last agreed on, which an order read back only moves
// within; none is agreed on before the first, and then it is the one that the machine shows.
func (s *store) base() []string {
	if refs, ok := refsOf(s.known); ok {
		return refs
	}
	return s.shown
}

// seen is the order that the options have in the store: those with an entry of their device in the boot order that the firmware
// takes are in the rank of the first such entry, and the others keep their place. It says no such order where no option has an
// entry.
func (s *store) seen(st *efivars.Store) (string, bool) {
	order, devices := st.Order(), map[uint16]device{}
	for _, o := range st.Options() {
		if d, ok := s.deviceOf(o.Path); ok && active(o) {
			devices[o.Number] = d
		}
	}
	rank := func(d device) int {
		return slices.IndexFunc(order, func(n uint16) bool { e, ok := devices[n]; return ok && e == d })
	}
	type ranked struct {
		ref  string
		rank int
	}
	base := s.base()
	var slots []int
	var found []ranked
	for i, ref := range base {
		if d, ok := s.dev[ref]; ok {
			if r := rank(d); r >= 0 {
				slots, found = append(slots, i), append(found, ranked{ref, r})
			}
		}
	}
	if len(found) == 0 {
		return "", false
	}
	slices.SortStableFunc(found, func(a, b ranked) int { return a.rank - b.rank })
	out := slices.Clone(base)
	for i, slot := range slots {
		out[slot] = found[i].ref
	}
	return refsText(out), true
}
