// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"maps"
	"slices"

	"github.com/sineferro/roost/platform/answerer"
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
	in := mo.m.Compared()
	s := operator.MachineState{Now: in.Now(), Life: life, Seq: in.Seq(), State: toldOf(in)}
	s.StructureDigest, s.PresentationDigest = n.digestsOf(mo)
	return s
}

// toldOf is all that the operator is told of what the machine held at an instant.
func toldOf(in machine.Compared) []operator.MachineValue {
	var state []operator.MachineValue
	for _, c := range in.State() {
		if !machine.IsMark(c.Key) {
			state = append(state, valueOf(c))
		}
	}
	return state
}

// machineChanges is what changed in the machine after the event after, for the operator.
func (n *Node) machineChanges(after uint64) operator.MachineChanges {
	mo, life := n.living()
	in := mo.m.View()
	batches, _, kept := mo.m.Events(after)
	out := pageOf(batches, after)
	out.Now, out.Life, out.Whole = in.Now(), life, out.Whole && kept && after <= in.Seq()
	out.StructureDigest, out.PresentationDigest = n.digestsOf(mo)
	return out
}

// pageOf is as many whole instants of batches as an answer has room for. An instant may have several batches: one act can be
// made of others, and a clock may stand.
func pageOf(batches []machine.Batch, after uint64) operator.MachineChanges {
	out := operator.MachineChanges{Seq: after, Whole: true}
	for len(batches) > 0 {
		n := 1
		for n < len(batches) && batches[n].At.Equal(batches[0].At) {
			n++
		}
		told := toldAfter(batches[:n], after)
		if len(out.Changes)+len(told) > operator.MaxChanges {
			out.More, out.Whole = true, out.Seq > after
			break
		}
		out.Changes, out.Seq = append(out.Changes, told...), batches[n-1].Last()
		batches = batches[n:]
	}
	return out
}

// toldAfter is all that the operator is told of the events after the event after.
func toldAfter(batches []machine.Batch, after uint64) []operator.MachineChange {
	var changes []operator.MachineChange
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Seq > after && !machine.IsMark(e.Key) {
				changes = append(changes,
					operator.MachineChange{Seq: e.Seq, At: b.At, MachineValue: valueOf(e.Change), Gone: e.Gone})
			}
		}
	}
	return changes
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

// controllerClocks is the time on the clock of each controller the node simulates, by name, for the operator. One that is out
// shows none, an emulated one too, whose clock its firmware keeps while it is in.
func (n *Node) controllerClocks() []operator.ControllerClock {
	sims, m := n.lifeNow().controllers(), n.modelNow().m
	var rows []operator.ControllerClock
	for _, id := range slices.Sorted(maps.Keys(sims)) {
		switch {
		case m.Out(id):
			rows = append(rows, operator.ControllerClock{Controller: id, Reason: operator.ClockAbsent})
		case n.emulatedOf(answerer.ID(id)) == nil:
			rows = append(rows, operator.ControllerClock{Controller: id, Now: sims[id].Clock()})
		}
	}
	return rows
}
