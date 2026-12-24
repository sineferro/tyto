// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlread"
	"github.com/sineferro/tyto/node"
)

// scenarioStart is the request that starts machine as the scenario of the roost starts it, by the families of table, and
// the entries of its schedule with the machine's values in. The machine is the only one the scenario applies to when none
// is named.
func scenarioStart(r *roostdir.Roost, table profile.Table, scenario, machine string, pin bool) (admission.Request,
	[]node.Entry, error) {
	s, err := r.Scenario(scenario)
	if errors.Is(err, yamlread.ErrMissing) {
		return admission.Request{}, nil, exit.Usagef("--scenario names no scenario of the roost")
	}
	if err != nil {
		return admission.Request{}, nil, roostRefused(err)
	}
	trees, roles := map[string]string{}, map[string]map[string]string{}
	err = r.EachMachine(func(name string, o *machinefile.Machine) error {
		offers, err := r.Offered(o, table)
		if err == nil && s.Applies(offers, table.Rules[o.Family].Roles) {
			trees[name], roles[name] = o.Platform, table.Rules[o.Family].Roles
		}
		return err
	})
	if err != nil {
		return admission.Request{}, nil, roostRefused(err)
	}
	tree, found := trees[machine]
	switch {
	case machine != "" && !found:
		return admission.Request{}, nil, exit.Usagef("--machine names no machine the scenario applies to")
	case machine == "" && len(trees) == 0:
		return admission.Request{}, nil, exit.Usagef("the scenario applies to no machine of the roost")
	case machine == "" && len(trees) > 1:
		return admission.Request{}, nil, exit.Usagef("the scenario applies to several machines: name one with --machine")
	case machine == "":
		for machine, tree = range trees {
			break
		}
	}
	l, ok, err := r.StartOf(s, machine, tree)
	switch {
	case err != nil:
		return admission.Request{}, nil, refusal(exit.Policy, "the scenario's start does not resolve on the machine's tree")
	case !ok:
		return admission.Request{}, nil, exit.Usagef("the scenario names no start and the machine's tree has several bundles")
	}
	entries, err := s.ScheduleOf(machine, roles[machine])
	if err != nil {
		return admission.Request{}, nil, refusal(exit.Policy, "the scenario's schedule does not fill in on the machine")
	}
	req := admission.For(l)
	req.Pin = pin
	return req, loads(entries), nil
}

// loads are the entries of a schedule as a node is loaded with them.
func loads(entries []scenariofile.Scheduled) []node.Entry {
	out := make([]node.Entry, len(entries))
	for i, e := range entries {
		out[i] = node.Entry(e)
	}
	return out
}
