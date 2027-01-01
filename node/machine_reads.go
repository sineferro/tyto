// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// living is the node's model and the life it is of.
func (n *Node) living() (*model, *life) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.model, n.life
}

// machineState is the machine's state, for the operator.
func (n *Node) machineState() bodies.MachineState {
	mo, life := n.living()
	return n.stateOf(mo, life.number)
}

// stateOf is the state of the machine of mo, which is of the life numbered so, at one instant.
func (n *Node) stateOf(mo *model, life int) bodies.MachineState {
	in := mo.m.Compared()
	s := bodies.MachineState{Now: in.Now(), Life: life, Seq: in.Seq(), State: toldOf(in)}
	s.StructureDigest, s.PresentationDigest = n.digestsOf(mo)
	return s
}

// toldOf is all that the operator is told of what the machine held at an instant.
func toldOf(in machine.Compared) []bodies.MachineValue {
	var state []bodies.MachineValue
	for _, c := range in.State() {
		if !machine.IsMark(c.Key) {
			state = append(state, valueOf(c, in.Crosses(c.Key)))
		}
	}
	return state
}

// machineChanges is what changed in the machine after the event after, for the operator.
func (n *Node) machineChanges(after uint64) bodies.MachineChanges {
	mo, life := n.living()
	in := mo.m.View()
	batches, _, kept := mo.m.Events(after)
	out := pageOf(batches, after)
	out.Now, out.Life, out.Whole = in.Now(), life.number, out.Whole && kept && after <= in.Seq()
	out.StructureDigest, out.PresentationDigest = n.digestsOf(mo)
	w := n.wrong()
	out.RunValidity = w
	out.Mark = fmt.Sprintf("%s.%d.%d.%d.%d", n.run, life.number, len(w.Failures), w.ScheduleFailed, w.SOLLost)
	return out
}

// wrong is what has gone wrong in the node's run, which Validity tells too, at a fraction of its cost.
func (n *Node) wrong() bodies.Wrong {
	w := bodies.Wrong{ScheduleFailed: n.sched.failures(), SOLLost: n.solLost.Load()}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, f := range n.failures {
		w.Failures = append(w.Failures, bodies.Failure(f))
	}
	return w
}

// stirs is what a wait for the changes of the machine wakes by. The node's bell is taken before the model is read, so that a
// level that replaces the model meanwhile rings it.
func (n *Node) stirs() (changed, otherwise <-chan struct{}) {
	otherwise = n.news.heard()
	_, changed, _ = n.modelNow().m.Events(math.MaxUint64)
	return changed, otherwise
}

// pageOf is as many whole instants of batches as an answer has room for. An instant may have several batches: one act can be
// made of others, and a clock may stand.
func pageOf(batches []machine.Batch, after uint64) bodies.MachineChanges {
	out := bodies.MachineChanges{Seq: after, Whole: true}
	for len(batches) > 0 {
		n := 1
		for n < len(batches) && batches[n].At.Equal(batches[0].At) {
			n++
		}
		told := toldAfter(batches[:n], after)
		if len(out.Changes)+len(told) > nodeapi.MaxChanges {
			out.More, out.Whole = true, out.Seq > after
			break
		}
		out.Changes, out.Seq = append(out.Changes, told...), batches[n-1].Last()
		batches = batches[n:]
	}
	return out
}

// toldAfter is all that the operator is told of the events after the event after.
func toldAfter(batches []machine.Batch, after uint64) []bodies.MachineChange {
	var changes []bodies.MachineChange
	for _, b := range batches {
		for _, e := range b.Events {
			if e.Seq > after && !machine.IsMark(e.Key) {
				changes = append(changes,
					bodies.MachineChange{Seq: e.Seq, At: b.At, MachineValue: valueOf(e.Change, b.Crosses[e.Key]), Gone: e.Gone})
			}
		}
	}
	return changes
}

// valueOf is what the operator is told of c, of which crosses is what crosses the edge of the machine by it.
func valueOf(c machine.Change, crosses string) bodies.MachineValue {
	v := bodies.MachineValue{Key: c.Key.String()}
	switch {
	case c.Value.Validity == machine.Valid: // of a key that is gone too, where its change tells one
		v.Value = &c.Value.Text
	case crosses != "":
		v.Value = &crosses
	default:
		v.Validity = string(c.Value.Validity)
	}
	return v
}

// controllerClocks is the time on the clock of each controller the node simulates, by name, for the operator. One that is out
// shows none, an emulated one too, whose clock its firmware keeps while it is in.
func (n *Node) controllerClocks() []nodeapi.ControllerClock {
	sims, m := n.lifeNow().controllers(), n.modelNow().m
	var rows []nodeapi.ControllerClock
	for _, id := range slices.Sorted(maps.Keys(sims)) {
		switch {
		case m.Out(id):
			rows = append(rows, nodeapi.ControllerClock{Controller: id, Reason: nodeapi.ClockAbsent})
		case n.emulatedOf(answerer.ID(id)) == nil:
			rows = append(rows, nodeapi.ControllerClock{Controller: id, Now: sims[id].Clock()})
		}
	}
	return rows
}
