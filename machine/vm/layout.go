// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/pci"
	"github.com/sineferro/roost/platform"
)

// shownAs is what the program gives the guest for a function of a PCI layout. A layout does not say what kind of port a bridge
// is, so that is told by where it is: on a root, behind a port with bridges behind it, or behind one that is so.
type shownAs int

const (
	rootPort shownAs = iota + 1
	upstreamPort
	downstreamPort
	standIn
	emptyPort // a root port in place of a function 0 that is no port, for the ports beside it, which no guest finds without one
)

// leftOut is why a function of a PCI layout is not shown. What is below one that is not is left out for its reason.
type leftOut int

const (
	unsaidParent leftOut = iota
	behindNoPort
	placeTaken
	storageOrUSB
	otherNumber
	noFirstFunction
	otherBridge
	noRoom
	inSlot
)

var leftOutWords = [...]string{
	unsaidParent:    "with an unsaid parent",
	behindNoPort:    "behind no port",
	placeTaken:      "at a place on bus 00 that is not free",
	storageOrUSB:    "of storage or USB",
	otherNumber:     "behind a port by another device number than 0",
	noFirstFunction: "of a device whose function 0 is not shown",
	otherBridge:     "of a bridge that is no port, or below one",
	noRoom:          "on a root bus with no room",
	inSlot:          "of a part that a slot has, or of one on it",
}

// The types of the program's devices that show a layout.
const (
	rootDevice       = "pxb-pcie"
	rootPortDevice   = "pcie-root-port"
	upstreamDevice   = "x3130-upstream"
	downstreamDevice = "xio3130-downstream"
	standInDevice    = "pcie-placeholder"
)

var layoutDevices = []string{rootDevice, rootPortDevice, upstreamDevice, downstreamDevice, standInDevice}

// pciBuses is how many buses a domain has, and the guest has one domain.
const pciBuses = 256

// ownDevices is what a guest has at places on its bus 00 by its settings.
type ownDevices struct {
	cards, disks     int
	slots            Slots
	boards           map[string]string // the part that carries each
	redirects, state bool
	roots            int // of the layout, beside bus 00
}

// has says whether the guest has the device, those that every guest has included.
func (o ownDevices) has(p pciPlace) bool {
	switch p.device {
	case netCard:
		return p.index < o.cards
	case diskDevice:
		return p.index < o.disks
	case slotPort:
		_, ok := o.slots[p.index+1]
		return ok
	case redirectUSB:
		return o.redirects
	case statePort:
		return o.state
	case layoutRoot:
		return p.index < o.roots
	}
	return true
}

// inSlot says whether a slot has the device of the part, or of one that carries it.
func (o ownDevices) inSlot(part string) bool {
	for ; part != ""; part = o.boards[part] {
		for _, slot := range o.slots {
			if slot.Part == part {
				return true
			}
		}
	}
	return false
}

// shown is a function of a layout as the guest is given it, and the layout's root bus that it is below.
type shown struct {
	*platform.PCIFunction
	as   shownAs
	root pci.Bus
}

// pciLayout is what the guest is shown of a computer's PCI functions: the number that it has for each of the layout's root buses
// but the one that is shown as its own bus 00, and the devices, each after the port that it is behind; and how many functions are
// left out, by the reason.
type pciLayout struct {
	numbers map[pci.Bus]uint8
	devices []shown
	left    map[leftOut]int
}

