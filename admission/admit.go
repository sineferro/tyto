// SPDX-License-Identifier: BSD-3-Clause

package admission

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/view/https"
)

// admit holds the capture to the tree it is modelled on: it is the capture the set of the exposing controller is keyed by,
// in the family the tree's topology gives that controller, at the levels the capture's entry records for the controllers
// behind it, and it holds an answer of every controller the tree exposes. listed is the index of the entry among the
// set's captures that the capture is, which the holder of the captures keys, not the set the bundle selects; it is -1
// for a capture that is none, which is held to the primary's levels. A tree with no set for the exposing controller has
// no key to hold it to. A listed capture shows the tags of its entry.
func (r *Resolved) admit(rt *roost.Roost, tree, exposing string, set *platform.Set, listed int) error {
	pl, s := r.pl, r.store
	bad := func(k Kind) error { return refuse(k, "", nil) }
	answered := map[string]bool{}
	for _, res := range s.Resources() {
		answered[string(cmp.Or(res.Controller, answerer.BMC))] = true
	}
	if set == nil {
		return r.answered(answered)
	}
	if s.Family() != pl.Topology.Controllers[exposing].Family {
		return bad(KindKey)
	}
	if surfaceTriggerPastCap(set.Capabilities.SurfaceLife, r.sel.Profile.Listener.Conns.V) {
		return refuse(KindLimits, treePath(tree), nil)
	}
	rules := r.table.Rules[s.Family()]
	want, entry := set.Key, set.Primary()
	if listed >= 0 {
		want, entry = set.ReferenceKey, set.Captures[listed]
	}
	if rules.Key.Image.Source != (profile.Source{}) {
		img, ok := s.Image()
		if !ok || want == nil || (platform.Image{Line: img.Line, Channel: img.Channel, Version: img.Version}) != want.Image {
			return bad(KindKey)
		}
	} else if owns, err := rt.Owns(tree, exposing); err != nil || len(owns) > 1 {
		return bad(KindKey)
	}
	levels := entry.Levels
	for _, id := range slices.Sorted(maps.Keys(answered)) {
		if _, ok := levels[id]; !ok && id != string(answerer.BMC) && len(pl.Topology.Controllers[id].Exposed) == 0 {
			return bad(KindKey)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(levels)) {
		if _, ok := rules.Key.Relays[id]; !ok {
			return bad(KindKey)
		}
		if !answered[id] {
			continue
		}
		if img, ok := s.RelayImage(id); !ok || img.Version != levels[id] {
			return bad(KindKey)
		}
	}
	if err := r.answered(answered); err != nil || listed < 0 {
		return err
	}
	if !r.shows(entry, listed > 0) {
		return bad(KindTags)
	}
	return nil
}

// surfaceTriggerPastCap says whether a connections trigger of the surface life waits for more connections than the
// listener holds open, which it could never see, given the profile's cap, or none.
func surfaceTriggerPastCap(sl *platform.SurfaceLife, conns int) bool {
	if sl == nil || sl.Redfish == nil {
		return false
	}
	conns = min(https.MaxConns, cmp.Or(conns, https.DefaultConns))
	return slices.ContainsFunc(sl.Redfish.Triggers, func(t platform.SurfaceTrigger) bool {
		return t.When != nil && t.When.Connections != nil && *t.When.Connections >= conns
	})
}

// hostPowerSource is the source of a stated row that binds the host's power.
const hostPowerSource = "host.power"

// shows says whether the capture shows the tags of its entry: the host off if the entry says so and not off if it does
// not, where the capture records the states it shows, those states, and, where both it and the entry name a unit, the
// same unit. A machine's power is what its file says, so it is not held to a tag. A capture that records the host's power
// as changed over its run is no capture of one power, so it is a primary's alone.
func (r *Resolved) shows(e platform.Capture, beside bool) bool {
	if e.Machine == "" && r.hostOff() != (e.HostPower == platform.PowerOff) || beside && r.report.Moved {
		return false
	}
	if u := r.report.Unit; u != "" && e.Unit != "" && u != e.Unit {
		return false
	}
	recorded := r.report.States
	return len(recorded) == 0 || slices.Equal(slices.Sorted(slices.Values(recorded)), slices.Sorted(slices.Values(e.States)))
}

// hostOff says whether the capture shows the host off: every place the platform binds the host's power to by a stated row
// is off in it. A platform that binds none, or a capture with none of those places, shows nothing, which is not off.
func (r *Resolved) hostOff() bool {
	state, off := r.store.HostState(), false
	for _, set := range r.pl.Sets {
		for _, row := range set.Stated {
			path, _, _ := strings.Cut(row.At, "#")
			if row.Source != hostPowerSource {
				continue
			}
			if off = state[strings.TrimSuffix(path, "/")] == "Off"; !off {
				return false
			}
		}
	}
	return off
}

// answered holds that every controller the tree exposes, whose set the tree selects, answered in the capture.
func (r *Resolved) answered(by map[string]bool) error {
	for _, c := range slices.Sorted(maps.Keys(r.pl.Sets)) {
		if len(r.pl.Topology.Controllers[c].Exposed) > 0 && !by[c] {
			return refuse(KindTemplates, "", nil)
		}
	}
	return nil
}
