// SPDX-License-Identifier: BSD-3-Clause

// Package e2e_test pins, through a running node, the rules that other packages own: the headers, tags, sessions and
// limits a view serves, how a profile and a capture's defects shape what a client reads, and what a machine and a
// platform answer to a write, and the node's own composition: its lives, levels, schedule, surface and pins. It sees
// node's exported API, and under the testhooks tag the few test-only exports of export_testhooks.go. The rig
// and the replay below hold what builds a node of nodetest's rigs and reads it, as node's own tests do beside them:
// nodetest cannot, since node's tests import it.
package e2e_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
)

// rig is what a test holds of a node before its start is resolved.
type rig struct {
	nodetest.Rig
	Host    *node.HostVM
	Emulate *node.EmulatedBMC
}

// config is the node's own settings.
func (c rig) config() node.Config {
	cfg := node.Config{RedfishAddr: c.RedfishAddr,
		Admin: endpoint.Config{Address: c.AdminAddr, Token: c.AdminToken}, IPMIAddr: testkit.Loopback(),
		Seed: c.Seed, Accounts: c.Accounts, Generated: c.Generated,
		Index: c.Index, Level: c.Level, Host: c.Host, Emulate: c.Emulate, PinWrites: c.PinWrites,
		AlarmsOff: c.AlarmsOff}
	if c.Log != nil {
		cfg.Log = c.Log
	}
	return cfg
}

// New is the node of the rig's start, as the one New builds.
func (c rig) New(t testing.TB, clk clock.Clock) (*node.Node, error) {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return nil, err
	}
	return node.New(res, c.config(), clk)
}

// Bind binds the rig's nodes as the one Bind does.
func (c rig) Bind(t testing.TB, r node.Replicas, clk clock.Clock) ([]*node.Node, error) {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return nil, err
	}
	return node.Bind(res, c.config(), r, clk)
}

// Check is the rig's start checked as the one Check does.
func (c rig) Check(t testing.TB) error {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return err
	}
	return node.Check(res)
}

// The rigs of nodetest, as this package's.

func capturedCfg(t *testing.T, m *machines.M, on ...string) rig {
	t.Helper()
	return rig{Rig: nodetest.CapturedRig(t, m, on...)}
}

func modelledCfg(t *testing.T, m *machines.M, bundle string, on ...string) rig {
	t.Helper()
	return rig{Rig: nodetest.ModelledRig(t, m, bundle, on...)}
}

func editedCfg(t *testing.T, m *machines.M, bundle string, edit func(tree string)) rig {
	t.Helper()
	return rig{Rig: nodetest.EditedRig(t, m, bundle, edit)}
}

func levelRig(t *testing.T, name string, changes ...machines.Change) rig {
	t.Helper()
	return rig{Rig: nodetest.LevelRig(t, name, changes...)}
}

func rootCfg(t *testing.T, admin string) rig {
	t.Helper()
	return rig{Rig: nodetest.RootRig(t, admin)}
}

// planted is cfg with m's capture given plants, as nodetest.Planted says.
func planted(t *testing.T, m *machines.M, cfg rig, plants map[string]map[string]any) rig {
	t.Helper()
	cfg.Capture = nodetest.Planted(t, m, cfg.Profiles, plants)
	return cfg
}

func surfaceRigs(t *testing.T) func(life string) rig {
	t.Helper()
	built := nodetest.SurfaceRigs(t)
	return func(life string) rig { return rig{Rig: built(life)} }
}

// replay is a node serving a capture, a client of it, the clock it runs on and the capture.
type replay struct {
	nodetest.Replay
	n     *node.Node
	clk   *clock.Driven
	store *importer.Store
	start nodetest.Rig
}

// replaying serves s on the profiles of table, as the family it was imported as.
func replaying(t *testing.T, s *importer.Store, table profile.Table) *replay {
	t.Helper()
	return replayingOn(t, s, table, nil)
}

// replayingOn is replaying with edit applied to the node's settings.
func replayingOn(t *testing.T, s *importer.Store, table profile.Table, edit func(*rig)) *replay {
	t.Helper()
	cfg := rig{Rig: nodetest.RigOf(s, table)}
	if edit != nil {
		edit(&cfg)
	}
	r := modelServed(t, cfg)
	k, _ := s.Key()
	r.store, r.Marks = s, marksOf(table, s)
	r.Profile, _ = table.Select(profile.Key{Family: s.Family(), Line: k.Line, Channel: k.Channel, Version: k.Version})
	return r
}

// firstModelled serves m modelled on its first bundle.
func firstModelled(t *testing.T, m *machines.M) *replay {
	t.Helper()
	return modelServed(t, modelledCfg(t, m, m.Bundles(t)[0]))
}