// layoutOf is what can be shown of fs to a guest that has devices of its own.
//
// The layout's bus 00 is the guest's bus 00, as only there an endpoint can be on a root. But where it has a port at the place of
// the guest's host bridge, as on a computer whose root buses have a port each, it is a further root as the others are: all that
// is below that port would be left out otherwise.
func layoutOf(fs []platform.PCIFunction, own ownDevices) pciLayout {
	p := pciLayout{numbers: map[pci.Bus]uint8{}, left: map[leftOut]int{}}
	further := map[pci.Bus]bool{}     // the roots with a port that is shown, bus 00 only where it is one of them
	bridged := map[pci.Address]bool{} // the bridges with a port behind them
	firsts := map[pci.Address]bool{}  // the functions 0 on a root that a port can be beside
	beside := map[pci.Address]bool{}  // those that a port is beside, or that are one
	sorted := make([]*platform.PCIFunction, len(fs))
	for i := range fs {
		sorted[i] = &fs[i]
	}
	// A function's bus is above that of its parent, so each comes after the bridge that it is behind.
	slices.SortFunc(sorted, func(a, b *platform.PCIFunction) int { return a.Address.Compare(b.Address) })
	for _, f := range sorted {
		isPort, on, first := portClass(f), f.Address.On(), firstOf(f)
		if f.Parent != nil && isPort {
			bridged[*f.Parent] = true
		}
		if !f.OnRoot() || f.Class.Bridge() && !isPort {
			continue
		}
		if f.Address == first {
			firsts[first] = true
		}
		if !isPort || !firsts[first] { // no guest looks for a port with no function 0
			continue
		}
		beside[first] = true
		if on != (pci.Bus{}) || f.Address.Device == 0 {
			further[on] = true
		}
	}
	own.roots = len(further)
	given, why := map[pci.Address]shown{}, map[pci.Address]leftOut{}
	for _, f := range sorted {
		d := shown{PCIFunction: f, root: f.Address.On()}
		reason, out := leftOut(0), false
		if f.Parent != nil {
			reason, out = why[*f.Parent]
			d.root = given[*f.Parent].root
		}
		if !out {
			var parent shownAs
			if f.Parent != nil {
				parent = given[*f.Parent].as
			}
			on00 := f.Address.On() == pci.Bus{} && !further[pci.Bus{}]
			taken := on00 && !guestPCI.free(int(f.Address.Device), own.has)
			d.as, reason = showing(f, parent, on00, taken, bridged[f.Address], beside[f.Address])
			if own.inSlot(f.Part) {
				d.as, reason = 0, inSlot
			}
			out = d.as == 0
		}
		first := firstOf(f)
		if _, there := given[first]; !out && !there && f.Address != first {
			reason, out = noFirstFunction, true // no guest looks for the others then
		}
		if out {
			why[f.Address] = reason
			p.left[reason]++
			continue
		}
		given[f.Address] = d
		p.devices = append(p.devices, d)
	}
	p.fit(len(own.slots), further[pci.Bus{}])
	return p
}

// firstOf is where function 0 of the device of f is.
func firstOf(f *platform.PCIFunction) pci.Address {
	a := f.Address
	a.Function = 0
	return a
}

// portClass says whether f is a bridge that may be a port by its class: not one to conventional PCI by its programming interface,
// nor a semi-transparent one.
func portClass(f *platform.PCIFunction) bool { return *f.Class>>8 == 0x0604 && *f.Class&0xff != 0x01 }

// showing is what f is shown as behind parent, zero for one on a root, or why it is left out. It is on00 on the guest's own bus
// 00, whose place for it may be taken, bridged with a port behind it, and beside a port where one on its root is another function
// of its device.
func showing(f *platform.PCIFunction, parent shownAs, on00, taken, bridged, beside bool) (shownAs, leftOut) {
	bridge := f.Class.Bridge()
	switch {
	case f.Parent == nil && !f.OnRoot():
		return 0, unsaidParent
	case bridge && !portClass(f):
		return 0, otherBridge
	case taken:
		return 0, placeTaken
	case !bridge && !on00 && beside: // the program takes only bridges there
		return emptyPort, 0
	case !bridge && (parent == 0 && !on00 || parent == upstreamPort):
		return 0, behindNoPort
	case bridge && parent == 0:
		return rootPort, 0
	case parent == upstreamPort:
		return downstreamPort, 0
	case *f.Class>>16 == 0x01 || *f.Class>>8 == 0x0c03: // a firmware drives one by its class, and would wait for it
		return 0, storageOrUSB
	case !on00 && f.Address.Device != 0:
		return 0, otherNumber
	case bridge && !bridged:
		return 0, otherBridge
	case bridge:
		return upstreamPort, 0
	}
	return standIn, 0
}

