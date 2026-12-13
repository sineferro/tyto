// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"maps"
	"slices"

	"github.com/sineferro/tyto/platform/profile"
)

// Relayed are the ids of the controllers family relays: those its defaults name, or any of its levels.
func Relayed(table profile.Table, family string) []string {
	ids := map[string]bool{}
	for id := range table.Defaults[family].Relays {
		ids[id] = true
	}
	for k, p := range table.Images {
		if k.Family == family {
			for id := range p.Relays {
				ids[id] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

// buildFeatures are the features a machine has when it builds a resource of the kind.
var buildFeatures = map[string]string{"Port": "ports", "Sensor": "sensors", "MetricReport": "metric-report"}

// Offers are what the machine gives a case to need, sorted: the features its shape has, derived from it, and the
// needs of its platform tree. A family relaying one controller offers relay and one relaying more offers relays, so a
// case written for a single relay never runs on a machine with several.
func Offers(m *Oracle, table profile.Table, treeNeeds []string) []string {
	out := slices.Clone(treeNeeds)
	switch len(Relayed(table, m.Family)) {
	case 0:
	case 1:
		out = append(out, "relay")
	default:
		out = append(out, "relays")
	}
	if m.HostOff != nil {
		out = append(out, "host-off")
	}
	for _, r := range m.expand(nil).Resources {
		if f, ok := buildFeatures[r.Build]; ok {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
