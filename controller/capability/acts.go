// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// machineActs are the forms a set states as machine acts: the value that names each act, by the action a POST takes it
// at, the place a PATCH of it sets, or for a form taken by the other method, the method, path and pointer. A form of a POST
// that holds nothing has no pointer and an empty value.
type machineActs struct {
	actions map[string]named
	places  map[controller.Place]named
	others  map[string]named
}

// named is the act each value names.
type named map[string]machine.Act

func buildMachineActs(s *Set, b *building, caps platform.Capabilities) error {
	m := &machineActs{actions: map[string]named{}, places: map[controller.Place]named{}, others: map[string]named{}}
	for _, a := range caps.MachineActs.Acts {
		path, err := b.resolved(a.Path)
		if err != nil {
			return err
		}
		of := computerOf(b.ctx.Systems, path)
		computer := cmp.Or(a.Computer, of)
		act := controller.ActOf(a.Act, computer)
		if computer == "" || of != "" && of != computer || act == nil {
			return ErrConfig
		}
		implied := (platform.MachineAct{Path: path}).Taken()
		// A method the capture's Allow excludes contradicts the capture, which is the BMC's word on what it takes.
		if res, ok := b.ctx.Source.Captured(path); a.Method != "" && ok && allowed(res.Header) &&
			!controller.Allows(res.Header, a.Method) {
			return ErrConfig
		}
		switch {
		case a.Taken() != implied:
			add(m.others, a.Taken()+" "+path+"#"+a.Pointer, a.Value, act)
		case implied == "POST":
			add(m.actions, path+"#"+a.Pointer, a.Value, act)
		default:
			add(m.places, controller.Place{Path: path, Pointer: a.Pointer}, a.Value, act)
		}
	}
	for pl, acts := range m.places {
		s.owners[pl] = &acts
	}
	s.parts = append(s.parts, m)
	s.acts = m
	return nil
}

// allowed says whether h holds an Allow.
func allowed(h []wire.Header) bool {
	return slices.ContainsFunc(h, func(x wire.Header) bool { return strings.EqualFold(x.Name, "Allow") })
}

func add[K comparable](by map[K]named, k K, value string, act machine.Act) {
	if by[k] == nil {
		by[k] = named{}
	}
	by[k][value] = act
}

// computerOf is the computer of the system path is at or under, "" for none.
func computerOf(systems map[string]string, path string) string {
	best := ""
	for sys := range systems {
		if (path == sys || strings.HasPrefix(path, sys+"/")) && len(sys) > len(best) {
			best = sys
		}
	}
	return systems[best]
}

func (m *machineActs) claims() []controller.Place {
	return slices.Collect(maps.Keys(m.places))
}

func (m *machineActs) properties(out map[controller.Place]controller.WriteRule) {
	for pl := range m.places {
		out[pl] = controller.WriteRule{Class: controller.WriteBound}
	}
}

func (*machineActs) shown(string, machine.Instant) []controller.Property { return nil }

// action takes a POST of a stated action whose body holds only the value that names its act, or nothing where the form states
// nothing; any other is left to the family, as where none is stated.
func (m *machineActs) action(path string, props []controller.Property) controller.ActionOutcome {
	return taken(m.actions, path, props)
}

// form takes a form stated by the method its path does not imply, of a body as action takes.
func (m *machineActs) form(method, path string, props []controller.Property) controller.ActionOutcome {
	return taken(m.others, method+" "+path, props)
}

func taken(acts map[string]named, form string, props []controller.Property) controller.ActionOutcome {
	var act machine.Act
	switch len(props) {
	case 0:
		act = acts[form+"#"][""]
	case 1:
		act = acts[form+"#"+props[0].Pointer].of(props[0])
	}
	if act != nil {
		return controller.ActionOutcome{Verdict: controller.Passed, Act: act}
	}
	return controller.ActionOutcome{}
}

// of is the act p's value names, nil for one that names none.
func (n named) of(p controller.Property) machine.Act {
	var v string
	if json.Unmarshal(p.Value, &v) != nil {
		return nil
	}
	return n[v]
}

// check passes a value that names an act, and refuses any other as not in the list of those that do.
func (n named) check(p controller.Property) controller.Verdict {
	if n.of(p) == nil {
		return controller.NotInList
	}
	return controller.Passed
}

func (n named) act(props []controller.Property, _ machine.Instant) machine.Act {
	if len(props) != 1 {
		return nil
	}
	return n.of(props[0])
}
