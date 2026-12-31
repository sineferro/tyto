// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/machine/fw"
)

// Errors Initial returns, each in fixed words.
var (
	// ErrPart is a row that shows the presence of a computer, which has none.
	ErrPart = errors.New("generate: a row shows the presence of a computer")
)

// entry is a captured firmware entry that relates to exactly one resource.
type entry struct {
	path, controller, related, version string
}

const (
	versionAt = "/Version"
	related0  = "/RelatedItem/0/@odata.id"
	related1  = "/RelatedItem/1/@odata.id"
)

// entries are the firmware entries of rs that give one non-empty version and relate to exactly one resource,
// named by one text id.
func entries(rs []quantity.Resource) []entry {
	var out []entry
	for _, r := range rs {
		if !mayHold(r.Body, "#SoftwareInventory.") {
			continue
		}
		f, err := jsondoc.Fields(r.Body, "/@odata.type", versionAt, "/RelatedItem", related0, related1)
		typ, v, rel := f["/@odata.type"], f[versionAt], f[related0]
		if err != nil || !strings.HasPrefix(typ.Text, "#SoftwareInventory.") || !v.IsText || v.Count != 1 ||
			v.Text == "" || !rel.IsText || rel.Count != 1 || f["/RelatedItem"].Count != 1 || f[related1].Count != 0 {
			continue
		}
		out = append(out, entry{path: r.Path, controller: r.Controller, related: rel.Text, version: v.Text})
	}
	return out
}

// Initial is b with the firmware rows hw allows added, and the machine's initial state for a node of hw: b's own, which
// holds each bound slot at its captured version, under the versions bundle gives. No firmware slot starts empty,
// whatever gives it, and no choice, nor is one staged that is the active one. b itself is never changed: a second call
// on the binding returned adds nothing, and one that fails returns none.
//
// A firmware row is added for each entry relating to a resource that a stated row ties to one part, and to no
// other, where the part has one firmware kind and no other entry relates to it: the entry's Version shows the
// part's active image. A row stated at that place stands instead; a stated row elsewhere that gives the slot
// another captured value is refused. A row binding a slot, stated or not, is refused unless the controller that
// answers its place is the one whose wiring flashes the slot: each controller reports only the slots it flashes. A choice is
// a setting that any controller may read, so a row of one may be at any place.
func (b Binding) Initial(hw *platform.Hardware, bundle map[string]string) (Binding, map[statekey.Key]string, error) {
	for _, r := range b.Rows {
		if part, ok := r.Source.Part(); ok {
			if _, computer := hw.Computers[part]; computer {
				return Binding{}, nil, ErrPart
			}
		}
	}
	next := b
	next.Rows, next.Overridden, next.State = slices.Clone(b.Rows), slices.Clone(b.Overridden), maps.Clone(b.State)
	next.readings = slices.Clip(b.readings)
	if err := next.firmware(hw, b.entries); err != nil {
		return Binding{}, nil, err
	}
	return next, next.initial(hw, bundle), nil
}

// initial is the state a machine of hw starts at under the versions bundle gives.
func (b Binding) initial(hw *platform.Hardware, bundle map[string]string) map[statekey.Key]string {
	slots := map[statekey.Key]bool{}
	for id, c := range hw.Components {
		for _, f := range c.Firmware {
			slots[statekey.Slot(id, f, statekey.Active)], slots[statekey.Slot(id, f, statekey.Pending)] = true, true
		}
		for name := range c.Choices {
			slots[statekey.Slot(id, name, statekey.Active)], slots[statekey.Slot(id, name, statekey.Pending)] = true, true
		}
	}
	out := map[statekey.Key]string{}
	put := func(k statekey.Key, v string) {
		if v != "" || !slots[k] {
			out[k] = v
		}
	}
	for k, v := range b.State {
		put(k, v)
	}
	for s, v := range fw.Versions(hw, bundle) {
		put(statekey.Slot(s.Component, s.Firmware, statekey.Active), v)
	}
	for id, c := range hw.Components {
		for name, ch := range c.Choices { // a body shows the active value as the staged one while none is staged
			pend := statekey.Slot(id, name, statekey.Pending)
			if out[pend] == cmp.Or(out[statekey.Slot(id, name, statekey.Active)], ch.Values[0]) {
				delete(out, pend)
			}
		}
	}
	return out
}

func (b *Binding) firmware(hw *platform.Hardware, es []entry) error {
	parts, rules := map[string]string{}, map[string]quantity.Placement{}
	for _, r := range b.Rows {
		if part, ok := r.Source.Part(); ok && r.Rule == quantity.StatedRule {
			if was, seen := parts[r.Path]; seen && was != part {
				part = ""
			}
			parts[r.Path] = part
		}
		rules[r.Place()] = r.Rule
	}
	relating := map[string]int{} // by part, the entries relating to it
	for _, e := range es {
		relating[parts[quantity.Linked(parts, e.related)]]++
	}
	for _, e := range es {
		part := parts[quantity.Linked(parts, e.related)]
		kinds := hw.Components[part].Firmware
		if len(kinds) != 1 || relating[part] != 1 {
			continue
		}
		key := statekey.Slot(part, kinds[0], statekey.Active)
		r := quantity.Row{Path: e.path, Pointer: versionAt, Controller: e.controller, Rule: quantity.FirmwareRule,
			Source: quantity.SourceOf(key), Form: binding.AsCaptured, Kind: quantity.Enum}
		switch rule, taken := rules[r.Place()]; {
		case rule == quantity.StatedRule:
			if !slices.Contains(b.Overridden, r) {
				b.Overridden = append(b.Overridden, r)
			}
			continue
		case taken:
			continue
		}
		if err := b.read(reading{key: key, path: e.path, pointer: versionAt, text: e.version, index: firmwareRow}); err != nil {
			return err
		}
		b.Rows = append(b.Rows, r)
	}
	b.sort()
	flasher := map[statekey.Key]string{}
	for ctl := range hw.Wiring {
		for _, s := range fw.Reported(hw, ctl) {
			for _, slot := range statekey.Slots {
				flasher[statekey.Slot(s.Component, s.Firmware, slot)] = ctl
			}
		}
	}
	for _, r := range b.Rows {
		k, _ := r.Source.Key()
		_, computer := hw.Computers[k.Owner()]
		if _, chosen := choiceAt(hw, k); chosen {
			continue
		}
		if ctl, ok := flasher[k]; k.Class() == statekey.SlotKey && !computer && (!ok || ctl != r.Controller) {
			return fmt.Errorf("generate: a row %w", quantity.ErrReported)
		}
	}
	return nil
}