// refusedQueries refuse every parameter, each with its own status.
func refusedQueries() profile.Queries {
	q := servedQueries(0)
	q.Expand = map[string]profile.Value[profile.Expansion]{"": manual(profile.Expansion{
		Refusal: redfishRefusal(405, "QueryNotSupported")})}
	q.Select = manual(profile.Rule{Support: profile.Refused, Refusal: redfishRefusal(406, "QueryNotSupported")})
	q.TopSkip = manual(profile.Rule{Support: profile.Refused, Refusal: redfishRefusal(409, "QueryNotSupported")})
	q.Only = manual(profile.Rule{Support: profile.Refused, Refusal: redfishRefusal(410, "QueryNotSupported")})
	return q
}

// qryServed is the machine's family with every query served, three levels deep.
func qryServed(t *testing.T) profile.Table { return qryQueries(t, servedQueries(3), servedQueries(3)) }

// replayMachine serves the capture of m in form, with the switches on turned on, on the families of m's roost.
func replayMachine(t *testing.T, m *machines.M, form fixtures.Form, on ...string) *replay {
	t.Helper()
	table := m.Families(t)
	return replaying(t, nodetest.ImportedForm(t, m, form, table, on...), table)
}

// modelServed serves cfg on its own clock until the test ends.
func modelServed(t *testing.T, cfg rig) *replay {
	t.Helper()
	clk := clock.NewDriven(epoch)
	n := servingOn(t, cfg, clk)
	return &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: cfg.Capture, start: cfg.Rig}
}

// servedMachine serves m with its platform tree at start, the machine switches on turned on in its capture, on a clock
// set to at.
func servedMachine(t *testing.T, m *machines.M, start bundleStep, at time.Time) *machineNode {
	t.Helper()
	return servedTaken(t, m, "", start, at)
}

// serving builds a node and serves it until the test ends.
func serving(t *testing.T, cfg rig) *node.Node {
	t.Helper()
	return servingOn(t, cfg, clock.NewDriven(epoch))
}

// servingOn is serving on clk.
func servingOn(t *testing.T, cfg rig, clk clock.Clock) *node.Node {
	t.Helper()
	n, _ := servingStoppable(t, cfg, clk)
	return n
}

// servingStoppable is servingOn with a way to end the node before the test does, from the test or subtest it is given.
func servingStoppable(t *testing.T, cfg rig, clk clock.Clock) (*node.Node, func(*testing.T)) {
	t.Helper()
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	var once sync.Once
	stop := func(t *testing.T) {
		once.Do(func() {
			cancel()
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("Serve = %v after its context ended, want nil", err)
			}
		})
	}
	t.Cleanup(func() { stop(t) })
	return n, stop
}

// replayNode serves a node on a with nodeRules, driven by base, until the test ends.
func replayNode(t *testing.T, a answers, base *clock.Driven, edit func(*profile.Profile)) *node.Node {
	t.Helper()
	cfg := rootCfg(t, testkit.Loopback())
	cfg.Capture, cfg.Seed, cfg.Profiles = sessionStore(t, a), []byte("node-seed"), withRules(t, edit)
	cfg.Accounts = []controller.Account{nodeAdmin}
	n, err := cfg.New(t, base)
	testkit.Must(t, err)
	nodetest.Serving(t, n)
	return n
}

// machineNode is a roost machine served as a node on a driven clock: its capture imported, its platform tree resolved at
// bundle, and the operator API open. Level replaces it in place with a node on another bundle.
type machineNode struct {
	t      *testing.T
	m      *machines.M
	r      *replay
	stop   func()
	bundle string
	taken  string // a capture directory to serve in place of the machine's own capture, "" for none
}

// servedTaken is servedMachine over the capture directory taken, which the machine's own capture stands in for.
func servedTaken(t *testing.T, m *machines.M, taken string, start bundleStep, at time.Time) *machineNode {
	t.Helper()
	s := &machineNode{t: t, m: m, taken: taken}
	t.Cleanup(s.close)
	if err := s.start(start.Bundle, start.On, at); err != nil {
		t.Fatalf("machine %s does not serve at %s: %v", m.Name, start.Bundle, err)
	}
	return s
}

// start serves the machine on bundle, replacing no node: the caller has stopped the one before it.
func (s *machineNode) start(bundle string, on []string, at time.Time) error {
	started, err := nodetest.StartedRig(s.t, s.m, s.taken, bundle, on)
	if err != nil {
		return err
	}
	clk := clock.NewDriven(at)
	n, err := rig{Rig: started}.New(s.t, clk)
	if err != nil {
		return err
	}
	s.stop, s.bundle = nodetest.Serving(s.t, n), bundle
	s.r = &replay{Replay: nodetest.ReplayAt(s.t, n.RedfishAddr().String()), n: n, clk: clk, store: started.Capture}
	return nil
}

// close stops the node, if one is serving.
func (s *machineNode) close() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
}

// replicasOf serves the two replicas of deployment that cfg's node has, until the test ends.
func replicasOf(t *testing.T, cfg rig, deployment string) []*replay {
	t.Helper()
	nodes, err := cfg.Bind(t, node.Replicas{Count: 2, Deployment: deployment, Deployed: true}, clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	var out []*replay
	for _, n := range nodes {
		nodetest.Serving(t, n)
		out = append(out, &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n})
	}
	return out
}
