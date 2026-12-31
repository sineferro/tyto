// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"maps"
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
)

// invented is a layout of a line for each function: its address in domain 0000 unless it has one, what it is on, its class, and
// the part it is of. It is on root, on a bus that no bridge is said of (?), or behind a bridge at the address given.
func invented(t *testing.T, lines ...string) []platform.PCIFunction {
	t.Helper()
	address := func(s string) (a pci.Address) {
		if strings.Count(s, ":") == 1 {
			s = "0000:" + s
		}
		must(t, a.UnmarshalText([]byte(s)))
		return a
	}
	var out []platform.PCIFunction
	for i, l := range lines {
		w := append(strings.Fields(l), "")
		var f platform.PCIFunction
		f.Address, f.Part = address(w[0]), w[3]
		f.ID, f.Class = &pci.ID{Vendor: 0xaaaa, Device: uint16(i)}, new(pci.Class) //nolint:gosec // a few
		must(t, f.Class.UnmarshalText([]byte(w[2])))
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

// goneOf is what a machine's computer does not find of fs with the parts of out taken out of it.
func goneOf(t *testing.T, fs []platform.PCIFunction, out ...string) map[pci.Address]bool {
	t.Helper()
	hw := &platform.Hardware{SKU: "box", Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{},
		Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion}}}}
	for _, f := range fs {
		if f.Part != "" {
			hw.Components[f.Part] = platform.Component{Kind: "part"}
		}
	}
	state := map[statekey.Key]machine.Value{statekey.UnitPower: {Text: statekey.Main, Validity: machine.Valid}}
	for _, part := range out {
		state[statekey.Faulted(part, statekey.FaultAbsent)] = machine.Value{Validity: machine.Valid}
	}
	tree := machine.NewPCITree("host", fs)
	m, err := machine.New(machine.Config{SKU: "box", Hardware: hw, State: state, Clock: clock.NewDriven(time.Unix(0, 0)),
		History: 1, PCI: []*machine.PCITree{tree}})
	must(t, err)
	t.Cleanup(m.Stop)
	return m.Gone(tree)
}

// board has two extra roots: one with a switch of two ports, whose second has a device of two functions, and a port with
// nothing behind it, and one with a port.
var board = []string{
	"40:01.0 root 060400",
	"41:00.0 40:01.0 060400 riser1",
	"42:04.0 41:00.0 060400",
	"42:10.0 41:00.0 060400",
	"43:00.0 42:04.0 030200 card1",
	"44:00.0 42:10.0 020000 nic1",
	"44:00.1 42:10.0 020000 nic1",
	"40:01.1 root 060400",
	"a0:05.0 root 060400",
	"a1:00.0 a0:05.0 030200 card2",
}

// kinds are the devices that p shows, each by its address and what it is shown as.
func (p pciLayout) kinds() string {
	var out []string
	for _, d := range p.devices {
		out = append(out, strings.TrimPrefix(d.Address.String(), "0000:")+" "+
			map[shownAs]string{rootPort: "root", upstreamPort: "up", downstreamPort: "down", standIn: "end",
				emptyPort: "empty"}[d.as])
	}
	return strings.Join(out, ", ")
}

