// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// ChoicePlace is where a controller shows a choice of a component: the active value at Active, and what is staged, or else the
// active one, at Staged. Either is zero where no body shows it, as an action's parameter.
type ChoicePlace struct {
	Component, Choice string
	Active, Staged    controller.Place
}

// choices is the choices capability: each choice as the places that write it take it. A write that sets several is one act of
// the machine, so that all of them are staged or none.
type choices struct{ places []*choice }

// choice is one place that writes a choice, and where the controller shows its values.
type choice struct {
	ChoicePlace
	at     controller.Place
	values []string
	// The values are true and false as JSON has them, not strings, in what a write sets and in what each place shows.
	written, active, staged bool
}

// ChoicePlaces are where the controller of ctx shows each choice of c. It reads the context's source, system and hardware.
func ChoicePlaces(ctx Context, c *platform.Choices) ([]ChoicePlace, error) {
	cs, err := choicesOf(&building{ctx: ctx}, c)
	if err != nil {
		return nil, err
	}
	out := make([]ChoicePlace, len(cs.places))
	for i, p := range cs.places {
		out[i] = p.ChoicePlace
	}
	return out, nil
}

func buildChoices(s *Set, b *building, caps platform.Capabilities) error {
	cs, err := choicesOf(b, caps.Choices)
	if err != nil {
		return err
	}
	for _, c := range cs.places {
		if answered(s, b, c.at.Path) {
			return ErrConfig
		}
		// The resource that a PATCH writes is claimed, and judged beside every other; an action answers for its whole body.
		if c.Active != c.at && caps.MachineActs != nil {
			for _, a := range caps.MachineActs.Acts {
				if path, err := b.resolved(a.Path); err != nil || path == c.at.Path {
					return ErrConfig
				}
			}
		}
		s.owners[c.at] = c
	}
	s.parts = append(s.parts, cs)
	return nil
}

// answered says whether the controller answers a POST of the action at path by itself, before any capability is asked: a reset
// of a system or of a manager, one that takes an image, and the clearing of a log that it grows.
func answered(s *Set, b *building, path string) bool {
	return strings.HasSuffix(path, resetAction) || strings.HasSuffix(path, "/Actions/Manager.Reset") ||
		controller.TakesImages(b.ctx.Source, path) || slices.ContainsFunc(s.logs, func(l controller.EventLog) bool {
		return path == l.Service+"/Actions/LogService.ClearLog"
	})
}

func choicesOf(b *building, c *platform.Choices) (*choices, error) {
	cs := &choices{}
	if b.ctx.Hardware == nil {
		return nil, ErrConfig
	}
	of := map[controller.Place]string{} // the choice that each place is of
	for _, p := range c.Places {
		part, name, _ := strings.Cut(p.Choice, ".")
		ch := &choice{ChoicePlace: ChoicePlace{Component: part, Choice: name},
			values: b.ctx.Hardware.Components[part].Choices[name].Values}
		var ok bool
		if ch.at, ok = b.placeOf(p.At); !ok || len(ch.values) == 0 {
			return nil, ErrConfig
		}
		if strings.Contains(ch.at.Path, "/Actions/") {
			ch.written = ch.truths()
		} else {
			res, _ := b.ctx.Source.Captured(ch.at.Path)
			if ch.written, ok = ch.spelt(b, ch.at); !ok || allowed(res.Header) && !controller.Allows(res.Header, "PATCH") {
				return nil, ErrConfig
			}
			ch.Active, ch.active = ch.at, ch.written
		}
		if p.Pending != "" {
			ch.Staged, _ = b.placeOf(p.Pending) // one that is none is captured nowhere
			if ch.staged, ok = ch.spelt(b, ch.Staged); !ok {
				return nil, ErrConfig
			}
		}
		for _, at := range []controller.Place{ch.at, ch.Staged} {
			if was := of[at]; at != (controller.Place{}) && was != "" && was != p.Choice {
				return nil, ErrConfig
			}
			of[at] = p.Choice
		}
		cs.places = append(cs.places, ch)
	}
	return cs, nil
}

// placeOf is the place that a set writes as `<path>#<pointer>`.
func (b *building) placeOf(at string) (controller.Place, bool) {
	path, pointer, _ := strings.Cut(at, "#")
	path, err := b.resolved(path)
	return controller.Place{Path: path, Pointer: pointer}, err == nil
}

