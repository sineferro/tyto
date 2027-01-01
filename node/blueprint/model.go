// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/machine"
)

// Settings are what a node's model runs on that neither its platform nor its capture says.
type Settings struct {
	Clock     clock.Clock // the node's
	Index     int         // the node's number among its replicas
	Seed      []byte      // the node's, which the replicas share
	Ledger    *update.Ledger
	Attesting capability.Attesting    // with no Start until the node has had a model
	NextID    func() int              // the ids of the armed and deferred entries of every controller
	Numbers   map[statekey.Key]string // the numbers that the node starts with in place of those of its bodies
	AlarmsOff bool                    // every alarm of the platform starts turned off
}

// Model is the machine of one node, which is the hardware and outlives every crash of a controller, and the binding its
// controllers write through.
type Model struct {
	*Blueprint
	Machine   *machine.Core
	Beliefs   map[answerer.ID]*belief.Machine // the controllers that desync, each over the machine as it believes it
	Binding   generate.Binding                // the blueprint's, under the node's own identity
	Attesting capability.Attesting            // the settings', with the state that the node first started in

	unset  []profile.Sourced // the regions at their chart's start, no event or capture having set them
	ports  []string          // the ids of the network interfaces its system lists, which an act may name
	ledger *update.Ledger
	start  map[statekey.Key]string // the machine's state as the level starts it, which no later level's is
	unlike []generate.Difference   // between the healths of the capture and those that the machine started with

	// recorded are the signals whose limits are those of a record.
	recorded map[string]recordLimits

	tree   *recorded.Tree          // the capture as the node serves it
	stated map[statekey.Key]string // the settings' numbers

	ownOnce sync.Once
	own     map[answerer.ID][]Own // once ownOnce is done

	alarmsOff bool // the settings'

	renumbered atomic.Bool // whether the machine may hold a number of a place that it did not start with
}

// maxHistory is how many batches of events a machine keeps.
const maxHistory = 1 << 12

// Model builds the machine and binding of a node of the start r, its capture as t serves it, so that a replica's own identity
// is the state its machine starts in. Who takes the model stops its machine.
func (bp *Blueprint) Model(r *admission.Resolved, t *recorded.Tree, s Settings) (*Model, error) {
	pl := bp.pl
	d, err := bp.derived.With(ownOf(r, t))
	if err != nil {
		return nil, modelRefused(stepDerive, err)
	}
	placed := false
	if len(s.Numbers) > 0 {
		d.Values = maps.Clone(d.Values) // which nodes may share
		for k, text := range s.Numbers {
			if part, _, _ := k.Identity(); part != "" {
				d.Values[k] = machine.Value{Text: machine.WrittenAs(k, d.Values[k].Text, text), Validity: machine.Valid}
				continue
			}
			// It is held as one that was given later, or a node that takes a snapshot of this one would show its capture's.
			placed = true
			for _, at := range bp.KeysOf(k) {
				d.Values[at] = machine.Value{Text: machine.WrittenAs(at, d.Values[at].Text, text), Validity: machine.Valid}
				d.Values[machine.Renumbered(at)] = machine.Value{Validity: machine.Valid}
			}
		}
	}
	mo := &Model{Blueprint: bp, tree: t, Binding: d.Binding, Attesting: s.Attesting, ledger: s.Ledger, stated: s.Numbers,
		alarmsOff: s.AlarmsOff}
	mo.renumbered.Store(placed)
	mo.recorded = bp.recordLimits()
	derived := map[string]*machine.Derived{}
	for id, l := range mo.recorded {
		derived[id] = l.derived
	}
	cfg := machine.Config{SKU: pl.Hardware.SKU, Hardware: &pl.Hardware, State: d.Values, Clock: s.Clock,
		Seed: machineSeed(s.Seed, s.Index), Hosts: d.Hosts, Delays: d.Delays, History: maxHistory, Supplied: supplied(pl),
		PCI: trees(pl), Physics: pl.Physics, AlarmsOff: s.AlarmsOff, Kept: t.Kept,
		Ranges: rangesOf(pl.Sets[string(answerer.BMC)].IPMI), ThresholdsOf: string(answerer.BMC),
		Derived: derived}
	var untouched []statekey.Key
	if cfg.State, untouched, err = machine.Start(cfg, mo.Computer); err != nil {
		return nil, modelRefused(stepStart, err)
	}
	// Past the settling, whose own boot would take it.
	if pl.Sets[string(answerer.BMC)].Capabilities.BootOverride != nil {
		for k, v := range capability.BootStart(controller.Opaque(t.Source(answerer.BMC)), mo.System(), mo.Computer) {
			cfg.State[k] = machine.Value{Text: v, Validity: machine.Valid}
		}
	}
	if mo.Computer != "" {
		var collection string
		if n := pl.Sets[string(answerer.BMC)].Capabilities.NetworkLinks; n != nil {
			collection = n.Collection
		}
		mo.ports = capability.Ports(capability.Context{Source: controller.Opaque(t.Source(answerer.BMC)), System: mo.System(),
			Computer: mo.Computer}, collection)
	}
	mo.start = make(map[statekey.Key]string, len(cfg.State))
	for k, v := range cfg.State {
		mo.start[k] = v.Text
	}
	if mo.Attesting.Start == nil {
		mo.Attesting.Start = mo.start
	}
	for _, k := range untouched {
		mo.unset = append(mo.unset, profile.Sourced{Name: "start of " + k.String(), Value: cfg.State[k].Text,
			From: profile.Provisional})
	}
	if mo.Machine, err = machine.New(cfg); err != nil {
		return nil, modelRefused(stepMachine, err)
	}
	mo.unlike = d.Differences(mo.Machine.Unlike())
	if mo.Beliefs, err = mo.believers(s); err != nil {
		mo.Machine.Stop()
		return nil, modelRefused(stepBelief, err)
	}
	return mo, nil
}

