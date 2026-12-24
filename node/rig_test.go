// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/local"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// rig is what a test holds of a node before its start is resolved: the node's own settings, the capture a test imported
// and where it came from, the families it is served on, and the platform tree and bundle it is modelled on.
type rig struct {
	RedfishAddr string
	AdminAddr   string
	AdminToken  string
	Seed        []byte
	Accounts    []controller.Account
	Generated   bool
	Index       int
	Log         *guardedBuffer
	view        recorded.Store

	Capture    *importer.Store
	Profiles   profile.Table
	Platform   string // the platform tree to model the capture on; none replays
	Bundle     string
	PinWrites  bool
	Level      func(bundle string) (*admission.Resolved, error)
	Host       *HostVM
	Emulate    *EmulatedBMC
	EmulateHMC *EmulatedBMC
	roost      string // the roost the families and the platform tree come from; tyto's test roost for a replay where empty
}

// origin is where a capture a test imported came from.
type origin struct {
	dir, family string
	report      importer.Report
}

// origins are the captures tests imported, by store, which Resolve imports again from the directory.
var origins sync.Map

// importedAs is the capture at dir imported as family of table, remembered as imported from there.
func importedAs(t *testing.T, dir, family string, table profile.Table) *importer.Store {
	t.Helper()
	s, rep, err := importer.Import(dir, importer.Options{Family: family, Families: table})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	origins.Store(s, origin{dir, family, rep})
	return s
}

// storedAs is the capture of a as family of table imports it, remembered as imported from its directory.
func storedAs(t *testing.T, a answers, family string, table profile.Table) *importer.Store {
	t.Helper()
	return importedAs(t, nodetest.DumpedAnswers(t, a), family, table)
}

// importedFrom is importedAs for a caller that wants the error.
func importedFrom(dir, family string, table profile.Table) (*importer.Store, error) {
	s, rep, err := importer.Import(dir, importer.Options{Family: family, Families: table})
	if err == nil {
		origins.Store(s, origin{dir, family, rep})
	}
	return s, err
}

// sessionStore imports a as a capture of sessionFamily.
func sessionStore(t *testing.T, a answers) *importer.Store {
	t.Helper()
	return storedAs(t, a, sessionFamily, local.TestRoost(t))
}

// config is the node's own settings.
func (c rig) config() Config {
	cfg := Config{RedfishAddr: c.RedfishAddr, AdminAddr: c.AdminAddr, IPMIAddr: testkit.Loopback(),
		AdminToken: c.AdminToken, Seed: c.Seed, Accounts: c.Accounts, Generated: c.Generated,
		Index: c.Index, view: c.view, Level: c.Level, Host: c.Host, Emulate: c.Emulate,
		EmulateHMC: c.EmulateHMC}
	if c.Log != nil {
		cfg.Log = c.Log
	}
	return cfg
}

// resolved is the start the rig holds, resolved as the roost does where the capture and the families are the roost's own,
// and assembled from its parts where a test has changed them or derived the capture, which needs the test hooks. A rig
// with no capture resolves to none.
func (c rig) resolved(t testing.TB) (*admission.Resolved, error) {
	t.Helper()
	if c.Capture == nil {
		return nil, nil
	}
	if c.Platform != "" && c.roost == "" {
		t.Fatal("a modelled rig names the roost its platform tree is of")
	}
	o, ok := origins.Load(c.Capture)
	if !ok {
		return assembled(t, c, origin{})
	}
	from := o.(origin)
	if len(c.Profiles.Defaults) == 0 {
		return admission.Resolve(nil, admission.Request{Platform: c.Platform, Bundle: c.Bundle,
			Capture: &admission.Capture{Dir: from.dir}, Family: from.family, Pin: c.PinWrites})
	}
	req := admission.Request{Platform: c.Platform, Bundle: c.Bundle, Capture: &admission.Capture{Dir: from.dir},
		Family: from.family, Pin: c.PinWrites}
	if res, err, ok := admitted.ResolvedAs(t, c.roost, c.Profiles, req); ok {
		return res, err
	}
	return assembled(t, c, from)
}

// New is the node of the rig's start, as the one New builds.
func (c rig) New(t testing.TB, clk clock.Clock) (*Node, error) {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return nil, err
	}
	return New(res, c.config(), clk)
}

// Bind binds the rig's nodes as the one Bind does.
func (c rig) Bind(t testing.TB, r Replicas, clk clock.Clock) ([]*Node, error) {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return nil, err
	}
	return Bind(res, c.config(), r, clk)
}

// Check is the rig's start checked as the one Check does.
func (c rig) Check(t testing.TB) error {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return err
	}
	return Check(res)
}

// replay is a node serving a capture, the clock it runs on, a client of its Redfish listener, and the account the
// client reads as.
type replay struct {
	n       *Node
	clk     *clock.Driven
	store   *importer.Store
	profile profile.Profile
	marks   profile.Fingerprint // what tells the controller that answered, by its head
	client  *wire.Client
	account controller.Account
	extra   []wire.Header // sent with every request, after the account's
}

