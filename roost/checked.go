// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
)

// ErrVariants is a roost whose machines hold more variants than a check takes.
var ErrVariants = errors.New("hold more variants than a check takes")

// The refusals of a listed capture: a set of a tree that names a machine the tree does not have, or switches of it that
// it does not have, and a machine of a tree that no set of it names.
var (
	ErrReference    = errors.New("lists a capture of a machine or switch that does not hold")
	ErrUnreferenced = errors.New("is a machine of a platform tree that no set of the tree names")
	ErrUnreachable  = errors.New("holds a capture that no bundle of the tree can be in")
	ErrUnusedState  = errors.New("declares a state that no capture of the tree names")
)

// maxVariants bounds the variants of all the machines a check takes.
var maxVariants = 1 << 10

// Launch is one start of a machine: the platform tree it is modelled on at a bundle, and the switches of its capture turned
// on, or the sanitized capture of the roost it serves in place of a machine's.
type Launch struct {
	Tree, Bundle, Machine string
	On                    []string
	Sanitized             string
}

// Checked is what a check of a roost read: the starts of its machines, and the captures its sets list beside their primary.
type Checked struct {
	starts, entries []Launch
	acts            []*scenarioActs
	notices         []string
}

// Notices are what the check found worth saying that is no refusal, one line each: a rule file holding a rule that
// tyto's own base also gives, and a family that limits a cipher suite without saying whether logins are held to that.
func (c *Checked) Notices() []string { return c.notices }

// scenarioActs are the operator steps of a scenario, by index, and each way the check runs it.
type scenarioActs struct {
	file  string
	s     *Scenario
	steps []int
	runs  []actRun
}

// actRun is a machine that runs a scenario, with the parameters it gives and the roles of its family; a scenario no
// machine runs has one run with its own parameters and none.
type actRun struct {
	machine string
	with    map[string]Param
	roles   map[string]string
}

// StepAct is one operator step of a scenario on one machine that runs it: where it is, the act, and its body as the
// machine's values encode it. Settled is false when the body holds a name only the run knows, or when Past says the
// machine's values alone take it past its bound as encoded, so that no run can send it; Body is then nil and Names its
// top-level member names. Status is the status it expects, 0 for the act's success.
type StepAct struct {
	File, Machine string // scenarios/<name>.yaml; the machine's name
	Step          int    // index into steps
	Act           string
	Body          []byte
	Names         []string
	Settled, Past bool
	Status        int
	// Scheduled says the act is the operator's schedule-add of an entry of the scenario's schedule, whose Step is the
	// entry's index there.
	Scheduled bool
}

