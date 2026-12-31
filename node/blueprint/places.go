// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"maps"
	"slices"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/ingest/recorded"
)

// Place is a place of a controller's bodies, and a key of the machine that it shows.
type Place struct {
	controller.Place
	Controller string
	Key        statekey.Key
}

// Sensor is a sensor of the BMC's IPMI by its id and its name, and a key of the machine that it reads.
type Sensor struct {
	ID   ipmi.SensorID
	Name string
	Key  statekey.Key
}

// Places are the places at which the controllers show the machine, in their order, with one for each key of a place that shows
// several. The boot request, the media, the network links and the settings of a computer, which capabilities show, are not among
// them.
func (bp *Blueprint) Places() []Place {
	out := slices.Clone(bp.chosen)
	for _, r := range bp.derived.Binding.Rows {
		for _, k := range bp.keysAt(r) {
			out = append(out, Place{controller.Place{Path: r.Path, Pointer: r.Pointer}, r.Controller, k})
		}
	}
	slices.SortFunc(out, func(a, b Place) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Pointer, b.Pointer), cmp.Compare(a.Key, b.Key))
	})
	return slices.Compact(out)
}

// keysAt are the keys that the place of r shows: that of the row, the active value beside a staged one, what takes away a part
// whose presence it shows, and the limits that give a sensor its health.
func (bp *Blueprint) keysAt(r quantity.Row) []statekey.Key {
	if part, ok := r.Source.Part(); ok {
		return presence(part)
	}
	if id, ok := binding.LimitedSignal(string(r.Source)); ok {
		rule, _ := bp.pl.Hardware.LimitsOf(id)
		var out []statekey.Key
		for _, l := range rule.Stated() {
			out = append(out, statekey.Limit(id, l.Limit))
		}
		return out
	}
	k, ok := r.Source.Key()
	if !ok {
		return nil
	}
	if active := bp.derived.Binding.Unstaged(k); active != "" {
		return []statekey.Key{k, active}
	}
	return []statekey.Key{k}
}

func presence(part string) []statekey.Key {
	return []statekey.Key{statekey.Faulted(part, statekey.FaultAbsent), statekey.Faulted(part, statekey.FaultDark)}
}

// chosenAt are the places of the choices, as t answers them.
func chosenAt(t *recorded.Tree, places []capability.ChoicePlace) []Place {
	var out []Place
	add := func(at controller.Place, p capability.ChoicePlace, slot string) {
		if at != (controller.Place{}) {
			out = append(out, Place{at, string(t.Owner(at.Path)), statekey.Slot(p.Component, p.Choice, slot)})
		}
	}
	for _, p := range places {
		add(p.Active, p, statekey.Active)
		add(p.Staged, p, statekey.Active)
		add(p.Staged, p, statekey.Pending)
	}
	return out
}

// Sensors are the sensors of the BMC's IPMI that read the machine, in the order of the records, with one for each key of a sensor
// that reads several.
func (bp *Blueprint) Sensors() []Sensor {
	set := bp.pl.Sets[string(answerer.BMC)].IPMI
	if set == nil {
		return nil
	}
	sdr, _ := set.Records() // which the composition of the node's controllers took
	var out []Sensor
	for _, r := range sdr {
		if r.Reading == nil || r.Reading.Source == "" {
			continue
		}
		source := quantity.Source(r.Reading.Source)
		k, _ := source.Key()
		keys := []statekey.Key{k}
		if part, ok := source.Part(); ok {
			keys = presence(part)
		}
		name := ""
		switch r := r.Record.(type) {
		case *records.Full:
			name = r.IDString
		case *records.Compact:
			name = r.IDString
		}
		for _, sensor := range records.Keys(r.Record) {
			id, _ := sensor.ID()
			for _, k := range keys {
				out = append(out, Sensor{id, name, k})
			}
		}
	}
	return out
}

// ShownKeys are the machine keys the bodies of controller id show, which the rows of a stale surface compare for it: those of
// every place but the choices'.
func (bp *Blueprint) ShownKeys(id answerer.ID) []statekey.Key {
	bp.keysOnce.Do(func() {
		sets := map[answerer.ID]map[statekey.Key]bool{}
		for _, r := range bp.derived.Binding.Rows {
			c := answerer.ID(r.Controller)
			if sets[c] == nil {
				sets[c] = map[statekey.Key]bool{}
			}
			for _, k := range bp.keysAt(r) {
				sets[c][k] = true
			}
		}
		bp.keys = map[answerer.ID][]statekey.Key{}
		for c, set := range sets {
			bp.keys[c] = slices.Sorted(maps.Keys(set))
		}
	})
	return bp.keys[id]
}
