// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"maps"
	"slices"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform/profile"
)

// seen is what a check of the scenarios needs of a machine: its name, family, platform tree and what it offers a case,
// and the bundles of its tree.
type seen struct {
	name, family, platform string
	offers, switches       []string
	bundles                []string
	starts                 []string // the bundles the scenarios it runs start it on
}

// Bundles are the names of the bundles of a platform tree of the roost.
func (r *Roost) Bundles(platform string) ([]string, error) {
	dir := platforms + "/" + platform
	tree, err := r.root.OpenRoot(dir)
	if err != nil {
		return nil, refused(dir, yamlread.ErrRead)
	}
	defer tree.Close()
	return entries(tree, "bundles", dir+"/bundles", maxBundles, false)
}

// runs says whether the machine offers every need of the scenario, and its family every role.
func (m *seen) runs(s *Scenario, table profile.Table) bool {
	return s.Applies(m.offers, table.Rules[m.family].Roles)
}

// Applies says whether a machine with these needs (the features and capabilities it has) and role paths is one the
// scenario runs on at all.
func (s *Scenario) Applies(has []string, roles map[string]string) bool {
	return !slices.ContainsFunc(s.Needs, func(n string) bool { return !slices.Contains(has, n) }) &&
		!slices.ContainsFunc(s.Roles, func(role string) bool { _, ok := roles[role]; return !ok })
}

// reaches are the bundles the scenario starts the machine on, from its start and its bundle steps, and whether each is the
// machine's: a bundle its tree has. A bundle a step names with parameters is the one they make, and a placeholder that
// names something the check cannot know is not the machine's.
func (m *seen) reaches(start *Start, steps []Step, with map[string]Param) ([]string, bool) {
	var out []string
	if start != nil {
		if !slices.Contains(m.bundles, start.Bundle) {
			return nil, false
		}
		out = append(out, start.Bundle)
	}
	for _, st := range steps {
		if st.Bundle == nil {
			continue
		}
		named, known := Substitute(st.Bundle.Bundle, with)
		if !known || !slices.Contains(m.bundles, named) {
			return nil, false
		}
		out = append(out, named)
	}
	return out, true
}

// levels says whether s makes the level act, as a step, as an entry or as the act a step's schedule-add holds: a node
// with no platform tree has no level act.
func levels(s *Scenario) bool {
	for _, st := range s.Steps {
		if o := st.Operator; o != nil && (o.Act == "level" || o.Act == "schedule-add" && adds(o.Body, "level")) {
			return true
		}
	}
	return slices.ContainsFunc(s.Schedule, func(e ScheduleEntry) bool { return e.Act == "level" })
}

// adds says whether body, a schedule-add's, holds act.
func adds(body Doc, act string) bool {
	o, _ := body.V.(Object)
	return slices.ContainsFunc(o, func(m Member) bool { return m.Name == "act" && m.Value == act })
}

// knows says whether some family of the table has the role.
func knows(table profile.Table, role string) bool {
	for _, rules := range table.Rules {
		if _, ok := rules.Roles[role]; ok {
			return true
		}
	}
	return false
}

// checkScenarios reads each scenario of the roost and checks it against the roost's machines, families and tools: its roles
// are some family's, the machines it names are the roost's, a bundle or switch it names is the tree's or the machine's
// of each machine that would run it, each tool it runs is the roost's and is used as its file allows, and each golden it
// names is one the roost holds.
func (r *Roost) checkScenarios(table profile.Table, ms []*seen, held map[string]*Tool,
	named []string) ([]*scenarioActs, error) {
	var kept []*scenarioActs
	err := r.EachScenario(func(name string, s *Scenario) error {
		file := scenarios + "/" + name + ".yaml"
		acts := &scenarioActs{file: file, s: s}
		if err := checkGolden(file, s, named); err != nil {
			return err
		}
		for i, st := range s.Steps {
			if st.Operator != nil {
				acts.steps = append(acts.steps, i)
			}
			if st.Client != nil && st.Client.Tool != "" {
				if err := usesTool(held[st.Client.Tool], st.Client); err != nil {
					return refused(file, err)
				}
			}
		}
		for _, role := range s.Roles {
			if !knows(table, role) {
				return refused(file, ErrNoRole)
			}
		}
		for n := range s.Machines {
			if !slices.ContainsFunc(ms, func(m *seen) bool { return m.name == n }) {
				return refused(file, ErrNoMachine)
			}
		}
		for _, m := range ms {
			if !m.runs(s, table) {
				continue
			}
			if m.platform == "" && levels(s) {
				return refused(file, ErrNoLevel)
			}
			start, with := s.Start, s.With
			if o := s.Machines[m.name]; o.Start != nil || o.With != nil {
				if o.Start != nil {
					start = o.Start
				}
				with = maps.Clone(s.With)
				maps.Copy(with, o.With)
			}
			bundles, ok := m.reaches(start, s.Steps, with)
			if !ok {
				return refused(file, ErrNoBundle)
			}
			m.starts = append(m.starts, bundles...)
			acts.runs = append(acts.runs, actRun{m.name, with, table.Rules[m.family].Roles})
		}
		if len(acts.steps)+len(s.Schedule) == 0 {
			return nil
		}
		if len(acts.runs) == 0 {
			acts.runs = []actRun{{with: s.With}}
		}
		kept = append(kept, acts)
		return nil
	})
	return kept, err
}

// usesTool holds a step that runs the roost's tool t, nil where it has none, to what the tool's file allows: an
// authentication it has, a body only where it has a place for one, and of an answer only what its output can give: a
// text tool has no JSON to judge or keep, and a tool has no Redfish status.
func usesTool(t *Tool, c *Client) error {
	if t == nil {
		return ErrNoTool
	}
	if _, ok := t.Run.Auth[c.Auth]; !ok || c.Data.Set && !slices.Contains(t.Run.Argv, "{data}") {
		return ErrToolUse
	}
	text := t.Output == "text"
	if e := c.Expect; e != nil && (e.Status != nil ||
		text && (len(e.At) > 0 || e.Captured != nil && e.Captured.JSON != PathRef{})) {
		return ErrToolUse
	}
	if text && len(c.Save) > 0 {
		return ErrToolUse
	}
	return nil
}