// replaying serves s on the profiles of table, as the family it was imported as.
func replaying(t *testing.T, s *importer.Store, table profile.Table) *replay {
	t.Helper()
	return replayingOn(t, s, table, nil)
}

// replayingOn is replaying with edit applied to the node's settings.
func replayingOn(t *testing.T, s *importer.Store, table profile.Table, edit func(*rig)) *replay {
	t.Helper()
	clk := clock.NewDriven(epoch)
	cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret, Capture: s,
		Profiles: table, Accounts: []controller.Account{replayAccount}}
	if edit != nil {
		edit(&cfg)
	}
	n := servingOn(t, cfg, clk)
	k, _ := s.Key()
	p, _ := table.Select(profile.Key{Family: s.Family(), Line: k.Line, Channel: k.Channel, Version: k.Version})
	return &replay{n: n, clk: clk, store: s, profile: p, marks: marksOf(table, s),
		client: wireClient(t, n.RedfishAddr().String()), account: replayAccount}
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

// capturedCfg is the settings of a node of m serving its capture with the switches on turned on, and no model.
func capturedCfg(t *testing.T, m *machines.M, on ...string) rig {
	t.Helper()
	table := m.Families(t)
	s, err := capturedStore(t, m, on, table)
	if err != nil {
		t.Fatalf("machine %s: %v", m.Name, err)
	}
	return rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret, Capture: s,
		Profiles: table, Accounts: []controller.Account{replayAccount}, Seed: []byte("modelled"), roost: m.Roost}
}

// modelledCfg is capturedCfg modelled on m's platform tree at bundle; with no switches named, those of m's start there.
func modelledCfg(t *testing.T, m *machines.M, bundle string, on ...string) rig {
	t.Helper()
	if len(on) == 0 {
		on = m.On(t, bundle)
	}
	cfg := capturedCfg(t, m, on...)
	cfg.Platform, cfg.Bundle = m.Machine.Platform, bundle
	return cfg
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

// planted is cfg with the capture's body at each path given the value at each pointer of its plants, as the machine's own
// capture has it otherwise: members the machine files carry none of, or a block a case needs.
func planted(t *testing.T, m *machines.M, cfg rig, plants map[string]map[string]any) rig {
	t.Helper()
	dump := redumped(t, m.Crawl(t, fixtures.CrawlDir), func(recs []answerer.Record) []answerer.Record {
		for path, members := range plants {
			i := recordAt(t, recs, path)
			var body map[string]any
			testkit.Must(t, json.Unmarshal(recs[i].Body, &body))
			for pointer, v := range members {
				at, last := body, ""
				segs := strings.Split(pointer, "/")[1:]
				for _, seg := range segs[:len(segs)-1] {
					if _, ok := at[seg].(map[string]any); !ok {
						at[seg] = map[string]any{}
					}
					at = at[seg].(map[string]any)
				}
				last = segs[len(segs)-1]
				at[last] = v
			}
			out, err := json.Marshal(body)
			testkit.Must(t, err)
			recs[i].Body = out
		}
		return recs
	})
	cfg.Capture = importedAs(t, dump, m.Machine.Family, cfg.Profiles)
	return cfg
}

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
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			nodetest.Within(t, done)
		})
		out = append(out, &replay{n: n, client: wireClient(t, n.RedfishAddr().String()), account: replayAccount})
	}
	return out
}

// The shared helpers, under the names the tests use.
const (
	adminSecret = nodetest.AdminSecret
	failsafe    = nodetest.Failsafe
)

type (
	answers       = nodetest.Answers
	guardedBuffer = nodetest.GuardedBuffer
)

var (
	crawled       = nodetest.Crawled
	epoch         = nodetest.Epoch
	replayAccount = nodetest.ReplayAccount

	dumped  = nodetest.Dumped
	getWith = nodetest.GetWith

	loginAt = nodetest.LoginAt

	readWhole = nodetest.ReadWhole
	rootDump  = nodetest.RootDump
	sent      = nodetest.Sent
	writeAt   = nodetest.WriteAt
)

// relayedAs is the id of the controller r's profile relays.
func relayedAs(r *replay) answerer.ID { return answerer.ID(relayedBy(r.profile)) }

// The query tests serve the test roost's relay machine, which holds what they ask of: seven accelerators of three links
// each behind the relay, a processor, three sensors, a seven-entry log and accounts behind the BMC.
const (
	qryAccels = 7 // accelerators of the relayed system
	qryLinks  = 3 // links of each
)