func TestLayoutShows(t *testing.T) {
	below := func(bus string, lines ...string) []string {
		return append([]string{bus + ":01.0 root 060400"}, lines...)
	}
	for _, c := range []struct {
		name  string
		lines []string
		own   ownDevices
		want  string
		left  map[leftOut]int
	}{
		{name: "ports, a switch and what is behind them, each bus's parent before it, whatever the order given",
			lines: append(slices.Clone(board[5:]), board[:5]...),
			want: "40:01.0 root, 40:01.1 root, 41:00.0 up, 42:04.0 down, 42:10.0 down, 43:00.0 end, 44:00.0 end, 44:00.1 end, " +
				"a0:05.0 root, a1:00.0 end"},
		{name: "a switch behind a switch", lines: below("40", "41:00.0 40:01.0 060400", "42:00.0 41:00.0 060400",
			"43:00.0 42:00.0 060400", "44:01.0 43:00.0 060400"),
			want: "40:01.0 root, 41:00.0 up, 42:00.0 down, 43:00.0 up, 44:01.0 down"},
		{name: "functions of several domains, which differ by nothing else", lines: []string{"0001:00:00.0 root 060400",
			"0001:01:00.0 0001:00:00.0 020000", "0002:00:00.0 root 060400", "0002:01:00.0 0002:00:00.0 010802"},
			want: "0001:00:00.0 root, 0001:01:00.0 end, 0002:00:00.0 root", left: map[leftOut]int{storageOrUSB: 1}},
		{name: "the root of bus 00 with a port where the guest's host bridge is, as any further root", lines: []string{
			"00:00.0 root 060000", "00:00.1 root 060400", "00:02.0 root 030000", "01:00.0 00:00.1 020000"},
			want: "00:00.0 empty, 00:00.1 root, 01:00.0 end", left: map[leftOut]int{behindNoPort: 1}},
		{name: "a place on bus 00 that a device of the guest's own has, and what is below it",
			own: ownDevices{slots: Slots{1: {Socket: "/r/a"}}}, lines: []string{"00:00.0 root 060000", "00:08.0 root 060000",
				"00:08.1 root 060400", "01:00.0 00:08.1 030000",
				"00:09.0 root 088000", "40:08.0 root 060400"},
			want: "00:09.0 end, 40:08.0 root", left: map[leftOut]int{placeTaken: 4}},
		{name: "a parent that is unsaid, and what is below", lines: below("40", "50:00.0 ? 060400", "51:00.0 50:00.0 020000"),
			want: "40:01.0 root", left: map[leftOut]int{unsaidParent: 2}},
		{name: "endpoints on a further root, and between the ports of a switch", lines: below("40", "40:02.0 root 088000",
			"40:02.1 root 088000", "41:00.0 40:01.0 060400", "42:00.0 41:00.0 060400", "42:01.0 41:00.0 088000",
			"42:01.1 41:00.0 060400"), want: "40:01.0 root, 41:00.0 up, 42:00.0 down",
			left: map[leftOut]int{behindNoPort: 3, noFirstFunction: 1}},
		{name: "on bus 00 an endpoint at a free place, but for storage and USB and what is beside those",
			lines: []string{"00:03.0 root 060000", "00:03.2 root 088000", "00:04.0 root 010802", "00:04.1 root 060400",
				"01:00.0 00:04.1 020000", "00:05.0 root 0c0330", "00:14.0 root 078000"},
			want: "00:03.0 end, 00:03.2 end, 00:14.0 end",
			left: map[leftOut]int{storageOrUSB: 2, noFirstFunction: 2}},
		{name: "ports beside a function 0 that is none, which on a further root an empty port stands for",
			lines: []string{"00:03.0 root 060000", "00:03.1 root 060400", "01:00.0 00:03.1 020000", "40:03.0 root 060000",
				"40:03.1 root 060400", "40:03.2 root 060400", "41:00.0 40:03.1 020000"},
			want: "00:03.0 end, 00:03.1 root, 01:00.0 end, 40:03.0 empty, 40:03.1 root, 40:03.2 root, 41:00.0 end"},
		{name: "storage and USB behind a port", lines: below("40", "40:02.0 root 060400", "40:03.0 root 060400",
			"41:00.0 40:01.0 010802", "42:00.0 40:02.0 0c0330", "43:00.0 40:03.0 0c0501"),
			want: "40:01.0 root, 40:02.0 root, 40:03.0 root, 43:00.0 end", left: map[leftOut]int{storageOrUSB: 2}},
		{name: "a device number behind a port that is not 0", lines: below("40", "41:00.0 40:01.0 020000",
			"41:01.0 40:01.0 020000", "41:01.1 40:01.0 020000"),
			want: "40:01.0 root, 41:00.0 end", left: map[leftOut]int{otherNumber: 2}},
		{name: "a device without its function 0, which is not there or is left out", lines: below("40",
			"40:02.1 root 060400", "41:00.1 40:02.1 020000", "42:00.0 40:01.0 010802", "42:00.1 40:01.0 020000"),
			want: "40:01.0 root", left: map[leftOut]int{noFirstFunction: 3, storageOrUSB: 1}},
		{name: "a bridge to conventional PCI on a root, and what is below it or beside it", lines: below("40",
			"00:02.0 root 060401", "40:02.0 root 060401", "40:02.1 root 060400", "40:03.0 root 088000", "40:03.1 root 060401",
			"41:00.0 40:02.0 020000"), want: "40:01.0 root",
			left: map[leftOut]int{otherBridge: 4, noFirstFunction: 1, behindNoPort: 1}},
		{name: "a bridge to conventional PCI beside the ports of a switch", lines: below("40", "41:00.0 40:01.0 060400",
			"42:00.0 41:00.0 060400", "42:01.0 41:00.0 060401"), want: "40:01.0 root, 41:00.0 up, 42:00.0 down",
			left: map[leftOut]int{otherBridge: 1}},
		{name: "a semi-transparent bridge on a root, beside others there and below a port", lines: below("40",
			"00:02.0 root 060940", "40:02.0 root 060980", "42:00.0 40:02.0 020000", "40:03.0 root 088000", "40:03.1 root 060940",
			"41:00.0 40:01.0 060400", "43:00.0 41:00.0 060940"), want: "40:01.0 root",
			left: map[leftOut]int{otherBridge: 6, behindNoPort: 1}},
		{name: "a bridge with only one to conventional PCI behind it", lines: below("40", "41:00.0 40:01.0 060400",
			"42:00.0 41:00.0 060401"), want: "40:01.0 root", left: map[leftOut]int{otherBridge: 2}},
		{name: "a port on a bus that no bridge is said of, beside a function 0 on the root", lines: below("40",
			"40:03.0 root 088000", "40:03.1 ? 060400"), want: "40:01.0 root",
			left: map[leftOut]int{behindNoPort: 1, unsaidParent: 1}},
		{name: "bus 00 with a port where the guest's host bridge is and no function 0 there, which is not moved for it",
			lines: []string{"00:00.1 root 060400", "00:02.0 root 030000"}, want: "00:02.0 end",
			left: map[leftOut]int{placeTaken: 1}},
		{name: "a bridge with no bridge behind it, and what is below", lines: below("40", "41:00.0 40:01.0 060400",
			"42:03.0 41:00.0 030000"), want: "40:01.0 root", left: map[leftOut]int{otherBridge: 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := layoutOf(invented(t, c.lines...), c.own)
			if got.kinds() != c.want {
				t.Errorf("shows\n%s, want\n%s", got.kinds(), c.want)
			}
			if !maps.Equal(got.left, c.left) {
				t.Errorf("left out %v, want %v", got.left, c.left)
			}
		})
	}
}