// fit gives each further root its number, bus 00 among them where that is moved, and leaves out, with all that is on them, those
// that have no room or are past the most there are: every port takes a bus, and a firmware that has too few does not come up. The
// ports of the guest's bus 00 come first, as the firmware numbers what is behind them and the slots from 01 on. Then the roots of
// domain 0000 have their own numbers, as many as can. All others have the first number that has room, past the buses of the most
// slots, so that it is the same with any.
func (p *pciLayout) fit(slots int, moved bool) {
	need := map[pci.Bus]int{} // of the buses, the root's own aside
	for _, d := range p.devices {
		n := 1
		if d.as == standIn {
			n = 0
		}
		need[d.root] += n
	}
	var used [pciBuses]bool
	claim := func(from, n int) bool {
		if from+n > pciBuses || slices.Contains(used[from:from+n], true) {
			return false
		}
		for i := range n {
			used[from+i] = true
		}
		return true
	}
	past, on00 := 1+MaxSlots, false
	if !moved {
		if on00 = claim(0, 1+slots+need[pci.Bus{}]); on00 {
			past += need[pci.Bus{}]
		}
		delete(need, pci.Bus{})
	}
	if !on00 {
		claim(0, 1+slots)
	}
	roots := slices.SortedFunc(maps.Keys(need), func(a, b pci.Bus) int {
		return cmp.Or(cmp.Compare(a.Domain, b.Domain), cmp.Compare(a.Number, b.Number))
	})
	var keep []pci.Bus
	for _, r := range slices.Backward(roots) { // so that of two that are too near the lower one gives way
		if r.Domain == 0 && claim(int(r.Number), 1+need[r]) {
			keep = append(keep, r)
		}
	}
	slices.Reverse(keep)
	for _, r := range keep[:min(len(keep), maxRoots)] {
		p.numbers[r] = r.Number
	}
	for _, r := range roots {
		for n := past; n < pciBuses && len(p.numbers) < maxRoots && !slices.Contains(keep, r); n++ {
			if claim(n, 1+need[r]) {
				p.numbers[r] = uint8(n) //nolint:gosec // below 256
				break
			}
		}
	}
	p.devices = slices.DeleteFunc(p.devices, func(d shown) bool {
		if _, ok := p.numbers[d.root]; ok || on00 && d.root == (pci.Bus{}) {
			return false
		}
		p.left[noRoom]++
		return true
	})
}

// words say how many functions are left out for each reason, how many are shown as the bridge that they are not, and how many
// roots are shown at another bus than theirs.
func (p pciLayout) words() []string {
	var out []string
	for reason, word := range leftOutWords {
		if n := p.left[leftOut(reason)]; n > 0 {
			out = append(out, fmt.Sprintf("PCI functions left out, %s: %d", word, n))
		}
	}
	empty := 0
	for _, d := range p.devices {
		if d.as == emptyPort {
			empty++
		}
	}
	if empty > 0 {
		out = append(out, fmt.Sprintf("PCI functions shown as an empty port, for the ports beside them: %d", empty))
	}
	moved := 0
	for r, n := range p.numbers {
		if r != (pci.Bus{Number: n}) {
			moved++
		}
	}
	if moved > 0 {
		out = append(out, fmt.Sprintf("PCI root buses shown at another address than their own: %d", moved))
	}
	return out
}

