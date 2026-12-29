// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// rig is what a test holds of a node before its start is resolved.
type rig struct {
	nodetest.Rig
	view        recorded.Store
	Place       map[string]string
	Host        *HostVM
	HostProgram string
	Emulate     *EmulatedBMC
	EmulateHMC  *EmulatedBMC
	GraphQL     bool
	Readers     []string // the tokens that may only read
}

// config is the node's own settings.
func (c rig) config() Config {
	cfg := Config{RedfishAddr: c.RedfishAddr, AdminAddr: c.AdminAddr, IPMIAddr: testkit.Loopback(),
		AdminToken: c.AdminToken, Seed: c.Seed, Accounts: c.Accounts, Generated: c.Generated,
		Index: c.Index, Level: c.Level, Host: c.Host, HostProgram: c.HostProgram, Emulate: c.Emulate,
		EmulateHMC: c.EmulateHMC, Place: c.Place, PinWrites: c.PinWrites, GraphQL: c.GraphQL}
	if len(c.Readers) > 0 {
		cfg.Tokens = func() operator.Tokens { return operator.Tokens{Admin: c.AdminToken, Readers: c.Readers} }
	}
	if c.view != nil {
		cfg.view = recorded.New(c.view)
	}
	if c.Log != nil {
		cfg.Log = c.Log
	}
	return cfg
}

// New is the node of the rig's start, as the one New builds.
func (c rig) New(t testing.TB, clk clock.Clock) (*Node, error) {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return nil, err
	}
	return New(res, c.config(), clk)
}

// Bind binds the rig's nodes as the one Bind does.
func (c rig) Bind(t testing.TB, r Replicas, clk clock.Clock) ([]*Node, error) {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return nil, err
	}
	return Bind(res, c.config(), r, clk)
}

