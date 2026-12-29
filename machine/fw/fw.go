// SPDX-License-Identifier: BSD-3-Clause

package fw

import (
	"maps"
	"path"
	"slices"

	"github.com/sineferro/roost/platform"
)

// The reset classes a firmware rule names.
const (
	HostReset       = "host-reset"
	DCCycle         = "dc-cycle"
	ACCycle         = "ac-cycle"
	ControllerReset = "controller-reset"
	None            = "none"
)

// Slot names one firmware kind of one component.
type Slot struct{ Component, Firmware string }

// Class is the reset class that realises a pending image of a component's firmware: the rule for the
// component's kind and class, else for its kind; "" when the hardware has neither.
func Class(hw *platform.Hardware, component, firmware string) string {
	r, _ := hw.FirmwareRule(component, firmware)
	return r.RealisedBy
}

// Own is the parts a controller flashes that hold its own image: those with firmware that only its own reset realises.
func Own(hw *platform.Hardware, controller string) []string {
	var out []string
	for _, s := range Reported(hw, controller) {
		if Class(hw, s.Component, s.Firmware) == ControllerReset && !slices.Contains(out, s.Component) {
			out = append(out, s.Component)
		}
	}
	return out
}

// Part is the component that controller id is, "" where the hardware has none: the one of its id, else the only one whose kind is
// its id, else the only one that holds its own image.
func Part(hw *platform.Hardware, id string) string {
	if _, named := hw.Components[id]; named {
		return id
	}
	var kind []string
	for name, c := range hw.Components {
		if c.Kind == id {
			kind = append(kind, name)
		}
	}
	for _, parts := range [][]string{kind, Own(hw, id)} {
		if len(parts) == 1 {
			return parts[0]
		}
	}
	return ""
}

// strength orders the resets of a computer, weakest first; zero is none.
var strength = map[string]int{HostReset: 1, DCCycle: 2, ACCycle: 3}

// Realises reports whether a reset of class ev makes active a pending image of class. A computer's resets
// each realise what a weaker one does. A controller's own image waits for its own reset or for the AC cycle
// that restarts it, which a host's resets never do.
func Realises(class, ev string) bool {
	if _, reset := strength[ev]; !reset && ev != ControllerReset {
		return false
	}
	switch class {
	case None:
		return true
	case ControllerReset:
		return ev == ControllerReset || ev == ACCycle
	}
	return strength[class] > 0 && strength[ev] >= strength[class]
}

// Reported is every slot a controller reports, which are those of the parts its wiring flashes, by component
// and then in the order the component lists its firmware.
func Reported(hw *platform.Hardware, controller string) []Slot {
	w, ok := hw.Wiring[controller]
	if !ok {
		return nil
	}
	var out []Slot
	for _, id := range slices.Sorted(maps.Keys(hw.Components)) {
		if !slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, id); return ok }) {
			continue
		}
		for _, f := range hw.Components[id].Firmware {
			out = append(out, Slot{Component: id, Firmware: f})
		}
	}
	return out
}

// Versions is the version a bundle, keyed "<kind>[/<class>].<firmware>", gives each slot: the one for its
// component's kind and class, else the one for its kind.
func Versions(hw *platform.Hardware, bundle map[string]string) map[Slot]string {
	out := map[Slot]string{}
	for id, c := range hw.Components {
		for _, f := range c.Firmware {
			v, ok := bundle[c.Kind+"/"+c.Class+"."+f]
			if !ok || c.Class == "" {
				v, ok = bundle[c.Kind+"."+f]
			}
			if ok {
				out[Slot{Component: id, Firmware: f}] = v
			}
		}
	}
	return out
}

// Matching is the bundles of bundles whose every stated version is the one active holds in its slot, in name order. A bundle
// that states no version matches nothing, so that one that says nothing about the firmware is never taken for the machine's.
func Matching(hw *platform.Hardware, bundles map[string]platform.Bundle, active map[Slot]string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(bundles)) {
		want := Versions(hw, bundles[name].Components)
		if len(want) > 0 && !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(s Slot) bool {
			got, ok := active[s]
			return !ok || got != want[s]
		}) {
			out = append(out, name)
		}
	}
	return out
}

// Allowed says whether the firmware steps let a machine whose slots hold active take an update that leaves them holding
// after once everything staged is active. It judges from the one bundle active matches, else from at, the node's: the
// machine may hold another bundle than the one the node serves until the node self-levels to it. Where after is the
// combination of one bundle, it is allowed if that bundle is where it is judged from or follows it. Otherwise it judges only
// what changes, so that a part off every bundle that the update leaves alone blocks nothing: each slot after changes must
// hold the version of the bundle it is judged from or of one that follows it, the same one for every slot, where either
// states one. A firmware neither states is not held to anything. Without steps every update is allowed.
func Allowed(hw *platform.Hardware, steps *platform.Steps, bundles map[string]platform.Bundle, at string,
	active, after map[Slot]string) bool {
	if steps == nil {
		return true
	}
	if m := Matching(hw, bundles, active); len(m) == 1 {
		at = m[0]
	}
	if m := Matching(hw, bundles, after); len(m) == 1 {
		return steps.Follows(at, m[0])
	}
	from := Versions(hw, bundles[at].Components)
	return slices.ContainsFunc(append([]string{at}, steps.Next[at]...), func(to string) bool {
		toward := Versions(hw, bundles[to].Components)
		for s, v := range after {
			if active[s] == v {
				continue
			}
			a, inA := from[s]
			b, inB := toward[s]
			if (inA || inB) && (!inA || v != a) && (!inB || v != b) {
				return false
			}
		}
		return true
	})
}
