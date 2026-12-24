// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/yamlread"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

// epoch is where each node's driven clock starts: after the Unix epoch a capture of a machine is taken at.
var epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// world is a roost opened for a run: its table of families and its machines, in name order.
type world struct {
	r        *roostdir.Roost
	table    profile.Table
	machines []*machine
	bench    bench // how the run's nodes are made
}

// machine is one machine of the roost, with its platform tree, what it offers a scenario and the roles of its family. Its
// pairs read it once between them, when the first of them needs it, and the last lets it go: the run holds a machine
// only while its pairs run, as a machine may be large.
type machine struct {
	name, platform string
	offers         []string
	roles          map[string]string

	mu    sync.Mutex
	pairs int // those not yet ended
	o     *machinefile.Machine
	err   error

	boots map[string]*boot // the emulated nodes, by bundle, which live as long as the pairs
}

// read is the machine for one of its pairs, read from r once for them all.
func (m *machine) read(r *roostdir.Roost) (*machinefile.Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.o == nil && m.err == nil {
		m.o, m.err = r.Machine(m.name)
	}
	return m.o, m.err
}

// ended lets the machine go when the last of its pairs has ended.
func (m *machine) ended() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pairs--; m.pairs == 0 {
		m.o, m.err = nil, nil
		m.closeBoots()
	}
}

// close stops the emulated nodes that a run cut short left up.
func (w *world) close() {
	for _, m := range w.machines {
		m.closeBoots()
	}
}

// machineOf is how a start of m reads a machine of the roost: m itself as its pairs share it, any other from its file.
func (w *world) machineOf(m *machine) func(string) (*machinefile.Machine, error) {
	return func(name string) (*machinefile.Machine, error) {
		if name == m.name {
			return m.read(w.r)
		}
		return w.r.Machine(name)
	}
}

func open(r *roostdir.Roost) (*world, error) {
	table, err := profile.Families(r.Families())
	if err != nil {
		return nil, fmt.Errorf("%w: its families do not load", ErrRoost)
	}
	w := &world{r: r, table: table, bench: driven{}}
	err = r.EachMachine(func(name string, o *machinefile.Machine) error {
		offers, err := r.Offered(o, table)
		if err != nil {
			return err
		}
		w.machines = append(w.machines, &machine{name: name, platform: o.Platform, offers: offers,
			roles: table.Rules[o.Family].Roles})
		return nil
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: its machines do not load", ErrRoost)
	case len(w.machines) == 0:
		return nil, fmt.Errorf("%w: it holds no machine", ErrRoost)
	}
	return w, nil
}

// levelTo is how a node of m moves to another bundle of its platform tree: nothing for a machine with none.
func (w *world) levelTo(m *machine) func(string) (*admission.Resolved, error) {
	req := admission.For(roostdir.Launch{Tree: m.platform, Machine: m.name})
	req.Machine = w.machineOf(m)
	return admission.LevelOf(w.r, req)
}

// run is scenario s, named name, on machine m.
func (w *world) run(ctx context.Context, tools *Registry, name string, s *scenariofile.Scenario, m *machine) (Result, error) {
	res := Result{Scenario: name, Machine: m.name}
	if !s.Applies(m.offers, m.roles) {
		res.Status, res.Why = NotApplicable, whyNeeds
		return res, nil
	}
	if len(s.Steps) == 0 {
		res.Status, res.Why = NotApplicable, whyNoSteps
		return res, nil
	}
	l, ok, err := w.r.StartOf(s, m.name, m.platform)
	switch {
	case err != nil:
		res.Status, res.Why = Fail, whyNoCapture
		return res, nil
	case !ok:
		res.Status, res.Why = Fail, whyNoStart
		return res, nil
	}
	req := admission.For(l)
	req.Machine = w.machineOf(m)
	rs, err := admission.Resolve(w.r, req)
	if err != nil {
		res.Status, res.Why = Fail, whyNoCapture
		return res, nil
	}
	if len(s.Require) > 0 {
		rep, err := scenario.Require(ctx, s, scenario.Target{Bench: dataNode{rs.Store()}, Roles: m.roles, Machine: m.name})
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.Status, res.Why = Fail, unmade("require", err)
			return res, nil
		}
		switch rep.Status {
		case scenario.NotApplicable:
			res.Status, res.Why = NotApplicable, "require ("+rep.Failure.Why+")"
			return res, nil
		case scenario.Passed:
		default:
			res.Status, res.Why = Fail, "require ("+rep.Failure.Why+")"
			return res, nil
		}
	}
	made, own, err := w.built(ctx, tools, s)
	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case errors.Is(err, clients.ErrUnfetched):
		res.Status, res.Why = Pending, whyUnfetched
		return res, nil
	case errors.Is(err, errUnknown):
		res.Status, res.Why = Fail, whyUnknown
		return res, nil
	case err != nil:
		res.Status, res.Why = Fail, whyInstalling
		return res, nil
	}
	return play(ctx, w, s, m, l, rs, made, own, res)
}

// dataNode is a machine's capture alone, which is all a scenario's require asks of its node.
type dataNode struct{ store *importer.Store }

var _ scenario.Bench = dataNode{}

var errData = errors.New("roostrun: a require reads the capture alone")

func (dataNode) Operate(context.Context, string, []byte) (int, string, error) { return 0, "", errData }
func (dataNode) Status(context.Context) ([]byte, error)                       { return nil, errData }
func (dataNode) BoundTo(string) []string                                      { return nil }
func (dataNode) Level(context.Context, string) error                          { return errData }

// built are the clients and the roost's tools a scenario runs, each by name. A name the roost or the registry lacks is
// known before anything is installed, and so is a tool file the roost holds that is not a valid tool.
func (w *world) built(ctx context.Context, reg *Registry, s *scenariofile.Scenario) (made, own map[string]scenario.Client,
	err error) {
	names := toolsOf(s)
	for _, name := range names {
		switch _, err := w.r.Tool(name); {
		case errors.Is(err, yamlread.ErrMissing):
			return nil, nil, errUnknown
		case err != nil:
			return nil, nil, err
		}
	}
	if made, err = built(ctx, reg, clientsOf(s)); err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		c, err := reg.Tool(ctx, w.r.Dir().Name(), name)
		if err != nil {
			return nil, nil, err
		}
		if own == nil {
			own = map[string]scenario.Client{}
		}
		own[name] = c
	}
	return made, own, nil
}

// built are the clients of the names, by name: nil for no names. A name the registry lacks is known before any client
// is installed, so it is never hidden behind one that cannot be fetched.
func built(ctx context.Context, tools *Registry, names []string) (map[string]scenario.Client, error) {
	for _, name := range names {
		if !tools.has(name) {
			return nil, errUnknown
		}
	}
	var out map[string]scenario.Client
	for _, name := range names {
		c, err := tools.Client(ctx, name)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]scenario.Client{}
		}
		out[name] = c
	}
	return out, nil
}
