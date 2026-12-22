// SPDX-License-Identifier: BSD-3-Clause

// Package e2e_test pins, through a running node, the rules that other packages own: the headers, tags, sessions and
// limits a view serves, how a profile and a capture's defects shape what a client reads, and what a machine and a
// platform answer to a write, and the node's own composition: its lives, levels, schedule, surface and pins. It sees
// node's exported API, and under the testhooks tag the few test-only exports of export_testhooks.go. The rig and the
// replay below repeat node's own test rig, since a helper that builds a node cannot live in nodetest, which node's tests
// import.
package e2e_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node"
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

	Capture   *importer.Store
	Profiles  profile.Table
	Platform  string // the platform tree to model the capture on; none replays
	Bundle    string
	PinWrites bool
	Level     func(bundle string) (*admission.Resolved, error)
	Host      *node.HostVM
	Emulate   *node.EmulatedBMC
	roost     string // the roost the families and the platform tree come from; tyto's test roost for a replay where empty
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
func (c rig) config() node.Config {
	cfg := node.Config{RedfishAddr: c.RedfishAddr, AdminAddr: c.AdminAddr, IPMIAddr: testkit.Loopback(),
		AdminToken: c.AdminToken, Seed: c.Seed, Accounts: c.Accounts, Generated: c.Generated,
		Index: c.Index, Level: c.Level, Host: c.Host,
		Emulate: c.Emulate}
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
func (c rig) New(t testing.TB, clk clock.Clock) (*node.Node, error) {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return nil, err
	}
	return node.New(res, c.config(), clk)
}

// Bind binds the rig's nodes as the one Bind does.
func (c rig) Bind(t testing.TB, r node.Replicas, clk clock.Clock) ([]*node.Node, error) {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return nil, err
	}
	return node.Bind(res, c.config(), r, clk)
}

// Check is the rig's start checked as the one Check does.
func (c rig) Check(t testing.TB) error {
	t.Helper()
	res, err := c.resolved(t)
	if err != nil {
		return err
	}
	return node.Check(res)
}

// replay is a node serving a capture, the clock it runs on, a client of its Redfish listener, and the account the
// client reads as.
type replay struct {
	n       *node.Node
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

// qryServed is the machine's family with every query served, three levels deep.
func qryServed(t *testing.T) profile.Table { return qryQueries(t, servedQueries(3), servedQueries(3)) }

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

// credentials are the Basic credentials of r's account, or none when it has none.
func (r *replay) credentials() []wire.Header {
	if r.account.UserName == "" {
		return nil
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(r.account.UserName+":"+r.account.Password))
	return []wire.Header{{Name: "Authorization", Value: basic}}
}

// request is method on target as r's account sends it: its credentials, then the headers hs, then body as JSON when
// one is given.
func (r *replay) request(method, target string, hs []wire.Header, body ...string) *wire.Request {
	req := &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1",
		Headers: slices.Concat([]wire.Header{{Name: "Host", Value: "bmc"}}, r.credentials(), hs)}
	if len(body) > 0 {
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/json"},
			wire.Header{Name: "Content-Length", Value: fmt.Sprint(len(body[0]))})
		req.Body = strings.NewReader(body[0])
	}
	return req
}

// send is the answer to req as it came off the wire.
func (r *replay) send(t *testing.T, req *wire.Request) *wire.Response {
	t.Helper()
	var got []byte
	resp, _, err := r.client.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
		var err error
		got, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		t.Fatalf("%s %.80s: %v", req.Method, req.Target, err)
	}
	resp.Body = got
	return resp
}

// fetch sends method on path as r's account, with r's extra headers and body when one is given.
func (r *replay) fetch(t *testing.T, method, path string, body ...string) *wire.Response {
	t.Helper()
	return r.send(t, r.request(method, path, r.extra, body...))
}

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

// replicasOf serves the two replicas of deployment that cfg's node has, until the test ends.
func replicasOf(t *testing.T, cfg rig, deployment string) []*replay {
	t.Helper()
	nodes, err := cfg.Bind(t, node.Replicas{Count: 2, Deployment: deployment, Deployed: true}, clock.NewDriven(epoch))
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

// relayedAs is the id of the controller r's profile relays.
func relayedAs(r *replay) answerer.ID { return answerer.ID(relayedBy(r.profile)) }

// qryDump is the machine's records, written to a new file.
func qryDump(t *testing.T) string {
	t.Helper()
	m := machines.Named(t, "relay")
	return m.Crawl(t, fixtures.CrawlDir)
}