// A part that a slot names is the slot's device and nothing of the layout, with all that is below it and
// all that the part carries.
func TestLayoutBesideSlots(t *testing.T) {
	fs := invented(t, "40:01.0 root 060400", "41:00.0 40:01.0 020000 card1", "41:00.1 40:01.0 020000 card1",
		"40:02.0 root 060400", "42:00.0 40:02.0 060400 card2", "43:00.0 42:00.0 060400", "44:00.0 43:00.0 020000",
		"40:03.0 root 060400", "45:00.0 40:03.0 020000 card3", "40:04.0 root 060400", "46:00.0 40:04.0 030200 chip1")
	got := layoutOf(fs, ownDevices{slots: Slots{1: {Part: "card1"}, 2: {Part: "card2"}, 3: {}, 4: {Part: "card1"}},
		boards: map[string]string{"chip1": "module1", "module1": "card1", "card1": "chassis", "card3": "chassis"}})
	var shown []string
	for _, d := range got.devices {
		shown = append(shown, d.Address.String())
	}
	if want := []string{"0000:40:01.0", "0000:40:02.0", "0000:40:03.0", "0000:40:04.0",
		"0000:45:00.0"}; !slices.Equal(shown, want) {
		t.Errorf("the guest is shown %q, want %q", shown, want)
	}
	want := []string{"PCI functions left out, of a part that a slot has, or of one on it: 6"}
	if !slices.Equal(got.words(), want) {
		t.Errorf("the words are %q, want %q", got.words(), want)
	}
}

