// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"maps"
	"slices"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// living is the node's model and the number of the life it is of.
func (n *Node) living() (*model, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.model, n.life.number
}

// machineState is the machine's state, for the operator.
func (n *Node) machineState() operator.MachineState {
	return n.stateOf(n.living())
}

// stateOf is the state of the machine of mo, which is of the life numbered so, at one instant.
func (n *Node) stateOf(mo *model, life int) operator.MachineState {
	in, state := n.heldBy(mo)
	s := operator.MachineState{Now: in.Now(), Life: life, Seq: in.Seq(), State: state}
	s.StructureDigest, s.PresentationDigest = n.digestsOf(mo)
	return s
}

// heldBy is an instant of the machine of mo and all that the operator is told of it then.
func (n *Node) heldBy(mo *model) (machine.Instant, []operator.MachineValue) {
	in, held := mo.m.State()
	var state []operator.MachineValue
	for _, c := range held {
		if told(c.Key) {
			state = append(state, valueOf(c))
		}
	}
	return in, state
}

// machineChanges is what changed in the machine after the event after, for the operator.
func (n *Node) machineChanges(after uint64) operator.MachineChanges {
	mo, life := n.living()
	in := mo.m.View()
	batches, _, whole := mo.m.Events(after)
	out := operator.MachineChanges{Now: in.Now(), Life: life, Seq: after, Whole: whole && after <= in.Seq()}
	out.StructureDigest, out.PresentationDigest = n.digestsOf(mo)
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Seq <= after {
				continue
			}
			if len(out.Changes) == operator.MaxChanges {
				return out
			}
			out.Seq = e.Seq
			if told(e.Key) {
				out.Changes = append(out.Changes,
					operator.MachineChange{Seq: e.Seq, At: b.At, MachineValue: valueOf(e.Change), Gone: e.Gone})
			}
		}
	}
	return out
}

// told says whether the operator is told of k: of all but that a part was replaced, which is for the machine's own use.
func told(k statekey.Key) bool {
	return k.Class() != statekey.RegionKey || k.Name() != statekey.Renewed
}

func valueOf(c machine.Change) operator.MachineValue {
	v := operator.MachineValue{Key: c.Key.String()}
	switch {
	case c.Gone:
	case c.Value.Validity == machine.Valid:
		v.Value = &c.Value.Text
	default:
		v.Validity = string(c.Value.Validity)
	}
	return v
}

// controllerClocks is the time on the clock of each controller the node simulates, by name, for the operator.
func (n *Node) controllerClocks() []operator.ControllerClock {
	sims := n.lifeNow().controllers()
	var rows []operator.ControllerClock
	for _, id := range slices.Sorted(maps.Keys(sims)) {
		if n.emulatedOf(answerer.ID(id)) == nil {
			rows = append(rows, operator.ControllerClock{Controller: id, Now: sims[id].Clock()})
		}
	}
	return rows
}
