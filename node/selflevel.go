// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
)

// watch runs the self-levelling until ctx ends. A panic in it is the crash of the life the node is in, and it goes on from
// where the node then stands: paced as the lives are, where it panics again and again.
func (n *Node) watch(ctx context.Context) {
	run := func() {
		defer caught(func() { n.crashNow("watch") })
		n.selfLevelling(ctx)
	}
	for quick := 0; pause(ctx, livesClock(), restartPause(quick)) && ctx.Err() == nil; quick++ {
		run()
	}
}

// selfLevelling follows the machine's batches and, whenever a firmware slot becomes active, takes the node to the one
// bundle of its tree whose stated versions are the machine's, as a firmware image that takes effect leaves it. It follows
// the machine of each level in turn, takes again a move a crash failed once the controllers restart, and ends with ctx.
func (n *Node) selfLevelling(ctx context.Context) {
	crashPoint(n.index, "watch")
	mo := n.modelNow()
	seq := mo.m.View().Seq()
	n.selfLevel() // what changed before the watch began
	for {
		batches, more, whole := mo.m.Events(seq)
		changed := !whole
		for _, b := range batches {
			for _, e := range b.Events {
				seq = max(seq, e.Seq)
				changed = changed || e.Key.Class() == machine.SlotKey && e.Key.Slot() == machine.Active
			}
		}
		if changed {
			n.selfLevel()
		}
		if more == nil {
			// The machine has stopped: a move stops the one it left only once the node runs the next, and only the end of
			// the node stops the one it runs.
			if cur := n.modelNow(); cur != mo {
				mo, seq = cur, cur.m.View().Seq()
				n.selfLevel()
				continue
			}
			<-ctx.Done()
			return
		}
		crashPoint(n.index, "watching")
		select {
		case <-ctx.Done():
			return
		case <-n.retry:
			n.selfLevel()
		case <-more:
		}
		if cur := n.modelNow(); cur != mo {
			// A change that landed in the old machine while a move drained is in the state the move carried over.
			mo, seq = cur, cur.m.View().Seq()
			n.selfLevel()
		}
	}
}

// actives are the versions held by the active slot of each firmware of the machine's components.
func (mo *model) actives() map[fw.Slot]string {
	out := map[fw.Slot]string{}
	view := mo.m.View()
	for id, c := range mo.pl.Hardware.Components {
		for _, f := range c.Firmware {
			if v, ok := view.Value(machine.Slot(id, f, machine.Active)); ok && v.Validity == machine.Valid {
				out[fw.Slot{Component: id, Firmware: f}] = v.Text
			}
		}
	}
	return out
}

// stated makes the active slot of each firmware the model's bundle states hold the version it states, as the bundle's
// captures were taken with them.
func (mo *model) stated() error {
	for s, v := range fw.Versions(&mo.pl.Hardware, mo.pl.Bundle.Components) {
		r := mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: machine.WriteSlot{Component: s.Component, Firmware: s.Firmware, Slot: machine.Active, Version: v}})
		if r.Outcome != machine.Applied {
			return errStated
		}
	}
	return nil
}

var errStated = errors.New("node: the machine did not take the firmware the bundle states")

// unseen are the active versions the machine holds now, and whether they are other than the ones the node last took into
// account.
func (n *Node) unseen() (map[fw.Slot]string, bool) {
	n.mu.Lock()
	mo, seen := n.model, n.seen
	n.mu.Unlock()
	now := mo.actives()
	return now, !maps.Equal(now, seen)
}

// operated holds the operator's lock for an act of the operator's on the machine, and gives what ends it: it lets go of
// the lock and then, where the act changed an active slot, settles the node, so that the act is answered once the node
// has moved.
func (n *Node) operated() func() {
	n.opmu.Lock()
	if !n.levels {
		return n.opmu.Unlock
	}
	before := n.model.actives()
	return func() {
		changed := !maps.Equal(before, n.model.actives())
		n.opmu.Unlock()
		if changed {
			n.settle()
		}
	}
}

// activesNow are the active versions the node's machine holds now; none on a node that does not level itself. An
// advance reads them without the operator's lock, which it waits for only to step the clock.
func (n *Node) activesNow() map[fw.Slot]string {
	if !n.levels {
		return nil
	}
	return n.modelNow().actives()
}

// settle takes into account the active slots an operator's call has just changed, before the call is answered. It never
// waits behind a move that waits for the requests under way, which may wait on node time only the operator moves; nor
// does an act the schedule fires inside an advance, which the advance would wait for. The watch takes those, and an
// advance settles what it changed once it has stepped the clock.
func (n *Node) settle() {
	if n.firing.Load() > 0 || !n.lockToSettle() {
		return
	}
	defer n.unlockLevel()
	n.judge()
}

