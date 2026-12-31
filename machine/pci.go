// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"

	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// PCITree is how the PCI functions of a computer hang together, by its layout. A function that names no part is always whole.
//
// A bridge is broken while its part is out, is dead after a flash, has its link down, or lacks power while the computer has it,
// from the end of its power-on to that of its power-off. The computer has no way to a function behind a broken one, however far
// above it that is. A part with none left to any of its functions has its link down and does not work. It is in all the same,
// and has its power: only the computer's way to it is lost, and not that of a controller, which has wires of its own.
type PCITree struct {
	computer  string
	functions []*pciFunction // each after the bridge that it is behind and after the function 0 of its device
	// ways are, by part, its functions that are behind no other of its own, the unknown ways aside. A part is there with none
	// where no bridge above one of them is a part, as nothing can cut that one: the parts of a large machine are looked up at
	// each change.
	ways map[string][]*pciFunction
}

type pciFunction struct {
	address pci.Address
	part    string
	parent  *pciFunction // the bridge that it is behind, nil on a root and where it is not known
	first   *pciFunction // the function 0 of its device, nil where there is none and for one that is it
	side    side
	sole    bool // whether it alone of its part is behind no other of that part
}

// side is which way the link of a bridge leads.
type side int

const (
	unknown side = iota
	down         // to what is behind it, as of a root port and of a switch's other ports than the one towards the root
	up           // to the bridge that it is behind
)

// NewPCITree is the tree of the functions of computer's layout.
func NewPCITree(computer string, fs []platform.PCIFunction) *PCITree {
	t := &PCITree{computer, nil, map[string][]*pciFunction{}}
	at := map[pci.Address]*pciFunction{}
	sorted := slices.Clone(fs)
	// The bus of a function is above that of the bridge that it is behind.
	slices.SortFunc(sorted, func(a, b platform.PCIFunction) int { return a.Address.Compare(b.Address) })
	for _, f := range sorted {
		first := f.Address
		first.Function = 0
		n := &pciFunction{address: f.Address, part: f.Part, first: at[first]}
		if f.Parent != nil {
			n.parent = at[*f.Parent]
		}
		switch {
		case !f.Class.Bridge():
		case f.OnRoot() || n.parent != nil && n.parent.side == up:
			n.side = down
		case n.parent != nil && n.parent.side == down:
			n.side = up
		}
		at[f.Address] = n
		t.functions = append(t.functions, n)
		if f.Part != "" && (n.parent != nil || f.OnRoot()) && !n.behind(func(p string) bool { return p == f.Part }) {
			t.ways[f.Part] = append(t.ways[f.Part], n)
		}
	}
	for part, ways := range t.ways {
		ways[0].sole = len(ways) == 1
		if slices.ContainsFunc(ways, func(f *pciFunction) bool { return !f.behind(func(string) bool { return true }) }) {
			t.ways[part] = nil
		}
	}
	return t
}

// behind says whether f is behind a function of a part that is broken.
func (f *pciFunction) behind(broken func(part string) bool) bool {
	for p := f.parent; p != nil; p = p.parent {
		if p.part != "" && broken(p.part) {
			return true
		}
	}
	return false
}

// cuts says whether t has a part that a bridge can take from its computer.
func (t *PCITree) cuts() bool {
	for _, ways := range t.ways {
		if ways != nil {
			return true
		}
	}
	return false
}

// known says whether every function of t names a part that hw has, if any, and t is of a computer of hw.
func (t *PCITree) known(hw *platform.Hardware) bool {
	for _, f := range t.functions {
		if _, ok := hw.Components[f.part]; f.part != "" && !ok {
			return false
		}
	}
	_, ok := hw.Computers[t.computer]
	return ok
}

// Gone are the functions of t that its computer does not find where it starts now, by what readers are shown: those of a broken
// part, those behind a bridge that is gone, and those of a device whose function 0 is, as nothing looks for the others then.
func (m *Core) Gone(t *PCITree) map[pci.Address]bool {
	broken := m.broken(m.View().Value, t.computer)
	out, gone := map[pci.Address]bool{}, map[*pciFunction]bool{}
	for _, f := range t.functions {
		if gone[f.parent] || gone[f.first] || f.part != "" && broken(f.part) {
			gone[f], out[f.address] = true, true
		}
	}
	return out
}

// broken says of a part whether a bridge that it is lets computer through no more, as get reads the state. The power of a part
// counts only while the computer has its own, as one that is off has no bus to lose; one that is going off has it still.
func (m *Core) broken(get func(statekey.Key) (Value, bool), computer string) func(part string) bool {
	power, _ := get(statekey.Region(computer, statekey.PowerRegion))
	on := power.Text == statekey.PowerOn || power.Text == statekey.PoweringOff
	return func(part string) bool {
		in, fed := m.sound(get, part)
		return !in || !fed && on
	}
}

// reached says whether computer has a way to the part, or any computer for "", as get reads the state and with the parts of but
// broken too, and the most lanes that the ways leave its link: a port that is a part of its own, and trains at fewer lanes than
// it has, shares its link with what is in it, and any other bridge has another link than what is behind it. A part that no
// layout asked has is reached, at any width.
func (m *Core) reached(get func(statekey.Key) (Value, bool), computer, part string, but []string) (lanes int, ok bool) {
	const every = 1 << 16
	placed := false
	for _, t := range m.pl.trees {
		ways, has := t.ways[part]
		if !has || computer != "" && t.computer != computer {
			continue
		}
		if ways == nil {
			return every, true
		}
		placed = true
		broken := m.broken(get, t.computer)
		for _, f := range ways {
			if f.behind(func(p string) bool { return broken(p) || slices.Contains(but, p) }) {
				continue
			}
			wide := every
			if p := f.parent; p != nil && p.side == down && p.sole {
				if w := m.trained(get, p.part); w < m.pl.links[p.part].width {
					wide = w
				}
			}
			lanes, ok = max(lanes, wide), true
		}
	}
	if !placed {
		return every, true
	}
	return lanes, ok
}