// A root of domain 0000 has its own number where there is room, and every other one the first number that has it.
func TestLayoutRoots(t *testing.T) {
	ports := func(root string, n int) (lines []string) {
		for i := range n {
			lines = append(lines, fmt.Sprintf("%s:%02x.%d root 060400", root, 1+i/8, i%8))
		}
		return lines
	}
	apart := func(n int) (lines []string) { // roots of a port each, from 10 on
		for i := range n {
			lines = append(lines, ports(fmt.Sprintf("0000:%02x", 0x10+i*4), 1)...)
		}
		return lines
	}
	kept := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("0000:%02x=%02x", 0x10+i*4, 0x10+i*4))
		}
		return strings.Join(out, " ")
	}
	wide := []string{"0000:00:01.0 root 060400", "0000:01:00.0 0000:00:01.0 060400"} // 257 buses below bus 00
	for i := range 255 {
		wide = append(wide, fmt.Sprintf("0000:02:%02x.%d 0000:01:00.0 060400", i/8, i%8))
	}
	slots := func(n int) ownDevices {
		s := Slots{}
		for i := range n {
			s[i+1] = Slot{Socket: "/r/a"}
		}
		return ownDevices{slots: s}
	}
	for _, c := range []struct {
		name  string
		lines []string
		own   ownDevices
		want  string // each further root and its number in the guest, in the order of the layout
		left  int    // functions, all for want of room
	}{
		{name: "other domains, past the buses of the most slots, in the order of domain and bus", lines: slices.Concat(
			ports("0002:80", 1), ports("0002:00", 2), ports("0001:80", 1), ports("0001:00", 1), ports("10000:e0", 1)),
			want: "0001:00=09 0001:80=0b 0002:00=0d 0002:80=10 10000:e0=12"},
		{name: "another domain at the very number that it has there", lines: ports("0001:09", 1), want: "0001:09=09"},
		{name: "whatever slots there are", own: slots(8), lines: ports("0001:00", 1), want: "0001:00=09"},
		{name: "past the buses behind bus 00", lines: slices.Concat(ports("0000:00", 3), ports("0001:00", 1)),
			want: "0001:00=0c"},
		{name: "in the gaps that domain 0000 leaves, the first that is wide enough", lines: slices.Concat(ports("0000:0c", 1),
			ports("0001:00", 3), ports("0002:00", 2), ports("0003:00", 1)),
			want: "0000:0c=0c 0001:00=0e 0002:00=09 0003:00=12"},
		{name: "bus 00 with a port where the guest's host bridge is", lines: []string{"0000:00:00.0 root 060400",
			"0000:00:01.0 root 060400", "0000:40:00.0 root 060400"}, want: "0000:00=09 0000:40=40"},
		{name: "as many buses as before the next", lines: append(ports("0000:40", 3), ports("0000:44", 1)...),
			want: "0000:40=40 0000:44=44"},
		{name: "one more", lines: append(ports("0000:40", 4), ports("0000:44", 1)...), want: "0000:40=09 0000:44=44"},
		{name: "as many as to the end", lines: ports("0000:fd", 2), want: "0000:fd=fd"},
		{name: "one more than to the end", lines: ports("0000:fd", 3), want: "0000:fd=09"},
		{name: "an empty port, which takes a bus", lines: append(ports("0000:fd", 2), "0000:fd:02.0 root 060000",
			"0000:fd:02.1 root 060400"), want: "0000:fd=09"},
		{name: "a switch, which takes a bus for each of its ports, and a stand-in, which takes none", lines: []string{
			"0000:fc:01.0 root 060400", "0000:fd:00.0 0000:fc:01.0 060400", "0000:fe:00.0 0000:fd:00.0 060400",
			"0000:ff:00.0 0000:fe:00.0 020000", "0000:ff:00.1 0000:fe:00.0 020000"}, want: "0000:fc=fc"},
		{name: "past the buses of the slots", own: slots(8), lines: ports("0000:09", 1), want: "0000:09=09"},
		{name: "among them", own: slots(8), lines: ports("0000:08", 1), want: "0000:08=09"},
		{name: "past the ports of bus 00 and the slots", own: slots(2),
			lines: append(ports("0000:00", 2), ports("0000:05", 1)...),
			want:  "0000:05=05"},
		{name: "among them, which have to be from 01 on", own: slots(3),
			lines: append(ports("0000:00", 2), ports("0000:05", 1)...), want: "0000:05=0b"},
		{name: "bus 00 with more than there are", lines: slices.Concat(wide, ports("0000:40", 1), ports("0001:00", 1)),
			want: "0000:40=40 0001:00=09", left: 257},
		{name: "another domain with more than are left, beside one that fits", lines: slices.Concat(ports("0001:00", 200),
			ports("0002:00", 50), ports("0003:00", 45)), want: "0001:00=09 0003:00=d2", left: 50},
		{name: "as many roots as there are places for", lines: apart(32), want: kept(32)},
		{name: "one more, which is the last", lines: append(apart(32), ports("0001:00", 1)...), want: kept(32), left: 1},
		{name: "one more, which has not its own number", lines: append(ports("0000:0c", 4), apart(32)...), want: kept(32),
			left: 4},
		{name: "one more, which has its own number", lines: apart(33), want: kept(32), left: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := layoutOf(invented(t, c.lines...), c.own)
			var got []string
			moved := 0
			for _, on := range slices.SortedFunc(maps.Keys(p.numbers), func(a, b pci.Bus) int {
				return pci.Address{Domain: a.Domain, Bus: a.Number}.Compare(pci.Address{Domain: b.Domain, Bus: b.Number})
			}) {
				got = append(got, fmt.Sprintf("%s=%02x", on, p.numbers[on]))
				if on != (pci.Bus{Number: p.numbers[on]}) {
					moved++
				}
			}
			if s := strings.Join(got, " "); s != c.want {
				t.Errorf("the roots are\n%s, want\n%s", s, c.want)
			}
			if p.left[noRoom] != c.left || len(p.left) > min(1, c.left) {
				t.Errorf("left out %v, want %d for want of room", p.left, c.left)
			}
			word := fmt.Sprintf("PCI root buses shown at another address than their own: %d", moved)
			if slices.Contains(p.words(), word) != (moved > 0) {
				t.Errorf("%q, with %d roots at another address", p.words(), moved)
			}
		})
	}
}

