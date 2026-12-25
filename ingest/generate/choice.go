// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"maps"
	"slices"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
)

// Choosing is d with the choices of its hardware as the resources rs show them at places, beside what a stated row shows of
// them. A captured text that is no value of its choice is refused as a word that the machine has none for, and an empty one
// says nothing. Rows says which choices the capture shows no value of, so that each starts at its first.
func (d Derived) Choosing(rs []quantity.Resource, places []capability.ChoicePlace) (Derived, error) {
	b := d.Binding
	b.State, b.readings = maps.Clone(b.State), slices.Clip(b.readings)
	want := map[string]map[string]bool{}
	for _, p := range places {
		for _, at := range []controller.Place{p.Active, p.Staged} {
			if want[at.Path] == nil {
				want[at.Path] = map[string]bool{}
			}
			want[at.Path][at.Pointer] = true
		}
	}
	shown := map[controller.Place]string{}
	for _, r := range rs {
		if want[r.Path] == nil {
			continue
		}
		scalars, _ := quantity.Scalars(r, want[r.Path])
		for pointer := range want[r.Path] {
			if s, ok := scalars[pointer]; ok && s.Kind != 'n' && s.Text != "" {
				shown[controller.Place{Path: r.Path, Pointer: pointer}] = s.Text
			}
		}
	}
	read := func(at controller.Place, key statekey.Key) error {
		text, ok := shown[at]
		if !ok {
			return nil
		}
		return b.read(reading{key: key, path: at.Path, pointer: at.Pointer, text: text, index: choiceRow})
	}
	for _, p := range places {
		if p.Active == p.Staged {
			continue
		}
		if err := read(p.Active, statekey.Slot(p.Component, p.Choice, statekey.Active)); err != nil {
			return Derived{}, d.stated.Refused(err)
		}
	}
	for _, p := range places {
		key := statekey.Slot(p.Component, p.Choice, statekey.Pending)
		if active := statekey.Slot(p.Component, p.Choice, statekey.Active); p.Active == p.Staged && b.State[active] == "" {
			key = active // nothing else says which of the two the place shows
		}
		if err := read(p.Staged, key); err != nil {
			return Derived{}, d.stated.Refused(err)
		}
	}
	hw := &d.pl.Hardware
	for _, x := range b.readings {
		ch, ok := choiceAt(hw, x.key)
		if value, _ := x.word(); ok && x.text != "" && !slices.Contains(ch.Values, value) {
			return Derived{}, d.stated.Refused(b.refused(x, quantity.ErrWord))
		}
	}
	d.Binding, d.Values = b, valuesOf(b.initial(hw, d.pl.Bundle.Components))
	d.Binding.unstaged = map[statekey.Key]statekey.Key{}
	d.Rows = slices.Clip(d.Rows)
	for _, id := range slices.Sorted(maps.Keys(hw.Components)) {
		choices := hw.Components[id].Choices
		for _, name := range slices.Sorted(maps.Keys(choices)) {
			k := statekey.Slot(id, name, statekey.Active)
			d.Binding.unstaged[statekey.Slot(id, name, statekey.Pending)] = k
			if b.State[k] == "" {
				d.Rows = append(d.Rows, profile.Sourced{Name: "start of " + k.String(), Value: choices[name].Values[0],
					From: profile.Provisional})
			}
		}
	}
	return d, nil
}

// choiceAt is the choice of hw that k holds a value of, and whether it holds one.
func choiceAt(hw *platform.Hardware, k statekey.Key) (platform.Choice, bool) {
	p := k.Parts()
	ch, ok := hw.Components[p.Owner].Choices[p.Name]
	return ch, ok && p.Slot != statekey.Passed && ch.Holds(p.Slot)
}
