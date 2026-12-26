// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"
	"strings"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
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

// hostState is what the guest is told of its machine: the values that can be read now, by their keys. The channel closes once
// the machine changes, or another takes its place, as a move to another level has it.
func (n *Node) hostState() (map[string]string, <-chan struct{}) { return n.hostStateOf(n.modelNow()) }

// hostStateOf is hostState from mo on, which was the node's a moment ago.
func (n *Node) hostStateOf(mo *model) (map[string]string, <-chan struct{}) {
	_, more, _ := mo.m.Events(mo.m.View().Seq()) // before the state, so that no change falls between
	if now := n.modelNow(); more == nil && now != mo {
		return n.hostStateOf(now) // that machine has stopped, as another took its place, and tells of nothing more
	}
	_, held := mo.m.State()
	state := map[string]string{}
	for _, c := range held {
		// A quantity that the level does not know is what a part has at another level, and is shown nowhere at this one.
		known := c.Key.Class() != statekey.QuantityKey || mo.m.MayHold(c.Key)
		if c.Value.Validity == machine.Valid && known && guestReads(c.Key) {
			state[c.Key.String()] = c.Value.Text
		}
	}
	return state, more
}