// truths says whether the choice is between true and false.
func (c *choice) truths() bool {
	return !slices.ContainsFunc(c.values, func(v string) bool { return v != "true" && v != "false" })
}

// spelt says whether the capture has at hold true or false as JSON has them, and whether it holds there what can show c.
func (c *choice) spelt(b *building, at controller.Place) (truth, ok bool) {
	res, captured := b.ctx.Source.Captured(at.Path)
	if !captured || res.Status/100 != 2 || len(res.Body) > maxBody {
		return false, false
	}
	v, err := jsondoc.Locate(res.Body, at.Pointer)
	if err != nil {
		return false, false
	}
	switch controller.JSONKind(res.Body[v.Start:v.End]) {
	case '"':
		return false, true
	case 'b':
		return true, c.truths()
	case 'n':
		return c.truths(), true
	}
	return false, false
}

func (cs *choices) claims() []controller.Place {
	var out []controller.Place
	for _, c := range cs.places {
		for _, at := range []controller.Place{c.Active, c.Staged} {
			if at != (controller.Place{}) {
				out = append(out, at)
			}
		}
	}
	return out
}

func (cs *choices) properties(out map[controller.Place]controller.WriteRule) {
	for _, c := range cs.places {
		if c.Active == c.at {
			out[c.at] = controller.WriteRule{Class: controller.WriteBound}
		}
	}
}

func (cs *choices) shown(path string, snap machine.Instant) []controller.Property {
	var out []controller.Property
	for _, c := range cs.places {
		active := text(snap, statekey.Slot(c.Component, c.Choice, statekey.Active))
		staged := text(snap, statekey.Slot(c.Component, c.Choice, statekey.Pending))
		if staged == "" {
			staged = active
		}
		show := func(at controller.Place, v string, truth bool) {
			if at.Path != path || v == "" {
				return
			}
			lit := quoted(v)
			if truth {
				lit = json.RawMessage(v)
			}
			out = append(out, controller.Property{Pointer: at.Pointer, Value: lit})
		}
		if c.Active != c.Staged {
			show(c.Active, active, c.active)
		}
		show(c.Staged, staged, c.staged)
	}
	return out
}

// action takes a POST of an action that writes choices: its body holds parameters that are theirs, and nothing else.
func (cs *choices) action(path string, props []controller.Property) controller.ActionOutcome {
	at := map[string]*choice{}
	for _, c := range cs.places {
		if c.at.Path == path && c.Active != c.at {
			at[c.at.Pointer] = c
		}
	}
	if len(at) == 0 {
		return controller.ActionOutcome{}
	}
	var set []*choice
	for _, p := range props {
		if at[p.Pointer] == nil {
			return controller.ActionOutcome{Verdict: controller.Malformed}
		}
		set = append(set, at[p.Pointer])
	}
	if len(set) == 0 {
		return controller.ActionOutcome{Verdict: controller.Malformed}
	}
	for i, p := range props {
		if v := set[i].check(p); v != controller.Passed {
			return controller.ActionOutcome{Verdict: v, Property: strings.TrimPrefix(p.Pointer, "/")}
		}
	}
	return controller.ActionOutcome{Verdict: controller.Passed, Act: choosing(set, props)}
}

func (c *choice) check(p controller.Property) controller.Verdict {
	v, isString := unquoted(p.Value)
	switch {
	case isString == c.written, !isString && v != "true" && v != "false":
		return controller.TypeError
	case !slices.Contains(c.values, v):
		return controller.NotInList
	}
	return controller.Passed
}

func (c *choice) act(props []controller.Property, _ machine.Instant) machine.Act {
	return choosing([]*choice{c}, props)
}

// choosing is the act that stages in each of set the value that the property of props beside it gives.
func choosing(set []*choice, props []controller.Property) machine.Act {
	all := make([]machine.Choose, len(set))
	for i, c := range set {
		v, _ := unquoted(props[i].Value)
		all[i] = machine.Choose{Component: c.Component, Choice: c.Choice, Slot: statekey.Pending, Value: v}
	}
	if len(all) == 1 {
		return all[0]
	}
	return machine.ChooseAll{Choices: all}
}