// qryRaw is the machine's records, which holds no query, imported as its family.
func qryRaw(t *testing.T) *importer.Store {
	t.Helper()
	m := machines.Named(t, "relay")
	s, err := importedMachine(t, m, fixtures.CrawlDir, nil, m.Families(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// qryProbedDir is the machine's capture directory with the probes the second pass sends, written to a new directory.
func qryProbedDir(t *testing.T) string {
	t.Helper()
	tree := machines.Named(t, "relay").Tree(t)
	return fixtures.SanitizedTree(t, fixtures.CaptureDirPasses, tree, fixtures.Tree{Seed: 7, Now: crawled}).Dir
}

// qryProbed is the machine's capture with the probes, imported.
func qryProbed(t *testing.T) *importer.Store { return qryImport(t, qryProbedDir(t)) }

// qryDump is the machine's records, written to a new file.
func qryDump(t *testing.T) string {
	t.Helper()
	m := machines.Named(t, "relay")
	return m.Crawl(t, fixtures.CrawlDir)
}

// qryImport imports the capture at path as the machine's family.
func qryImport(t *testing.T, path string) *importer.Store {
	t.Helper()
	m := machines.Named(t, "relay")
	return importedAs(t, path, m.Machine.Family, m.Families(t))
}

// qryQueries is the machine's family with every profile's queries set to bmc and its relay's to relay.
func qryQueries(t *testing.T, bmc, relay profile.Queries) profile.Table {
	t.Helper()
	return queriedTable(machines.Named(t, "relay").Families(t), bmc, relay)
}

// replayMachine serves the capture of m in form, with the switches on turned on, on the families of m's roost. A
// capture directory is sanitized first, as the importer takes none else.
func replayMachine(t *testing.T, m *machines.M, form fixtures.Form, on ...string) *replay {
	t.Helper()
	table := m.Families(t)
	dir := ""
	if form == fixtures.CaptureDir || form == fixtures.CaptureDirPasses {
		dir = m.Sanitized(t, form, on...)
	} else {
		dir = m.Crawl(t, form, on...)
	}
	return replaying(t, importedAs(t, dir, m.Machine.Family, table), table)
}

// modelServed serves cfg on its own clock until the test ends.
func modelServed(t *testing.T, cfg rig) *replay {
	t.Helper()
	clk := clock.NewDriven(epoch)
	n := servingOn(t, cfg, clk)
	return &replay{n: n, clk: clk, store: cfg.Capture, client: wireClient(t, n.RedfishAddr().String()),
		account: replayAccount}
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

// capturedStore is importedMachine of the records, on table.
func capturedStore(t *testing.T, m *machines.M, on []string, table profile.Table) (*importer.Store, error) {
	return importedMachine(t, m, fixtures.CrawlDir, on, table)
}

// importedMachine imports a capture of m in form, with the switches on turned on, as the family m is of; an error for a
// switch the machine lacks.
func importedMachine(t *testing.T, m *machines.M, form fixtures.Form, on []string, table profile.Table) (*importer.Store, error) {
	t.Helper()
	if _, err := m.Machine.Expand(on); err != nil {
		return nil, err
	}
	return importedFrom(m.Crawl(t, form, on...), m.Machine.Family, table)
}

// rootCfg is a config serving the service root alone, as the plain family of the test roost.
func rootCfg(t *testing.T, admin string) rig {
	t.Helper()
	table := local.TestRoost(t)
	return rig{RedfishAddr: testkit.Loopback(), AdminAddr: admin, AdminToken: adminSecret,
		Capture: importedAs(t, rootDump(t), "plain", table), Profiles: table}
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := nodetest.Within(t, done); err != nil {
			t.Errorf("Serve = %v after its context ended, want nil", err)
		}
	})
	return n
}

func pairOf(t *testing.T) *machines.M {
	t.Helper()
	return machines.Named(t, "pair")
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
	stop   context.CancelFunc
	done   chan error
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
	table := s.m.Families(s.t)
	var store *importer.Store
	var err error
	if s.taken != "" {
		store, err = importedFrom(s.taken, s.m.Machine.Family, table)
	} else {
		store, err = capturedStore(s.t, s.m, on, table)
	}
	if err != nil {
		return err
	}
	clk := clock.NewDriven(at)
	cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret, Capture: store,
		Profiles: table, Accounts: []controller.Account{replayAccount}, Seed: []byte("scenario"), Bundle: bundle,
		roost: s.m.Roost}
	if s.m.Has(machines.Platform) {
		cfg.Platform = s.m.Machine.Platform
		cfg.Level = admitted.LevelIn(s.t, s.m.Roost, admission.Request{Platform: cfg.Platform})
	}
	n, err := cfg.New(s.t, clk)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	s.r = &replay{n: n, clk: clk, store: store, client: wireClient(s.t, n.RedfishAddr().String()), account: replayAccount}
	s.stop, s.done, s.bundle = stop, done, bundle
	return nil
}

// close stops the node, if one is serving.
func (s *machineNode) close() {
	if s.stop == nil {
		return
	}
	s.stop()
	if err := nodetest.Within(s.t, s.done); err != nil {
		s.t.Errorf("Serve = %v after its context ended, want nil", err)
	}
	s.stop = nil
}