// On bus 00 a layout has every place but those of the devices that this guest has, the machine type's, and those that its own
// further roots take.
func TestLayoutPlaces(t *testing.T) {
	roots := func(n int) (lines []string) {
		for i := range n {
			lines = append(lines, fmt.Sprintf("%04x:00:01.0 root 060400", 1+i))
		}
		return lines
	}
	for _, c := range []struct {
		name  string
		own   ownDevices
		roots int
		more  []string
		want  []int // the devices of bus 00 that are taken beside those that always are
	}{
		{name: "a guest with nothing that settings give"},
		{name: "slots, by their numbers", own: ownDevices{slots: Slots{1: {Socket: "/r/a"}, 8: {Socket: "/r/b"}}},
			want: []int{0x08, 0x0f}},
		{name: "a card", own: ownDevices{cards: 1}, want: []int{0x10}},
		{name: "eight disks", own: ownDevices{disks: 8}, want: []int{0x11}},
		{name: "nine disks", own: ownDevices{disks: 9}, want: []int{0x11, 0x12}},
		{name: "the state port", own: ownDevices{ports: true}, want: []int{0x1b}},
		{name: "exported USB ports", own: ownDevices{redirects: true}, want: []int{0x1c}},
		{name: "a further root", roots: 1, want: []int{0x19}},
		{name: "nine", roots: 9, want: []int{0x19, 0x1a}},
		{name: "eight, and a bridge on a bus that no bridge is said of", roots: 8, more: []string{"0001:50:00.0 ? 060400"},
			want: []int{0x19}},
		{name: "a root whose only port has no function 0 beside it", more: []string{"40:01.1 root 060400"}},
		{name: "one whose only port is beside a bridge that is no port",
			more: []string{"40:01.0 root 060401", "40:01.1 root 060400"}},
		{name: "one whose only port is beside a function 0 on a bus that no bridge is said of",
			more: []string{"40:01.0 ? 060400", "40:01.1 root 060400"}},
		{name: "one whose only port is beside a function 0 that an empty port stands for",
			more: []string{"40:01.0 root 088000", "40:01.1 root 060400"}, want: []int{0x19}},
		{name: "seventeen", roots: 17, want: []int{0x06, 0x19, 0x1a}},
		{name: "more than are shown", roots: 40, want: []int{0x06, 0x07, 0x19, 0x1a}},
	} {
		lines := append(roots(c.roots), c.more...)
		for d := range 0x20 {
			lines = append(lines, fmt.Sprintf("00:%02x.0 root 088000", d))
		}
		var got []int
		p := layoutOf(invented(t, lines...), c.own)
		for d := range 0x20 {
			if !slices.ContainsFunc(p.devices, func(s shown) bool {
				return s.Address == pci.Address{Device: uint8(d)} //nolint:gosec // below 0x20
			}) {
				got = append(got, d)
			}
		}
		want := slices.Sorted(slices.Values(append([]int{0x00, 0x1d, 0x1e, 0x1f}, c.want...)))
		if !slices.Equal(got, want) || p.left[placeTaken] != len(want) {
			t.Errorf("%s: %#x are taken, with %d left out, want %#x", c.name, got, p.left[placeTaken], want)
		}
	}
}

