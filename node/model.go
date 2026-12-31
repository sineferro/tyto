// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/node/blueprint"
)

// model is what a modelled node runs across its lives: its machine, and what of its making the node acts on or shows.
type model struct {
	made     *blueprint.Model
	m        *machine.Core
	beliefs  map[answerer.ID]*belief.Machine // the controllers that desync, each over the machine as it believes it
	b        generate.Binding
	pl       *platform.Platform
	tree     string       // the path of the platform tree in its roost
	bundle   string       // the bundle of the platform tree that the model is of
	computer string       // the computer the BMC powers; "" for none
	host     machine.Host // that computer, as the machine runs it
	hosted   bool         // that computer has a host, which a backend may run
	ids      atomic.Int64 // the ids of the armed and deferred entries of every controller

	digesting sync.Once
	digests   digests // once digesting is done

	facts map[string]string // what the host's guest is told of the machine beside its state; nil where it has no port for it
}

// modelOf is the model of the node as the start r has it, its capture as t serves it, made from bp. What the node's controllers
// attest with outlives the model, with the state that the first of its machines started in.
func (n *Node) modelOf(bp *blueprint.Blueprint, r *admission.Resolved, t *recorded.Tree) (*model, error) {
	mo := &model{pl: r.Platform(), tree: r.Tree(), bundle: r.Bundle(), computer: bp.Computer, host: bp.Host, hosted: bp.Hosted}
	made, err := bp.Model(r, t, blueprint.Settings{Clock: n.clk, Index: n.index, Seed: n.cfg.Seed, Ledger: n.ledger,
		Attesting: n.att, NextID: func() int { return int(mo.ids.Add(1)) }, Numbers: n.cfg.numbers,
		AlarmsOff: n.cfg.AlarmsOff})
	if err != nil {
		return nil, err
	}
	mo.made, mo.m, mo.beliefs, mo.b = made, made.Machine, made.Beliefs, made.Binding
	if h := n.cfg.Host; h != nil && h.StatePort {
		mo.facts = hostFacts(mo.pl, mo.computer, h.Slots)
	}
	return mo, nil
}

// making is what the node's lives are composed on, nil for a node that replays.
func (mo *model) making() *blueprint.Model {
	if mo == nil {
		return nil
	}
	return mo.made
}

// dark says whether a part holding the own image of controller id is dark, which leaves it answering nothing.
func (mo *model) dark(id answerer.ID) bool {
	view := mo.m.View()
	return slices.ContainsFunc(fw.Own(&mo.pl.Hardware, string(id)), func(part string) bool {
		_, dark := view.Value(statekey.Faulted(part, statekey.FaultDark))
		return dark
	})
}

// The bounds on the copy a stale surface keeps, beside the views, which the machine holds already: the report entries it
// takes samples of, and the bytes of each value. An entry past either answers from the key it reports on, as the copy
// holds it, with its captured stamp.
const (
	maxSamples    = 1 << 14
	maxSampleText = 4 << 10
)

// samplesOf are the samples a surface's copy keeps of held, the most it may and each within its bytes.
func samplesOf(held []controller.ReportValue) map[string]controller.Sample {
	samples := map[string]controller.Sample{}
	for _, h := range held {
		if len(samples) < maxSamples && len(h.Value.Text) <= maxSampleText {
			samples[h.ID] = controller.Sample{Value: h.Value, At: h.Shown}
		}
	}
	return samples
}

// freeze is how a stale surface takes its copy as it goes stale: the view the exposing controller answers on, that of each
// relayed controller that keeps a view of its own, the metric report entries of every controller as they stand, and what
// each of controllers holds of its own. The views lie over one truth, read after every belief and every controller, so that
// the machine in the copy is of one instant. A surface calls it with its own locked, which a reset does in its controller's
// turn to write: so it takes no such turn, and a write under way may be in the copy in part.
func (mo *model) freeze(clk clock.Clock, reps map[answerer.ID]*controller.Reports,
	controllers func() map[string]*controller.Sim) func() *controller.Frozen {
	return func() *controller.Frozen {
		memories := map[string]*controller.Memory{}
		for id, c := range controllers() {
			memories[id] = c.Memory()
		}
		var held []controller.ReportValue
		for _, id := range slices.Sorted(maps.Keys(reps)) {
			if reps[id] != nil {
				held = append(held, reps[id].Held()...)
			}
		}
		copied := &controller.Copy{Memories: memories, Samples: samplesOf(held)}
		beliefs := map[answerer.ID]belief.Beliefs{}
		for id, b := range mo.beliefs {
			beliefs[id] = b.Beliefs()
		}
		truth := mo.m.View()
		view := func(id answerer.ID) controller.View {
			return controller.View{Machine: beliefs[id].Over(controller.Ongoing(truth, clk)), Copy: copied}
		}
		f := &controller.Frozen{At: truth.Now(), Own: view(answerer.BMC), Relayed: map[string]controller.View{}}
		for id := range beliefs {
			if id != answerer.BMC {
				f.Relayed[string(id)] = view(id)
			}
		}
		return f
	}
}

// raise makes every id handed out after past top, as one restored entry holds.
func (mo *model) raise(top int) {
	for {
		if cur := mo.ids.Load(); cur >= int64(top) || mo.ids.CompareAndSwap(cur, int64(top)) {
			return
		}
	}
}

// bootTime is how long controller id boots after its reset, as the platform states it or by default.
func (mo *model) bootTime(id answerer.ID) time.Duration {
	return generate.BootTime(&mo.pl.Hardware, string(id))
}