// args give the guest the layout but for the parts that are not fitted, nil having all of them, and what is below those. A
// device whose function 0 is not there is left out whole, as no guest looks for the others. Each keeps its place whether or not
// another is there.
func (p pciLayout) args(fitted func(part string) bool) []string {
	var args []string
	id := func(a pci.Address) string {
		return fmt.Sprintf("pci-%04x-%02x-%02x.%d", a.Domain, a.Bus, a.Device, a.Function)
	}
	rootID := func(r uint8) string { return fmt.Sprintf("pci-root-%02x", r) }
	for i, r := range slices.Sorted(maps.Values(p.numbers)) {
		args = append(args, "-device", fmt.Sprintf("%s,id=%s,bus=%s,bus_nr=%d", rootDevice, rootID(r), rootBus, r)+
			guestPCI.option(layoutRoot, i))
	}
	several := map[pci.Address]bool{} // the devices with more than one function, by the first
	for _, d := range p.devices {
		if d.Address.Function != 0 {
			several[firstOf(d.PCIFunction)] = true
		}
	}
	out := map[pci.Address]bool{}
	chassis := 0 // the program tells ports apart by chassis and slot, and the guest's slots are from 1
	for _, d := range p.devices {
		if d.as == rootPort || d.as == downstreamPort || d.as == emptyPort {
			chassis++
		}
		if d.Part != "" && fitted != nil && !fitted(d.Part) || d.Parent != nil && out[*d.Parent] || out[firstOf(d.PCIFunction)] {
			out[d.Address] = true
			continue
		}
		bus := rootBus
		if d.Parent != nil {
			bus = id(*d.Parent)
		} else if n, ok := p.numbers[d.root]; ok {
			bus = rootID(n)
		}
		at := fmt.Sprintf(",id=%s,bus=%s", id(d.Address), bus)
		port := fmt.Sprintf(",chassis=%d,slot=0,hotplug=off", chassis) + portLink(&d.Function)
		var arg string
		switch d.as {
		case rootPort, emptyPort:
			arg = rootPortDevice + at + port
		case upstreamPort:
			arg = upstreamDevice + at + portLink(&d.Function)
		case downstreamPort:
			arg = downstreamDevice + at + port
		case standIn:
			arg = standInDevice + at + standInNumbers(&d.Function) + standInLink(&d.Function)
		}
		arg += fmt.Sprintf(",addr=0x%x.%d", d.Address.Device, d.Address.Function)
		if several[firstOf(d.PCIFunction)] {
			arg += ",multifunction=on"
		}
		args = append(args, "-device", arg)
	}
	return args
}

// standInNumbers are what a stand-in is known by. A subsystem and a revision that are unsaid are 0, as of a device with none.
func standInNumbers(f *pci.Function) string {
	var subsystem pci.ID
	var revision pci.Byte
	if f.Subsystem != nil {
		subsystem = *f.Subsystem
	}
	if f.Revision != nil {
		revision = *f.Revision
	}
	return fmt.Sprintf(",vendor-id=0x%04x,device-id=0x%04x,class-code=0x%s,subsystem-vendor-id=0x%04x,subsystem-id=0x%04x,"+
		"revision=0x%s", f.ID.Vendor, f.ID.Device, f.Class, subsystem.Vendor, subsystem.Device, revision)
}

// The speeds, in GT/s, and the widths of a link that the program can tell, by its own names.
var (
	linkSpeeds = []float64{2.5, 5, 8, 16, 32, 64}
	linkWidths = []int{1, 2, 4, 8, 12, 16, 32}
)

// pciLink is a link by the places of its speed and its width in those: the zero one claims the least there is.
type pciLink struct{ speed, width int }

// linkOf is the greatest link that the program can tell and l reaches, the least where l is nil, down or of no known speed.
func linkOf(l *pci.Link) (k pciLink) {
	if l == nil {
		return k
	}
	speed, _ := strconv.ParseFloat(strings.TrimSuffix(string(l.Speed), "GT/s"), 64)
	for i, s := range linkSpeeds {
		if s <= speed {
			k.speed = i
		}
	}
	for i, w := range linkWidths {
		if w <= l.Width {
			k.width = i
		}
	}
	return k
}

// capable is the link that f can have: at least the one it has, which the program holds a device to.
func capable(f *pci.Function) pciLink {
	is, can := linkOf(f.Link), linkOf(f.MaxLink)
	return pciLink{max(is.speed, can.speed), max(is.width, can.width)}
}

func (k pciLink) names() (speed, width string) {
	return strings.Replace(strconv.FormatFloat(linkSpeeds[k.speed], 'g', -1, 64), ".", "_", 1), strconv.Itoa(linkWidths[k.width])
}

// portLink is the link of a port, whose link as it is the program takes from what is behind it.
func portLink(f *pci.Function) string {
	speed, width := capable(f).names()
	return ",x-speed=" + speed + ",x-width=" + width
}

// standInLink is the link of a stand-in, which is trained at the best it can have where the layout does not say.
func standInLink(f *pci.Function) string {
	speed, width := capable(f).names()
	arg := ",link-speed=" + speed + ",link-width=" + width
	if f.Link != nil {
		speed, width = linkOf(f.Link).names()
		arg += ",link-speed-current=" + speed + ",link-width-current=" + width
	}
	return arg
}
