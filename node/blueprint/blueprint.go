// SPDX-License-Identifier: BSD-3-Clause

// Package blueprint says what a node is made from: a start that admission resolved, its platform and the capture it serves,
// turned into a machine and the controllers of a life over it. How the node runs them is package node's: its lives and their
// crashes, its sockets, its moves between levels and the acts of its operator. What status says of what a node was bound to
// is in files of its own, beside what it reads: status.go, and status_ipmi.go for the rows of IPMI.
//
// It goes in three steps. Of derives a Blueprint, which the nodes of one start share. Blueprint.Model makes one node's own of
// it: its machine, which outlives every crash of a controller. Compose makes the controllers of one life of the node, over its
// model or, for a node that replays, over none, and what the node serves beside them.
//
// Whatever a platform, a family's profile or a set states that its capture or its machine cannot bear is refused in one of the
// three, as admission refuses a start, for a ModelError where it is the model's.
package blueprint

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
)

// Blueprint is what a platform and its capture give every node of a start alike. Nothing changes it once it is made, so the
// nodes share it.
type Blueprint struct {
	Computer string       // the computer the BMC powers; "" for none
	Host     machine.Host // that computer, as the machine runs it
	Hosted   bool         // that computer has a host, which a backend may run

	pl      *platform.Platform
	bundle  string             // the bundle of the platform tree the start is at
	derived generate.Derived   // from the capture as it was captured, under no node's identity
	writing controller.Binding // what the binding writes, on the profile's forms
	systems map[string]string  // the computer each system resource stands for, by its path
	classes map[controller.Place]controller.WriteRule
	// hostPower is the computer's power as the capture showed it, rendered as a request names it; taken is when the capture
	// was taken.
	hostPower string
	taken     time.Time
	keysOnce  sync.Once
	keys      map[answerer.ID][]machine.Key // by the controller whose bodies show them
}

// inputsOf is what a start r, its capture as t serves it, gives to derive a machine from.
func inputsOf(r *admission.Resolved, t *recorded.Tree) generate.Inputs {
	var rs []generate.Resource
	for r := range t.Store().Lent() {
		if r.Defect != "" {
			continue
		}
		rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
	}
	var dark []string
	for _, x := range r.Relays() {
		if !x.Answered {
			dark = append(dark, x.ID)
		}
	}
	return generate.Inputs{Resources: rs, Platform: r.Platform(), Aliases: r.Table().Rules[r.Store().Family()].Aliases,
		Dark: dark}
}

// Of derives the blueprint of the start r, whose capture t is as it was captured. classes are where the BMC lands a write to
// each property that the family's data classifies.
func Of(r *admission.Resolved, t *recorded.Tree, classes map[controller.Place]controller.WriteRule) (*Blueprint, error) {
	pl := r.Platform()
	if _, ok := pl.Sets[string(answerer.BMC)]; !ok || slices.ContainsFunc(answeredRelays(r), func(x admission.Relay) bool {
		return pl.Sets[x.ID] == nil
	}) {
		return nil, modelRefused(stepSets, nil)
	}
	d, err := generate.Derive(inputsOf(r, t))
	if err != nil {
		return nil, modelRefused(stepDerive, err)
	}
	identify := pl.Sets[string(answerer.BMC)].IPMI
	d.Binding.Rows = slices.DeleteFunc(d.Binding.Rows, func(r generate.Row) bool { return identifies(identify, t, r) })
	partial := slices.ContainsFunc(r.Relays(), func(x admission.Relay) bool { return !x.Answered })
	if err := placement.Prove(pl.Placement, t, partial, func(path, pointer string) bool {
		return slices.ContainsFunc(d.Binding.Rows, func(r generate.Row) bool {
			return t.Kept(r.Path) == path && r.Pointer == pointer
		})
	}); err != nil {
		return nil, modelRefused(stepPlaces, err)
	}
	computer := pl.Hardware.Wiring[string(answerer.BMC)].Power
	bp := &Blueprint{pl: pl, bundle: r.Bundle(), derived: d, Computer: computer, systems: d.Systems, classes: classes,
		taken:   r.Taken(),
		writing: d.Binding.Bind(r.Profile().Profile, func(path string) string { return string(t.Owner(path)) })}
	bp.Host, bp.Hosted = d.Hosts[computer]
	if key := machine.Region(computer, machine.PowerRegion); computer != "" {
		bp.hostPower = controller.Rendered(key, d.Values[key].Text)
	}
	return bp, nil
}

// ownOf are the resources of the start r whose bodies t serves under an identity of its own.
func ownOf(r *admission.Resolved, t *recorded.Tree) []generate.Resource {
	if t.Store() == recorded.Store(r.Store()) {
		return nil
	}
	captured := slices.Collect(r.Store().Lent())
	var own []generate.Resource
	i := 0
	for x := range t.Store().Lent() { // the capture's, in its order
		if !bytes.Equal(x.Body, captured[i].Body) {
			own = append(own, generate.Resource{Path: x.Path, Body: x.Body, Controller: string(x.Controller)})
		}
		i++
	}
	return own
}

// identifies says whether r is the state that the capture alone gives an indicator at the place where set, the BMC's, has IPMI
// show the identify state, which takes that row's place.
func identifies(set *platform.IPMI, t *recorded.Tree, r generate.Row) bool {
	if set == nil || set.Identify == nil || r.Rule != generate.StateRule || r.Pointer != "/IndicatorLED" {
		return false
	}
	at := placeOf(&set.Identify.At)
	return controller.Place{Path: r.Path, Pointer: r.Pointer} == controller.Place{Path: t.Kept(at.Path), Pointer: at.Pointer}
}

// ShownKeys are the machine keys the bodies of controller id show, which the rows of a stale surface compare for it: each
// row's key, and the absent and dark faults of each part a row shows the presence of.
func (bp *Blueprint) ShownKeys(id answerer.ID) []machine.Key {
	bp.keysOnce.Do(func() {
		sets := map[answerer.ID]map[machine.Key]bool{}
		for _, r := range bp.derived.Binding.Rows {
			c := answerer.ID(r.Controller)
			set := sets[c]
			if set == nil {
				set = map[machine.Key]bool{}
				sets[c] = set
			}
			if part, ok := r.Source.Part(); ok {
				set[machine.Faulted(part, machine.FaultAbsent)], set[machine.Faulted(part, machine.FaultDark)] = true, true
			} else if k, ok := r.Source.Key(); ok {
				set[k] = true
			}
		}
		bp.keys = map[answerer.ID][]machine.Key{}
		for c, set := range sets {
			bp.keys[c] = slices.Sorted(maps.Keys(set))
		}
	})
	return bp.keys[id]
}