// Check is the rig's start checked as the one Check does.
func (c rig) Check(t testing.TB) error {
	t.Helper()
	res, err := c.Resolved(t)
	if err != nil {
		return err
	}
	return Check(res)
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
	n     *Node
	clk   *clock.Driven
	store *importer.Store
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

// launchedNodes binds r's nodes of cfg, on loopback with the test's token, a driven clock and one shared log, and
// serves them until the test ends, when ServeAll must say whether a node could not restart as restarts does; it
// returns their addresses, node by node, and the log.
func launchedNodes(t *testing.T, cfg rig, r Replicas, restarts bool) (redfish, admin []string, log *guardedBuffer) {
	t.Helper()
	log = &guardedBuffer{}
	cfg.RedfishAddr, cfg.AdminAddr, cfg.AdminToken, cfg.Log = testkit.Loopback(), testkit.Loopback(), adminSecret, log
	nodes, err := cfg.Bind(t, r, clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeAll(ctx, nodes) }()
	t.Cleanup(func() {
		cancel()
		if err := nodetest.Within(t, done); errors.Is(err, errRestart) != restarts || !restarts && err != nil {
			t.Errorf("the nodes ended with %v (log %q); want a node that could not restart: %v", err, log.String(),
				restarts)
		}
	})
	for _, n := range nodes {
		redfish, admin = append(redfish, n.RedfishAddr().String()), append(admin, n.AdminAddr().String())
	}
	return redfish, admin, log
}

// firstModelled serves m modelled on its first bundle.
func firstModelled(t *testing.T, m *machines.M) *replay {
	t.Helper()
	return modelServed(t, modelledCfg(t, m, m.Bundles(t)[0]))
}

// The identity members a node's capture is given, which the machines' files carry none of.
const (
	plantedModel   = "SYN-MODEL-1"
	plantedBoardID = "00000000-0000-4000-8000-0000000000c1"
	plantedNIC     = "02:00:00:A1:B2:D4"
	plantedCardID  = "00000000-0000-4000-8000-0000000000d1"
)

// identified is the capture of m with identity members added: the system's serial, UUID and model, the manager's UUID and
// a MAC, and the first accelerator's UUID, each where the machine has the resource.
func identified(t *testing.T, m *machines.M) rig {
	t.Helper()
	plants := map[string]map[string]any{m.System(): {"/SerialNumber": plantedSystemSerial, "/UUID": plantedUUID,
		"/Model": plantedModel}}
	if m.Manager() != "" {
		plants[m.Manager()] = map[string]any{"/UUID": plantedBoardID, "/MACAddress": plantedNIC}
	}
	if card := m.Behind("Processor", 0); card != "" {
		plants[card] = map[string]any{"/UUID": plantedCardID}
	}
	return planted(t, m, modelledCfg(t, m, m.Bundles(t)[0]), plants)
}

// identityOf is what a node serves of each identity class: the system's serial, UUID and model, the manager's UUID and
// MAC and, where the machine has accelerators, the first one's serial and UUID.
func identityOf(t *testing.T, m *machines.M, r *replay) map[string]string {
	t.Helper()
	at := [][2]string{{m.System(), "/SerialNumber"}, {m.System(), "/UUID"}, {m.System(), "/Model"}}
	if m.Manager() != "" {
		at = append(at, [2]string{m.Manager(), "/UUID"}, [2]string{m.Manager(), "/MACAddress"})
	}
	if acc := m.Behind("Processor", 0); acc != "" {
		at = append(at, [2]string{acc, "/SerialNumber"}, [2]string{acc, "/UUID"})
	}
	if m.Machine.Platform != "" {
		if _, place := machines.Replaceables(m.PlatformAt(t, m.Bundles(t)[0])); place != "" {
			path, pointer, _ := strings.Cut(place, "#")
			at = append(at, [2]string{path, pointer})
		}
	}
	out := map[string]string{}
	for _, a := range at {
		out[a[0]+"#"+a[1]] = servedLiteral(t, r, a[0], a[1])
	}
	return out
}

// replicasOf serves the two replicas of deployment that cfg's node has, until the test ends.
func replicasOf(t *testing.T, cfg rig, deployment string) []*replay {
	t.Helper()
	nodes, err := cfg.Bind(t, Replicas{Count: 2, Deployment: deployment, Deployed: true}, clock.NewDriven(epoch))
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

// The query tests serve the test roost's relay machine, which holds what they ask of: seven accelerators of three links
// each behind the relay, a processor, three sensors, a seven-entry log and accounts behind the BMC.
const (
	qryAccels = 7 // accelerators of the relayed system
	qryLinks  = 3 // links of each
)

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
	return &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: cfg.Capture}
}

// storedAt is the node's settings that classify the system's asset tag as a stored value, the one place a write of the
// machine's own is kept.
func storedAt(t *testing.T, m *machines.M) rig {
	t.Helper()
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	withClasses(t, map[controller.Place]controller.WriteRule{{Path: m.System(), Pointer: "/AssetTag"}: {
		Class: controller.WriteStored}})
	return cfg
}

// servedMachine serves m with its platform tree at start, the machine switches on turned on in its capture, on a clock
// set to at.
func servedMachine(t *testing.T, m *machines.M, start bundleStep, at time.Time) *machineNode {
	t.Helper()
	return servedTaken(t, m, "", start, at)
}

// serving builds a node and serves it until the test ends.
func serving(t *testing.T, cfg rig) *Node {
	t.Helper()
	return servingOn(t, cfg, clock.NewDriven(epoch))
}

// servingOn is serving on clk.
func servingOn(t *testing.T, cfg rig, clk clock.Clock) *Node {
	t.Helper()
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	nodetest.Serving(t, n)
	return n
}

const (
	oneAccount = `[{"id":"1","userName":"u","roleId":"Administrator","configured":true,"enabled":true,` +
		`"digest":"` + digestHex + `","failures":0,"failed":"0001-01-01T00:00:00Z",` +
		`"lockedUntil":"0001-01-01T00:00:00Z"}]`
	digestHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
)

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