// lockToSettle takes levelmu once no move holds it, or gives up where the move that holds it waits for requests.
func (n *Node) lockToSettle() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for !n.levelmu.TryLock() {
		if n.drains {
			return false
		}
		n.levelled.Wait()
	}
	return true
}

// unlockLevel lets go of levelmu, and wakes a settling that waits for it.
func (n *Node) unlockLevel() {
	n.levelmu.Unlock()
	n.mu.Lock()
	n.levelled.Broadcast()
	n.mu.Unlock()
}

// draining marks a move's wait for the requests under way, from its beginning (on) to its end.
func (n *Node) draining(on bool) {
	n.mu.Lock()
	n.drains = on
	n.levelled.Broadcast()
	n.mu.Unlock()
}

// selfLevel takes into account the active versions the machine holds, waiting for a move in progress, so that a change
// that lands during a move is judged once it is done.
func (n *Node) selfLevel() {
	if _, unseen := n.unseen(); !unseen {
		return
	}
	n.levelmu.Lock()
	defer n.unlockLevel()
	n.judge()
}

// judge takes into account the active versions the machine holds, if they are not those it last took into account: the
// node moves to the one bundle that states them, which the firmware steps do not judge, since the machine holds what it
// holds. It stays, and says why, where none or several do, or the move fails. A move a crash failed is taken again once
// the controllers restart; any other is taken again only once the versions change. A node shut down moves no more. It
// requires levelmu held.
func (n *Node) judge() {
	now, unseen := n.unseen()
	if !unseen {
		return
	}
	n.mu.Lock()
	res := n.res
	n.mu.Unlock()
	pl, at := res.Platform(), res.Bundle()
	match := fw.Matching(&pl.Hardware, pl.Bundles, now)
	switch {
	case !states(pl.Bundles), len(match) == 1 && match[0] == at:
		n.took(now, nil)
	case len(match) != 1:
		n.took(now, heldRow(now, unstated))
	default:
		to, err := n.cfg.Level(match[0])
		if err == nil {
			err = n.moveTo(to, false)
		}
		switch {
		case err == nil:
			n.took(now, nil)
		case errors.Is(err, errShutdown):
		case errors.Is(err, errCrashed):
			n.log("self-levelling failed: the controllers crashed; it is taken again once they restart")
			n.stays(heldRow(now, unmoved))
		default:
			n.log("self-levelling failed")
			n.took(now, heldRow(now, unmoved))
		}
	}
}

// placed takes the active versions the node's machine holds as those it has taken into account, at the level an
// operator's act has just moved it to. It requires levelmu held.
func (n *Node) placed() {
	n.mu.Lock()
	mo, res := n.model, n.res
	n.mu.Unlock()
	now, pl := mo.actives(), res.Platform()
	if match := fw.Matching(&pl.Hardware, pl.Bundles, now); !states(pl.Bundles) ||
		len(match) == 1 && match[0] == res.Bundle() {
		n.took(now, nil)
		return
	}
	n.took(now, heldRow(now, unstated))
}

// took makes now the active versions the node has taken into account, and row what says why it runs at a bundle that does not
// state them, nil where it does.
func (n *Node) took(now map[fw.Slot]string, row *operator.Unvalidated) {
	n.mu.Lock()
	n.seen, n.held = now, row
	n.mu.Unlock()
	crashPoint(n.index, "self-levelled")
}

// stays has row say why the node runs at a bundle that does not state the versions the machine holds, without taking them into
// account, so that they are judged again.
func (n *Node) stays(row *operator.Unvalidated) {
	n.mu.Lock()
	n.held = row
	n.mu.Unlock()
	crashPoint(n.index, "self-levelled")
}

// restarted wakes the watch after a restart, to take again a move a crash failed.
func (n *Node) restarted() {
	if !n.levels {
		return
	}
	select {
	case n.retry <- struct{}{}:
	default:
	}
}

// states says whether any of bundles states a version, which a tree with none has nothing to match its machine against.
func states(bundles map[string]platform.Bundle) bool {
	for _, b := range bundles {
		if len(b.Components) > 0 {
			return true
		}
	}
	return false
}

// Why a node runs at a bundle that does not state the firmware its machine holds.
const (
	unstated = "no capture was taken in this combination"
	unmoved  = "the move to the bundle that states this combination failed"
)

// heldRow says why for versions, each named as the operator reads it: "<component>.<firmware> <version>", sorted.
func heldRow(versions map[fw.Slot]string, why string) *operator.Unvalidated {
	var out []string
	for s, v := range versions {
		out = append(out, s.Component+"."+s.Firmware+" "+v)
	}
	slices.Sort(out)
	return &operator.Unvalidated{Controller: "node", Key: strings.Join(out, ", "), Why: why}
}