// Parts are the numbers of the machine's parts as the capture has them.
func (bp *Blueprint) Parts() machine.Parts {
	return machine.PartsOf(&bp.pl.Hardware, bp.derived.Values)
}

// SharedBy is the key that has the number of k in the capture, where that is one number with another part's.
func (bp *Blueprint) SharedBy(k statekey.Key) (statekey.Key, bool) {
	return bp.derived.Binding.SharedBy(k)
}

// trees are the PCI functions of each computer that has a layout of them at the bundle.
func trees(pl *platform.Platform) []*machine.PCITree {
	var out []*machine.PCITree
	for _, computer := range slices.Sorted(maps.Keys(pl.PCI)) {
		out = append(out, machine.NewPCITree(computer, pl.PCI[computer].Functions))
	}
	return out
}

// supplied are the components a part played for an emulated controller is the configuration port of: it has to learn each
// time they get their power back.
func supplied(pl *platform.Platform) []string {
	var out []string
	for _, file := range pl.Emulation {
		for _, r := range file.Recipes {
			for _, x := range r.I2C {
				if x.Kind == platform.PartCPLDConfig {
					out = append(out, x.Of)
				}
			}
		}
	}
	return out
}

// believers are the wrappers of the machine for the controllers whose sets switch desync on, each with its own rules,
// drawing from the node's seed, and each hooked to the machine; they live as long as the node, so a controller built
// anew over one keeps what it held.
func (mo *Model) believers(s Settings) (map[answerer.ID]*belief.Machine, error) {
	out := map[answerer.ID]*belief.Machine{}
	for id, set := range mo.pl.Sets {
		d := set.Capabilities.Desync
		if d == nil {
			continue
		}
		b, err := belief.New(mo.Machine, belief.Config{ID: id, Computer: mo.pl.Hardware.Wiring[id].Power, Effects: d.Effects,
			Seed: framing.Seed(s.Seed, "desync", strconv.Itoa(s.Index)), Clock: s.Clock, Next: s.NextID})
		if err != nil {
			return nil, err
		}
		mo.Machine.Hook(id, b)
		out[answerer.ID(id)] = b
	}
	return out, nil
}

// machineSeed is the seed of a node's machine: its own for each node of the replicas' seed.
func machineSeed(seed []byte, index int) uint64 {
	sum := sha256.Sum256(framing.Message("machine", string(seed), strconv.Itoa(index)))
	return binary.BigEndian.Uint64(sum[:8])
}

// Ported says whether every network port that a names, if any, is one of the computer the BMC powers, which the system it
// serves lists.
func (mo *Model) Ported(a machine.Act) bool {
	listed := func(computer, port string) bool { return computer == mo.Computer && slices.Contains(mo.ports, port) }
	switch a := a.(type) {
	case machine.Cable:
		return listed(a.Computer, a.Port)
	case machine.PortLink:
		return listed(a.Computer, a.Port)
	case machine.Links:
		return !slices.ContainsFunc(a.Ports, func(p machine.PortLink) bool { return !listed(p.Computer, p.Port) })
	}
	return true
}

// reports are the metric report entries each controller of t, and each of relayed, refreshes from the machine, by
// controller.
func (mo *Model) reports(t *recorded.Tree, relayed []answerer.ID, clk clock.Clock) (
	map[answerer.ID]*controller.Reports, error) {
	by := map[answerer.ID][]controller.Entry{}
	for _, e := range mo.Binding.Entries() {
		path, _, _ := strings.Cut(e.ID, "#")
		c := t.Owner(path)
		by[c] = append(by[c], e)
	}
	out := map[answerer.ID]*controller.Reports{}
	for _, c := range append([]answerer.ID{answerer.BMC}, relayed...) {
		r, err := controller.NewReports(mo.Machine, clk, by[c])
		if err != nil {
			return nil, modelRefused(stepReports, err)
		}
		out[c] = r
	}
	return out, nil
}

// binding is the controllers' binding: each path's rows found under its kept form, and each report entry read from the
// reports of the controller that owns it.
func (mo *Model) binding(t *recorded.Tree, reps map[answerer.ID]*controller.Reports) controller.Binding {
	b := mo.writing
	b.At = func(path string) []controller.BoundProperty { return mo.writing.At(t.Kept(path)) }
	b.Kept = t.Kept
	b.Numbers = func(path string) []controller.BoundProperty { return mo.Unbound(t.Kept(path)) }
	b.Report = func(id string) (machine.Value, time.Time, bool) {
		path, _, _ := strings.Cut(id, "#")
		return reps[t.Owner(path)].Read(id)
	}
	return b
}

// machineFor is the machine controller id reads: the node's as the controller believes it where its set desyncs, else
// m, which is the node's machine, or its stand-in where the node has no model.
func (mo *Model) machineFor(id answerer.ID, m machine.Machine) machine.Machine {
	if mo != nil && mo.Beliefs[id] != nil {
		return mo.Beliefs[id]
	}
	return m
}

// viewFor is the view relayed controller id answers on, given the exposing controller's: the truth beneath it, or the
// controller's own view where its set desyncs.
func (mo *Model) viewFor(id answerer.ID) func(machine.Instant) machine.Instant {
	if mo != nil && mo.Beliefs[id] != nil {
		return func(machine.Instant) machine.Instant { return mo.Beliefs[id].View() }
	}
	return belief.Truth
}
