// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

var (
	// guestFaults are the faults of a part, and not those that a test puts on a signal or on the host itself.
	guestFaults  = []string{statekey.FaultAbsent, statekey.FaultMisseat, statekey.FaultDark, statekey.FaultFallback}
	guestRegions = []string{statekey.PowerRegion, statekey.HealthRegion, statekey.LinkWidth}
)

// guestReads says whether a guest is told of k. It is a list of what is told, as the rest holds what a guest has no business
// with: settings, which may be passwords, the addresses of images, and what clients asked of the machine. A quantity that is
// named by a place in a body, and by no part of the machine, may be any of these.
func guestReads(k statekey.Key) bool {
	switch k.Class() {
	case statekey.QuantityKey:
		return !strings.HasPrefix(k.Name(), "/")
	case statekey.FaultKey:
		return slices.Contains(guestFaults, k.Name())
	case statekey.RegionKey:
		return slices.Contains(guestRegions, k.Name())
	case statekey.SlotKey:
		return k.Slot() == statekey.Active
	}
	return false
}

// hostFacts are the PCI addresses that the parts of computer have in its layout in pl: of each part the lowest of its functions,
// and a bridge's only where it has no other. A part whose device is another program's, in one of the slots, has none, as the
// layout has not that device.
func hostFacts(pl *platform.Platform, computer string, slots vm.Slots) map[string]string {
	facts := map[string]string{}
	layout := pl.PCI[computer]
	if layout == nil {
		return facts
	}
	boards := boardsOf(pl)
	bestLast := func(a, b platform.PCIFunction) int {
		switch {
		case a.Class.Bridge() == b.Class.Bridge():
			return b.Address.Compare(a.Address)
		case a.Class.Bridge():
			return -1
		}
		return 1
	}
	for _, f := range slices.SortedFunc(slices.Values(layout.Functions), bestLast) {
		if f.Part != "" && !slots.Have(f.Part, boards) {
			facts[f.Part+".pci-address"] = f.Address.String()
		}
	}
	return facts
}

// hostState is what the guest is told of its machine: the values that can be read now, by their keys, and why the others cannot
// be. The word for why tells of no hold or offset that a test put on a signal: what reads such a signal can be not sampled for
// it, as it can for a value that was given from outside, and the signal itself reads as ever. The channel closes once the machine
// changes, or another takes its place, as a move to another level has it.
func (n *Node) hostState() (vm.State, <-chan struct{}) { return n.hostStateOf(n.modelNow()) }

// hostStateOf is hostState from mo on, which was the node's a moment ago.
func (n *Node) hostStateOf(mo *model) (vm.State, <-chan struct{}) {
	_, more, _ := mo.m.Events(mo.m.View().Seq()) // before the state, so that no change falls between
	if now := n.modelNow(); more == nil && now != mo {
		return n.hostStateOf(now) // that machine has stopped, as another took its place, and tells of nothing more
	}
	_, held := mo.m.State()
	state := vm.State{All: map[string]string{}, Unreadable: map[string]string{}, Facts: mo.facts}
	for _, c := range held {
		// A quantity that the level does not know is what a part has at another level, and is shown nowhere at this one.
		known := c.Key.Class() != statekey.QuantityKey || mo.m.MayHold(c.Key)
		switch {
		case !known || !guestReads(c.Key):
		case c.Value.Validity == machine.Valid:
			state.All[c.Key.String()] = c.Value.Text
		default:
			state.Unreadable[c.Key.String()] = string(c.Value.Validity)
		}
	}
	return state, more
}