// The words name each reason with its count, in one order.
func TestLayoutWords(t *testing.T) {
	p := layoutOf(invented(t, "40:01.0 root 060400", "40:02.0 root 088000", "40:03.0 root 060400", "41:00.0 40:01.0 010802",
		"42:00.0 40:03.0 0c0330", "40:04.0 root 060000", "40:04.1 root 060400", "50:04.0 root 060000", "50:04.1 root 060400",
		"0001:00:00.0 root 060400", "0002:00:00.0 root 060400"), ownDevices{})
	want := []string{"PCI functions left out, behind no port: 1", "PCI functions left out, of storage or USB: 2",
		"PCI functions shown as an empty port, for the ports beside them: 2",
		"PCI root buses shown at another address than their own: 2"}
	if got := p.words(); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestLayoutArguments(t *testing.T) {
	link := func(speed pci.Speed, width int) *pci.Link { return &pci.Link{Speed: speed, Width: width} }
	fs := invented(t, board...)
	for i, l := range map[int][2]*pci.Link{ // of a port, as it is and as it can be
		0: {nil, link("32GT/s", 16)}, 1: {nil, link("32GT/s", 16)}, 2: {link("8GT/s", 8), link("16GT/s", 16)}} {
		fs[i].Link, fs[i].MaxLink = l[0], l[1]
	}
	revision := pci.Byte(0xa1)
	fs[4].Subsystem, fs[4].Revision, fs[4].Link, fs[4].MaxLink = &pci.ID{Vendor: 0xbbbb, Device: 0x12}, &revision,
		link("16GT/s", 8), link("32GT/s", 16)
	p := layoutOf(fs, ownDevices{})
	all := []string{
		"pxb-pcie,id=pci-root-40,bus=pcie.0,bus_nr=64,addr=0x19.0,multifunction=on",
		"pxb-pcie,id=pci-root-a0,bus=pcie.0,bus_nr=160,addr=0x19.1,multifunction=on",
		"pcie-root-port,id=pci-0000-40-01.0,bus=pci-root-40,chassis=1,slot=0,hotplug=off,x-speed=32,x-width=16," +
			"addr=0x1.0,multifunction=on",
		"pcie-root-port,id=pci-0000-40-01.1,bus=pci-root-40,chassis=2,slot=0,hotplug=off,x-speed=2_5,x-width=1," +
			"addr=0x1.1,multifunction=on",
		"x3130-upstream,id=pci-0000-41-00.0,bus=pci-0000-40-01.0,x-speed=32,x-width=16,addr=0x0.0",
		"xio3130-downstream,id=pci-0000-42-04.0,bus=pci-0000-41-00.0,chassis=3,slot=0,hotplug=off,x-speed=16,x-width=16," +
			"addr=0x4.0",
		"xio3130-downstream,id=pci-0000-42-10.0,bus=pci-0000-41-00.0,chassis=4,slot=0,hotplug=off,x-speed=2_5,x-width=1," +
			"addr=0x10.0",
		"pcie-placeholder,id=pci-0000-43-00.0,bus=pci-0000-42-04.0,vendor-id=0xaaaa,device-id=0x0004,class-code=0x030200," +
			"subsystem-vendor-id=0xbbbb,subsystem-id=0x0012,revision=0xa1,link-speed=32,link-width=16,link-speed-current=16," +
			"link-width-current=8,addr=0x0.0",
		"pcie-placeholder,id=pci-0000-44-00.0,bus=pci-0000-42-10.0,vendor-id=0xaaaa,device-id=0x0005,class-code=0x020000," +
			"subsystem-vendor-id=0x0000,subsystem-id=0x0000,revision=0x00,link-speed=2_5,link-width=1," +
			"addr=0x0.0,multifunction=on",
		"pcie-placeholder,id=pci-0000-44-00.1,bus=pci-0000-42-10.0,vendor-id=0xaaaa,device-id=0x0006,class-code=0x020000," +
			"subsystem-vendor-id=0x0000,subsystem-id=0x0000,revision=0x00,link-speed=2_5,link-width=1," +
			"addr=0x0.1,multifunction=on",
		"pcie-root-port,id=pci-0000-a0-05.0,bus=pci-root-a0,chassis=5,slot=0,hotplug=off,x-speed=2_5,x-width=1,addr=0x5.0",
		"pcie-placeholder,id=pci-0000-a1-00.0,bus=pci-0000-a0-05.0,vendor-id=0xaaaa,device-id=0x0009,class-code=0x030200," +
			"subsystem-vendor-id=0x0000,subsystem-id=0x0000,revision=0x00,link-speed=2_5,link-width=1," +
			"addr=0x0.0",
	}
	for _, c := range []struct {
		name string
		out  []string // the parts that are out
		gone []int    // the arguments that are gone
	}{
		{"every part there", nil, nil},
		{"a part with one function", []string{"card2"}, []int{11}},
		{"a part with two", []string{"nic1"}, []int{8, 9}},
		{"the part of a switch, with all that is below", []string{"riser1"}, []int{4, 5, 6, 7, 8, 9}},
	} {
		var want []string
		for i, a := range all {
			if !slices.Contains(c.gone, i) {
				want = append(want, "-device", a)
			}
		}
		got := p.args(goneOf(t, fs, c.out...))
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", c.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	t.Run("an empty port is one more of the ports, and a device whose function 0 is out is out whole", func(t *testing.T) {
		fs := invented(t, "40:03.0 root 060000 hub1", "40:03.1 root 060400", "40:04.0 root 060400",
			"41:00.0 40:03.1 020000", "42:00.0 40:04.0 020000 nic1", "42:00.1 40:04.0 020000")
		p := layoutOf(fs, ownDevices{})
		port := func(place, chassis, more string) string {
			return "pcie-root-port,id=pci-0000-40-" + place + ",bus=pci-root-40,chassis=" + chassis +
				",slot=0,hotplug=off,x-speed=2_5,x-width=1,addr=0x" + strings.TrimPrefix(place, "0") + more
		}
		got := p.args(goneOf(t, fs, "nic1"))
		root, end := "pxb-pcie,id=pci-root-40,bus=pcie.0,bus_nr=64,addr=0x19.0,multifunction=on", port("04.0", "3", "")
		if want := []string{"-device", root, "-device", port("03.0", "1", ",multifunction=on"), "-device",
			port("03.1", "2", ",multifunction=on"), "-device", end}; len(got) != 10 || !slices.Equal(got[:8], want) {
			t.Errorf("with the first of two functions out\n%s, want\n%s, and what is behind the second port",
				strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		got = p.args(goneOf(t, fs, "hub1", "nic1"))
		if want := []string{"-device", root, "-device", end}; !slices.Equal(got, want) {
			t.Errorf("with the function 0 of the ports out\n%s, want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("functions that differ by their domain alone, below the roots at the numbers they are given", func(t *testing.T) {
		fs := invented(t, "0001:00:00.0 root 060400", "0001:01:00.0 0001:00:00.0 020000 nic1",
			"0002:00:00.0 root 060400", "0002:01:00.0 0002:00:00.0 020000 nic2")
		got := layoutOf(fs, ownDevices{}).args(goneOf(t, fs, "nic1"))
		port := ",slot=0,hotplug=off,x-speed=2_5,x-width=1,addr=0x0.0"
		want := []string{"-device", "pxb-pcie,id=pci-root-09,bus=pcie.0,bus_nr=9,addr=0x19.0,multifunction=on",
			"-device", "pxb-pcie,id=pci-root-0b,bus=pcie.0,bus_nr=11,addr=0x19.1,multifunction=on",
			"-device", "pcie-root-port,id=pci-0001-00-00.0,bus=pci-root-09,chassis=1" + port,
			"-device", "pcie-root-port,id=pci-0002-00-00.0,bus=pci-root-0b,chassis=2" + port}
		if len(got) != 10 || !slices.Equal(got[:8], want) ||
			!strings.HasPrefix(got[9], "pcie-placeholder,id=pci-0002-01-00.0,bus=pci-0002-00-00.0,") {
			t.Errorf("%q, want %q, and what is behind the second", got, want)
		}
	})
	t.Run("a port on bus 00 is on the bus of the guest's own", func(t *testing.T) {
		got := layoutOf(invented(t, "00:02.0 root 060400"), ownDevices{}).args(nil)
		want := []string{"-device",
			"pcie-root-port,id=pci-0000-00-02.0,bus=pcie.0,chassis=1,slot=0,hotplug=off,x-speed=2_5,x-width=1,addr=0x2.0"}
		if !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	})
}

// A link is told by the greatest speed and width that the program has and the link reaches, and one that is trained is never
// told as past what the device can do, which the program refuses.
func TestLayoutLinks(t *testing.T) {
	l := func(speed pci.Speed, width int) *pci.Link { return &pci.Link{Speed: speed, Width: width} }
	for _, c := range []struct {
		name        string
		is, can     *pci.Link
		port, stand string
	}{
		{"nothing said", nil, nil, "x-speed=2_5,x-width=1", "link-speed=2_5,link-width=1"},
		{"only what it can be", nil, l("64GT/s", 32), "x-speed=64,x-width=32", "link-speed=64,link-width=32"},
		{"only what it is", l("5GT/s", 2), nil, "x-speed=5,x-width=2",
			"link-speed=5,link-width=2,link-speed-current=5,link-width-current=2"},
		{"both", l("2.5GT/s", 4), l("16GT/s", 12), "x-speed=16,x-width=12",
			"link-speed=16,link-width=12,link-speed-current=2_5,link-width-current=4"},
		{"past what it can be, as it is", l("16GT/s", 4), l("8GT/s", 8), "x-speed=16,x-width=8",
			"link-speed=16,link-width=8,link-speed-current=16,link-width-current=4"},
		{"down", l("", 0), l("32GT/s", 16), "x-speed=32,x-width=16",
			"link-speed=32,link-width=16,link-speed-current=2_5,link-width-current=1"},
		{"numbers that the program lacks", l("9.5GT/s", 3), l("128GT/s", 63), "x-speed=64,x-width=32",
			"link-speed=64,link-width=32,link-speed-current=8,link-width-current=2"},
	} {
		f := pci.Function{Link: c.is, MaxLink: c.can}
		if got := portLink(&f); got != ","+c.port {
			t.Errorf("%s: of a port %q, want %q", c.name, got, c.port)
		}
		if got := standInLink(&f); got != ","+c.stand {
			t.Errorf("%s: of a stand-in %q, want %q", c.name, got, c.stand)
		}
	}
}

// The process that runs the host has the layout after all that a guest without one has, as the machine is at that start, and
// the settings are proved with all of it. A boot that finds nothing has none.
func TestLayoutOfHost(t *testing.T) {
	t.Run("T-HOST-101", func(t *testing.T) {
		r := newRig(t)
		full := func() Config {
			c := r.disked("S-1")
			c.Redirects, c.Identity = []string{"/e/usb1.sock"}, shows(Identity{Product: "Box 1"})
			c.State = func() (State, <-chan struct{}) { return State{}, nil }
			return c
		}
		plain := r.openWith(full())
		without := r.start(plain, 1).Args
		plain.Close()

		c := full()
		c.PCI = invented(t, append(slices.Clone(board), "a0:06.0 root 088000")...)
		gone := goneOf(t, c.PCI, "riser1")
		c.Gone = func() map[pci.Address]bool { return gone }
		v, err := Open(r.settings(), c)
		must(t, err)
		t.Cleanup(v.Close)
		r.next() // the run that the program is asked its devices on
		layout := layoutOf(c.PCI, ownDevices{})
		if got, want := r.next().Args, layout.args(nil); !slices.Equal(got[max(0, len(got)-len(want)):], want) {
			t.Errorf("the settings are proved with %q, want %q at the end", got, want)
		}
		gone = nil
		if want := slices.Concat(without, layout.args(nil)); !slices.Equal(r.start(v, 1).Args, want) {
			t.Error("the host has other arguments than those of one with no layout, and then the layout's")
		}
		gone = goneOf(t, c.PCI, "riser1")
		v.Do(order(backend.Kill, 1))
		if got, want := r.start(v, 2).Args, slices.Concat(without, layout.args(gone)); !slices.Equal(got, want) {
			t.Errorf("with a part out the host has\n%q, want\n%q", got, want)
		}
		if got, want := v.Unmet(), []string{"PCI functions left out, behind no port: 1"}; !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
		v.Do(backend.Order{Op: backend.Reset, Start: 2, Resets: 1, Boot: backend.Boot{Nothing: true}})
		if got := strings.Join(r.next().Args, " "); strings.Contains(got, "pci-") {
			t.Errorf("a boot that finds nothing has %q", got)
		}
	})
	t.Run("a layout with nothing to show, and a program without one of the devices, are refused", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.PCI = invented(t, "40:02.0 root 088000")
		if _, err := Open(r.settings(), c); !errors.Is(err, ErrNoLayout) {
			t.Fatalf("nothing to show: Open = %v, want %v", err, ErrNoLayout)
		}
		c.PCI = invented(t, board...)
		for _, device := range []string{"pxb-pcie", "pcie-root-port", "x3130-upstream", "xio3130-downstream",
			"pcie-placeholder"} {
			r.configure(fakeConf{NoType: device})
			if _, err := Open(r.settings(), c); !errors.Is(err, ErrNoPCI) {
				t.Fatalf("no %s: Open = %v, want %v", device, err, ErrNoPCI)
			}
			if r.next().Alive() {
				t.Errorf("no %s: the proof of the settings left its process", device)
			}
		}
	})
}