// EachAct gives f each operator step of each scenario, once for each machine that runs it, or once with no machine for a
// scenario none runs, each entry of its schedule before them as the schedule-add that loads it; it stops at the first
// error f returns.
func (c *Checked) EachAct(f func(StepAct) error) error {
	for _, sc := range c.acts {
		for _, run := range sc.runs {
			values := sc.s.Values(run.with, run.roles)
			for i, e := range sc.s.Schedule {
				// An entry's body settles, its placeholders held to the closed set that the stand-ins fill: it is judged
				// whole, or is past its bound.
				body, settled, err := EncodeBody(e.Body.V, sc.s.standIn(values))
				a := StepAct{File: sc.file, Machine: run.machine, Step: i, Act: "schedule-add", Scheduled: true,
					Settled: settled, Past: err != nil}
				if settled {
					a.Body = e.asAdded(body)
				}
				if err := f(a); err != nil {
					return err
				}
			}
			for _, i := range sc.steps {
				o := sc.s.Steps[i].Operator
				a := StepAct{File: sc.file, Machine: run.machine, Step: i, Act: o.Act}
				if o.Expect != nil {
					a.Status = o.Expect.Status
				}
				body, settled, err := EncodeBody(o.Body.V, values)
				a.Past = err != nil
				if a.Settled = settled; settled {
					a.Body = body
				} else {
					for _, m := range o.Body.V.(Object) {
						a.Names = append(a.Names, m.Name)
					}
				}
				if err := f(a); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Starts are the starts of the check, none twice: for each platform tree, at each bundle, the primary capture of the
// bundle's exposing set, a roost machine on the switches the capture turns on or a sanitized capture of the roost; then,
// for each bundle that a scenario starts a machine of the tree on, that machine with no switch on, unless it is the
// primary's own. The other captures a set lists are Entries.
func (c *Checked) Starts() []Launch { return slices.Clone(c.starts) }

// Entries are the starts of the captures that sets list beside their primary, one each: each on the first bundle, in
// order, whose levels it shows and that takes its templates from the set that lists it.
func (c *Checked) Entries() []Launch { return slices.Clone(c.entries) }

// launches gives each platform tree its starts, at most maxVariants in all: at each bundle the primary capture of its
// exposing set, with the switches it turns on, then each bundle that a scenario starts a machine of the tree on, once.
func launches(trees []string, loads map[string]*loaded, ms []*seen, entries []Launch) (*Checked, error) {
	ch := &Checked{entries: entries}
	add := func(l Launch) error {
		if !slices.ContainsFunc(ch.starts, func(have Launch) bool { return same(have, l) }) {
			if ch.starts = append(ch.starts, l); len(ch.starts) > maxVariants {
				return refused(machines, ErrVariants)
			}
		}
		return nil
	}
	for _, tree := range trees {
		l := loads[tree]
		for i, b := range l.bundles {
			_, set := l.platforms[i].Exposing()
			if set == nil {
				return nil, refused(platforms+"/"+tree, ErrReference)
			}
			ref := set.Primary()
			if err := add(Launch{Tree: tree, Bundle: b, Machine: ref.Machine, On: bundleOn(l.platforms[i], ref.Machine),
				Sanitized: ref.Sanitized}); err != nil {
				return nil, err
			}
		}
	}
	for _, m := range ms {
		if m.platform == "" {
			continue
		}
		for _, b := range m.starts {
			if err := add(Launch{Tree: m.platform, Bundle: b, Machine: m.name}); err != nil {
				return nil, err
			}
		}
	}
	return ch, nil
}

// CaptureOn are the switches turned on for the capture of machine at the bundle of the tree: those of the primary capture
// the bundle's exposing set lists, when it is for that machine, else none.
func (r *Roost) CaptureOn(tree, bundle, machine string) ([]string, error) {
	p, err := r.Platform(tree, bundle)
	if err != nil {
		return nil, err
	}
	return bundleOn(p, machine), nil
}

// bundleOn are the switches the primary capture of the platform's exposing set turns on, when it is for machine, else none.
func bundleOn(p *platform.Platform, machine string) []string {
	if _, set := p.Exposing(); set != nil && set.Primary().Machine == machine {
		return slices.Clone(set.Primary().On)
	}
	return nil
}

// same says whether two starts are one: the tree, the machine or the sanitized capture, and the bundle, whose capture
// fixes the switches.
func same(a, b Launch) bool {
	return a.Tree == b.Tree && a.Machine == b.Machine && a.Sanitized == b.Sanitized && a.Bundle == b.Bundle
}

// checkCaptures holds every capture the sets a tree selects list to the roost, and returns the starts of those beside each
// set's primary. Each machine named is one of the tree, with the switches turned on; every machine of the tree is named by
// some capture; every state the tree declares is named by one; and each capture shows levels some bundle that takes its
// templates from the set that lists it is at, the primary included.
func checkCaptures(trees []string, loads map[string]*loaded, ms []*seen) ([]Launch, error) {
	var entries []Launch
	for _, tree := range trees {
		l := loads[tree]
		named, states := map[string]bool{}, map[string]bool{}
		holders := map[string][]platform.Capture{}
		var order []string
		for _, p := range l.platforms {
			if _, set := p.Exposing(); set == nil {
				return nil, refused(platforms+"/"+tree, ErrReference)
			}
			for _, s := range p.Sets {
				if _, seen := holders[s.CaptureSet]; !seen {
					holders[s.CaptureSet] = s.Captures
					order = append(order, s.CaptureSet)
				}
			}
		}
		for _, h := range order {
			for _, c := range holders[h] {
				if c.Sanitized == "" {
					i := slices.IndexFunc(ms, func(m *seen) bool { return m.name == c.Machine })
					if i < 0 || ms[i].platform != tree || slices.ContainsFunc(c.On, func(sw string) bool {
						return !slices.Contains(ms[i].switches, sw)
					}) {
						return nil, refused(platforms+"/"+tree, ErrReference)
					}
					named[c.Machine] = true
				}
				for _, st := range c.States {
					states[st] = true
				}
			}
		}
		for _, m := range ms {
			if m.platform == tree && !named[m.name] {
				return nil, refused(machines+"/"+m.name+".yaml", ErrUnreferenced)
			}
		}
		for _, st := range slices.Sorted(maps.Keys(l.platforms[0].States.Entries)) {
			if !states[st] {
				return nil, refused(platforms+"/"+tree+"/states.yaml", ErrUnusedState)
			}
		}
		for _, h := range order {
			if !slices.ContainsFunc(l.platforms, func(p *platform.Platform) bool { return exposesFrom(p, h) }) {
				continue
			}
			for i, c := range holders[h] {
				at := starting(l.platforms, h, c)
				switch {
				case at < 0:
					return nil, refused(platforms+"/"+tree, ErrUnreachable)
				case i > 0:
					entries = append(entries, Launch{Tree: tree, Bundle: l.bundles[at], Machine: c.Machine,
						On: slices.Clone(c.On), Sanitized: c.Sanitized})
				}
			}
		}
	}
	if len(entries) > maxVariants {
		return nil, refused(machines, ErrVariants)
	}
	return entries, nil
}

// exposesFrom says whether the controller p exposes takes its templates from the set holder.
func exposesFrom(p *platform.Platform, holder string) bool {
	_, set := p.Exposing()
	return set.CaptureSet == holder
}

// Starting is the bundle of the tree held in fsys that a check starts c on, listed in the set holder, a controller/level
// id: the first by name that takes it; "" where none does.
func Starting(fsys fs.FS, holder string, c platform.Capture) (string, error) {
	es, err := fs.ReadDir(fsys, "bundles")
	if err != nil {
		return "", refused("bundles", yamlread.ErrRead)
	}
	var names []string
	for _, e := range es {
		if name, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !strings.HasPrefix(name, ".") && !e.IsDir() {
			names = append(names, name)
		}
	}
	if len(names) == 0 || len(names) > maxBundles {
		return "", refused("bundles", ErrTooMany)
	}
	slices.Sort(names)
	pls, err := platform.LoadBundles(fsys, names)
	if err != nil {
		return "", err
	}
	if at := starting(pls, holder, c); at >= 0 {
		return names[at], nil
	}
	return "", nil
}

// starting is the index of the first of pls that takes c, listed in the set holder; -1 where none does.
func starting(pls []*platform.Platform, holder string, c platform.Capture) int {
	return slices.IndexFunc(pls, func(p *platform.Platform) bool { return takes(p, holder, c) })
}

// takes says whether p is at the levels c shows, with its exposing set taking its templates from the set holder.
func takes(p *platform.Platform, holder string, c platform.Capture) bool {
	_, set := p.Exposing()
	return set.CaptureSet == holder && !slices.ContainsFunc(slices.Collect(maps.Keys(c.Levels)), func(k string) bool {
		return p.Bundle.Controllers[k] != c.Levels[k]
	})
}
