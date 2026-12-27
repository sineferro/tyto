// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/operator/graph"
)

// machineStructure is what the node's machine is made of and its state, for the operator.
func (n *Node) machineStructure() operator.MachineStructure {
	mo, life := n.living()
	return operator.MachineStructure{MachineState: n.stateOf(mo, life), Structure: structureOf(mo.pl)}
}

// machinePresentation is how the node's machine is shown, for the operator.
func (n *Node) machinePresentation() operator.MachinePresentation {
	mo, life := n.living()
	p := n.presentationOf(mo)
	p.Life = life
	p.StructureDigest, p.PresentationDigest = n.digestsOf(mo)
	return p
}

// questioned is the node's machine as a question finds it. Nothing of it is held.
func (n *Node) questioned() graph.Machine {
	mo, life := n.living()
	in, state := n.heldBy(mo)
	return graph.Machine{Moment: operator.Moment{Life: life, Seq: in.Seq(), Now: in.Now()},
		Structure: structureOf(mo.pl), State: state,
		Owner:        func(key string) string { return ownerOf(&mo.pl.Hardware, statekey.Key(key)) },
		Digests:      func() (string, string) { return n.digestsOf(mo) },
		Presentation: func() operator.MachinePresentation { return n.presentationOf(mo) }}
}

// ask answers a question about the node's machine, for the operator.
func (n *Node) ask(ctx context.Context, text, operation string, variables map[string]any) (json.RawMessage, operator.Moment,
	error) {
	m := n.questioned()
	data, err := graph.Ask(ctx, m, text, operation, variables)
	return data, m.Moment, err
}

// digests are those of a model's structure and presentation, made when they are first asked for: neither changes with it.
type digests struct{ structure, presentation string }

func (n *Node) digestsOf(mo *model) (structure, presentation string) {
	mo.digesting.Do(func() { mo.digests = digests{digestOf(structureOf(mo.pl)), digestOf(n.presentationOf(mo))} })
	return mo.digests.structure, mo.digests.presentation
}

func digestOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic("node: a machine's description that JSON cannot hold")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// rowsOf is a row for each entry of all, in the order of their names.
func rowsOf[A, B any](all map[string]A, row func(name string, a A) B) []B {
	var out []B
	for _, name := range slices.Sorted(maps.Keys(all)) {
		out = append(out, row(name, all[name]))
	}
	return out
}

// structureOf is what the hardware and the topology of pl say, which are those of every bundle.
func structureOf(pl *platform.Platform) operator.Structure {
	hw := &pl.Hardware
	from := map[string]string{}
	for _, j := range pl.Topology.Joins {
		from[j.To] = j.From
	}
	return operator.Structure{
		Computers: rowsOf(hw.Computers, func(id string, _ platform.Computer) operator.StructureComputer {
			return operator.StructureComputer{Computer: id}
		}),
		Controllers: rowsOf(pl.Topology.Controllers, func(id string, _ platform.Controller) operator.StructureController {
			return operator.StructureController{Controller: id, Computer: hw.Wiring[id].Power, From: from[id]}
		}),
		Components: rowsOf(hw.Components, func(id string, c platform.Component) operator.StructureComponent {
			return operator.StructureComponent{Component: id, Kind: c.Kind, Class: c.Class, Board: c.Board,
				Parent: hw.Statechart[id].Parent, Firmware: slices.Sorted(slices.Values(c.Firmware)),
				Choices: rowsOf(c.Choices, func(name string, c platform.Choice) operator.StructureChoice {
					return operator.StructureChoice{Choice: name, Values: c.Values}
				})}
		}),
		Links: rowsOf(hw.Links, func(id string, l platform.Link) operator.StructureLink {
			return operator.StructureLink{Component: id, Width: l.Width}
		}),
		Power: rowsOf(hw.Power.Sources, func(id string, s platform.PowerSource) operator.StructureSource {
			feeds := slices.AppendSeq([]string{}, slices.Values(hw.Power.Graph[id])) // [] and not null where there are none
			slices.Sort(feeds)
			return operator.StructureSource{Source: id, External: s.External, Feeds: feeds}
		}),
		Signals: rowsOf(hw.Signals, func(id string, s platform.Signal) operator.StructureSignal {
			return operator.StructureSignal{Signal: id, Owner: ownerOf(hw, statekey.Quantity(id)),
				Kind: string(s.Kind), Input: s.Input}
		}),
	}
}

// presentationOf is how mo is shown, with no digest and of no life. The firmware of an emulated controller shows what it does,
// which the node does not know.
func (n *Node) presentationOf(mo *model) operator.MachinePresentation {
	p := operator.MachinePresentation{PCI: rowsOf(mo.pl.PCI, layoutOf)}
	for _, x := range mo.made.Places() {
		if n.emulatedOf(answerer.ID(x.Controller)) == nil {
			p.Redfish = append(p.Redfish, operator.RedfishPlace{Controller: x.Controller, Path: x.Path, Pointer: x.Pointer,
				Key: x.Key.String(), Owner: ownerOf(&mo.pl.Hardware, x.Key)})
		}
	}
	if n.emulatedOf(answerer.BMC) == nil {
		for _, x := range mo.made.Sensors() {
			p.IPMI = append(p.IPMI, operator.IPMISensor{Controller: string(answerer.BMC), Sensor: int(x.ID.Number),
				LUN: int(x.ID.LUN), Name: x.Name, Key: x.Key.String(), Owner: ownerOf(&mo.pl.Hardware, x.Key)})
		}
	}
	return p
}

// layoutOf is the PCI functions of computer, of which a bridge comes before what is behind it.
func layoutOf(computer string, l *platform.PCILayout) operator.PCILayout {
	fs := slices.SortedFunc(slices.Values(l.Functions), func(a, b platform.PCIFunction) int {
		return a.Address.Compare(b.Address)
	})
	behind := map[string][]string{}
	rows := make([]operator.PCIFunction, len(fs))
	for i, f := range fs {
		r := operator.PCIFunction{Address: f.Address.String(), Component: f.Part, Class: f.Class.String(), ID: f.ID.String()}
		if f.Parent != nil {
			r.Parent = f.Parent.String()
			behind[r.Parent] = append(behind[r.Parent], r.Address)
		}
		if f.Root != nil {
			r.Root = f.Root.String()
		}
		if f.Secondary != nil {
			r.Bus = f.Secondary.String()
		}
		rows[i] = r
	}
	for i := range rows {
		rows[i].Behind = behind[rows[i].Address]
	}
	return operator.PCILayout{Computer: computer, Functions: rows}
}

// ownerOf is what hw has that k is of, a computer or a part, or the node, and "" for a key of none of them, as of a reading that
// has its place for a name.
func ownerOf(hw *platform.Hardware, k statekey.Key) string {
	p := k.Parts()
	id, _, _ := strings.Cut(cmp.Or(p.Owner, p.Name), ".") // a signal and a number of a part begin with what they are of
	_, computer := hw.Computers[id]
	if _, part := hw.Components[id]; part || computer || id == statekey.UnitPower.Owner() {
		return id
	}
	return ""
}
