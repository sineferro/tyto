// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"slices"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform/profile"
)

// Scenario is the scenario named name, read from its file. One the roost lacks is yamlread.ErrMissing. The name must be
// one the directory lists, exactly, so that a filesystem that folds case reads no scenario EachScenario would not.
func (r *Roost) Scenario(name string) (*Scenario, error) {
	label := scenarios + "/" + name + ".yaml"
	switch ok, err := kind(r.root, scenarios, scenarios); {
	case err != nil:
		return nil, err
	case !ok:
		return nil, refused(label, yamlread.ErrMissing)
	}
	d, err := r.root.OpenRoot(scenarios)
	if err != nil {
		return nil, refused(label, yamlread.ErrMissing)
	}
	defer d.Close()
	names, err := yamlFiles(d.FS(), scenarios, maxScenarios)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, name+".yaml") {
		return nil, refused(scenarios, yamlread.ErrMissing)
	}
	limits := yamlread.Limits{Bytes: maxScenarioFile, Files: 1, Total: maxScenarioFile}
	data, err := yamlread.New(limits).File(d.FS(), name+".yaml")
	if err != nil {
		return nil, refused(label, err)
	}
	s, err := readScenario(data, nil)
	if err != nil {
		return nil, refused(label, err)
	}
	return s, nil
}

// Offered are the needs the machine o offers a scenario: its features and the capabilities of its tree.
func (r *Roost) Offered(o *Oracle, table profile.Table) ([]string, error) {
	var caps []string
	if o.Platform != "" {
		var err error
		if caps, err = r.Capabilities(o.Platform); err != nil {
			return nil, err
		}
	}
	return Offers(o, table, caps), nil
}

// StartOf is where scenario s starts machine, whose platform tree is tree, empty for none. The machine's own entry in the
// scenario decides, else the scenario's start, else the only bundle the tree has. A tree with several and no start is none:
// nothing is guessed, and ok is false. A machine with no tree starts on no bundle. The launch turns on the switches of the
// bundle's own capture of the machine.
func (r *Roost) StartOf(s *Scenario, machine, tree string) (l Launch, ok bool, err error) {
	at := s.Start
	if o, found := s.Machines[machine]; found && o.Start != nil {
		at = o.Start
	}
	l = Launch{Tree: tree, Machine: machine}
	if tree == "" {
		return l, true, nil
	}
	if at != nil {
		l.Bundle = at.Bundle
	} else {
		bundles, err := r.Bundles(tree)
		if err != nil || len(bundles) != 1 {
			return Launch{}, false, err
		}
		l.Bundle = bundles[0]
	}
	if l.On, err = r.CaptureOn(tree, l.Bundle, machine); err != nil {
		return Launch{}, false, err
	}
	return l, true, nil
}
