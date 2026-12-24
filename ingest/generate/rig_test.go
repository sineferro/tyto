// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// relayID is the relayed controller's id in the profiles and captures the tests make; a machine's own is its family's.
const relayID = "satellite"

// relayIn is the id of the one controller p relays.
func relayIn(p profile.Profile) answerer.ID {
	for id := range p.Relays {
		return answerer.ID(id)
	}
	return answerer.Unknown
}

const complete = "SystemHardwareInitializationComplete"

// host is the modelled host: POST in three states, each held a second, ending at boot complete.
var host = machine.Host{Post: []machine.Step{{State: "PrimaryProcessorInitializationStarted", For: time.Second},
	{State: "MemoryInitializationStarted", For: time.Second}, {State: complete}}, Complete: complete,
	OS: machine.OSHonours, Shutdown: time.Second}

// notReady is the body the BMC answers a relayed path with while the relay is shut.
const notReady = `{"error":{"code":"Base.1.0.ServiceTemporarilyUnavailable","message":"The relay is not ready."}}`

// tierOne is the profile the rigs write by: a BMC and a relayed controller, each tagging a changed body in its own
// digits and writing readings in its own forms.
func tierOne(skew time.Duration) profile.Profile {
	forms := func(n map[profile.Surface]profile.Number) map[profile.Surface]profile.Value[profile.Number] {
		out := map[profile.Surface]profile.Value[profile.Number]{}
		for s, v := range n {
			out[s] = profile.Value[profile.Number]{V: v, From: profile.Manual}
		}
		return out
	}
	asCaptured := forms(map[profile.Surface]profile.Number{profile.SensorReading: profile.AsCaptured,
		profile.Legacy: profile.AsCaptured, profile.Listed: profile.AsCaptured, profile.Report: profile.AsCaptured})
	expand := func(levels int) profile.Queries {
		return profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{"": {From: profile.Manual,
			V: profile.Expansion{Levels: levels, Refusal: profile.Refusal{Status: 501, Form: profile.Redfish,
				Message: "QueryNotSupportedOnResource"}}}}}
	}
	return profile.Profile{
		Queries: expand(2),
		Bodies: profile.Bodies{Numbers: asCaptured, UnreadNull: profile.Value[bool]{V: true, From: profile.Manual},
			ETag: profile.Value[profile.ETag]{V: profile.ETag{Digits: 24}, From: profile.Manual}},
		Relays: map[string]profile.Relay{relayID: {
			Skew:     profile.Value[time.Duration]{V: skew, From: profile.Manual},
			Queries:  expand(3),
			NotReady: profile.Value[string]{V: notReady, From: profile.Manual},
			Bodies: profile.Bodies{
				ETag:       profile.Value[profile.ETag]{V: profile.ETag{Digits: 10, Upper: true}, From: profile.Manual},
				UnreadNull: profile.Value[bool]{V: true, From: profile.Manual},
				Numbers: forms(map[profile.Surface]profile.Number{profile.SensorReading: profile.Shortest,
					profile.Listed: profile.AsCaptured, profile.Report: profile.AsCaptured})},
		}},
	}
}

// rig is a modelled node as these tests compose it: a scripted machine, or the platform's holding its state, and a BMC
// relaying to its relayed controller behind the host's boot complete, both writing through the binding.
type rig struct {
	clk           *clock.Driven
	m             machine.Machine
	script        *machinetest.Machine // nil on the platform's machine
	bmc, relayCtl *controller.Sim
	b             generate.Binding
	store         *importer.Store
	p             profile.Profile
	owned         func(path string) answerer.ID
	queried       func(importer.Resource) answerer.ID
}

// recipe is what a rig is composed of: the capture its controllers answer from, who answered each path, the profile it
// writes by and, for the platform's machine, the platform and the rows it states beside the platform's own.
type recipe struct {
	store  *importer.Store
	inputs []quantity.Resource
	owner  func(path string) answerer.ID
	// queried is the controller that answered a query's answer; it is the owner of the path where the capture says no more.
	queried func(importer.Resource) answerer.ID
	// aliases are where the family says a sensor resource gives its number; the crafted family's where none is given.
	aliases *profile.Aliases
	p       profile.Profile
	pl      *platform.Platform // nil for a scripted machine
	stated  []platform.StatedRow
}

// scripted is a rig on a scripted machine holding the binding's state.
func scripted(t *testing.T, sp recipe) *rig { return compose(t, sp, true, 0) }

// compose is the rig of sp on a scripted machine when scripted is set, else on the platform's machine with seed.
func compose(t *testing.T, sp recipe, scripted bool, seed uint64) *rig {
	t.Helper()
	if !scripted && sp.pl == nil {
		t.Fatal("the machine has no platform tree: its case needs the platform")
	}
	stated := slices.Clone(sp.stated)
	if sp.pl != nil {
		for _, name := range []string{"bmc", string(relayIn(sp.p))} {
			if set := sp.pl.Sets[name]; set != nil {
				stated = append(stated, set.Stated...)
			}
		}
	}
	numbers := nums
	if sp.aliases != nil {
		numbers = *sp.aliases
	}
	b, err := generate.Generate(sp.inputs, stated, numbers)
	if err != nil {
		t.Fatal(err)
	}
	initial := b.State
	if sp.pl != nil {
		b, initial, err = b.Initial(&sp.pl.Hardware, sp.pl.Bundle.Components)
		if err != nil {
			t.Fatal(err)
		}
	}
	vals := map[statekey.Key]machine.Value{}
	for k, v := range initial {
		vals[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	if scripted {
		// The host is up, so the relay is open: a scripted machine holds what the capture was taken with.
		vals["host.power"] = machine.Value{Text: statekey.PowerOn, Validity: machine.Valid}
		vals["host.boot-progress"] = machine.Value{Text: complete, Validity: machine.Valid}
	}
	r := &rig{clk: clock.NewDriven(crawled.Add(time.Hour)), b: b, store: sp.store, p: sp.p, owned: sp.owner,
		queried: sp.queried}
	if r.queried == nil {
		r.queried = func(res importer.Resource) answerer.ID { return sp.owner(res.Path) }
	}
	if scripted {
		r.script = machinetest.New(r.clk, vals)
		r.m = r.script
	} else {
		hosts := map[string]machine.Host{"host": host}
		acts := []machine.Command{{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a", On: true}},
			{From: machine.Source{Kind: machine.Operator}, Act: machine.Power{Computer: "host", Op: machine.On}}}
		settled, _, err := machine.Settle(machine.Config{SKU: "modelled", Hardware: &sp.pl.Hardware, State: vals, Hosts: hosts,
			History: 1 << 12}, acts)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(vals, settled)
		m, err := machine.New(machine.Config{SKU: "modelled", Hardware: &sp.pl.Hardware, State: vals, Clock: r.clk,
			Seed: seed, Hosts: hosts, History: 1 << 12})
		if err != nil {
			t.Fatal(err)
		}
		r.m = m
	}
	reports, err := controller.NewReports(r.m, r.clk, b.Entries())
	if err != nil {
		t.Fatal(err)
	}
	rid := relayIn(r.p)
	relayed := func(path string) bool { return r.owner(path) == rid }
	cb := b.Bind(r.p, func(path string) string { return string(r.owner(path)) })
	cb.Report = reports.Read
	read := func(q profile.Queries) controller.Option {
		return controller.WithQueries(controller.Reads{Queries: q, From: storeReads{r},
			Bounds: rfbody.Bounds{Bodies: 1 << 10, Bytes: 16 << 20}, Bounded: func() {}})
	}
	relay := r.p.Relays[string(rid)]
	r.relayCtl, err = controller.New(source{r, rid}, relay.Errors, r.m, r.clk, controller.WithBinding(cb),
		read(relay.Queries))
	if err != nil {
		t.Fatal(err)
	}
	r.bmc, err = controller.New(source{r, answerer.BMC}, r.p.Errors, r.m, r.clk, controller.WithBinding(cb),
		read(r.p.Queries), controller.WithRelays(func(path string) controller.Relayer {
			if !relayed(path) {
				return nil
			}
			return gated{owner: r.relayCtl, skew: relay.Skew.V, host: "host", complete: host.Complete,
				notReady: []byte(relay.NotReady.V), queries: relay.Queries}
		}))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// notReady is the body the BMC answers a relayed path with while the relay is shut, as the profile says.
func (r *rig) notReady() string { return r.p.Relays[string(relayIn(r.p))].NotReady.V }

// owner is the controller that answered path in the capture, the BMC where nothing was.
func (r *rig) owner(path string) answerer.ID { return r.owned(path) }

// source is what one controller of the capture answered.
type source struct {
	r *rig
	c answerer.ID
}

func (x source) resource(path string) (importer.Resource, bool) {
	res, ok := x.r.store.Resource(path)
	if !ok {
		res, ok = x.r.store.Failure(path)
	}
	return res, ok && x.r.owner(path) == x.c
}

func (x source) Captured(path string) (controller.Resource, bool) {
	r, ok := x.resource(path)
	if !ok {
		return controller.Resource{}, false
	}
	return answer(r), true
}

func (x source) Query(path, query string) (controller.Resource, bool) {
	r, ok := x.r.store.Query(path, query)
	if !ok || x.r.queried(r) != x.c {
		return controller.Resource{}, false
	}
	return answer(r), true
}

func (source) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }

// Head is the head the root was answered with, less what is the root's own.
func (x source) Head() []wire.Header {
	r, _ := x.r.store.Resource("/redfish/v1")
	var out []wire.Header
	for _, h := range answer(r).Header {
		switch strings.ToLower(h.Name) {
		case "etag", "date", "content-length", "allow", "link":
		default:
			out = append(out, h)
		}
	}
	return out
}

// gated is the relay to the relayed controller: open while the host is at its boot complete, dating the owner's answers
// skew behind the BMC's own.
type gated struct {
	owner    *controller.Sim
	skew     time.Duration
	host     string
	complete string
	notReady []byte
	queries  profile.Queries
}

func (g gated) Open(s machine.Instant) bool {
	return machine.BootComplete(s, g.host, g.complete)
}

func (g gated) Relay(ctx context.Context, req *controller.Request, view controller.View) controller.Answer {
	a := g.owner.Answer(ctx, req, view)
	a.Header = controller.Dated(a.Header, view.Machine.Now().Add(-g.skew))
	return a
}

func (g gated) Failure(path string, status int, view controller.View) controller.Answer {
	a := g.owner.Failure(path, status)
	a.Header = controller.Dated(a.Header, view.Machine.Now().Add(-g.skew))
	return a
}

func (g gated) NotReady() []byte { return g.notReady }

func (g gated) Queries() profile.Queries { return g.queries }

func (gated) Owner() *controller.Sim { return nil }

// storeReads are the capture's reads beyond a controller's own answers.
type storeReads struct{ r *rig }

func (x storeReads) Resource(path string) (controller.Resource, bool) {
	r, ok := x.r.store.Resource(path)
	return answer(r), ok && r.Status/100 == 2
}

func (storeReads) NotReady(string) ([]byte, bool) { return nil, false }

func (storeReads) Expands() []controller.QueryAnswer { return nil }

func (x storeReads) Asked(path, raw string) (controller.Resource, bool) {
	r, ok := x.r.store.Query(path, raw)
	return answer(r), ok
}

func (storeReads) Conditional(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}

// get is the BMC's answer to a GET of target, its query after "?", the parts of a body built in parts joined.
func (r *rig) get(t *testing.T, target string) controller.Answer {
	t.Helper()
	path, query, _ := strings.Cut(target, "?")
	a := r.bmc.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: query})
	for _, p := range a.Parts {
		a.Body = append(slices.Clip(a.Body), p...)
	}
	a.Parts = nil
	if a.Done != nil {
		a.Done()
	}
	return a
}

// set has the scripted machine change keys to the values given, valid.
func (r *rig) set(kv ...string) {
	var cs []machine.Change
	for i := 0; i < len(kv); i += 2 {
		k, err := statekey.Parse(kv[i])
		if err != nil {
			panic(err)
		}
		cs = append(cs, machine.Change{Key: k, Value: machine.Value{Text: kv[i+1], Validity: machine.Valid}})
	}
	r.script.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, cs...)
}

// hold has the machine hold signal at text: the scripted one publishes it, the platform's takes the operator's act.
func (r *rig) hold(t *testing.T, signal, text string) {
	t.Helper()
	if r.script != nil {
		r.set(statekey.Quantity(signal).String(), text)
		return
	}
	r.do(t, machine.SetSignal{Quantity: signal, Text: text})
}

// do has the platform's machine apply c from the operator.
func (r *rig) do(t *testing.T, act machine.Act) {
	t.Helper()
	if res := r.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: act}); res.Outcome != machine.Applied {
		t.Fatalf("%+v: %+v", act, res)
	}
}

// region is a region's state as the machine holds it.
func (r *rig) region(key statekey.Key) string {
	v, _ := r.m.View().Value(key)
	return v.Text
}

// off powers the host off and lets the readings take a tick.
func (r *rig) off(t *testing.T) {
	t.Helper()
	r.do(t, machine.Power{Computer: "host", Op: machine.Off})
	r.clk.Advance(time.Second)
	if r.region("host.power") != statekey.PowerOff {
		t.Fatalf("host power %s after power off", r.region("host.power"))
	}
}

// crawl is every captured resource as the BMC answers it, by path.
func (r *rig) crawl(t *testing.T) map[string]controller.Answer {
	t.Helper()
	out := map[string]controller.Answer{}
	for _, res := range r.store.Resources() {
		out[res.Path] = r.get(t, res.Path)
	}
	return out
}

// changes are the pointers whose literal differs between two crawls, by path; a body whose shape changed lists
// "shape".
func changes(was, is map[string]controller.Answer) map[string][]string {
	out := map[string][]string{}
	for path, a := range was {
		b := is[path]
		if bytes.Equal(a.Body, b.Body) {
			continue
		}
		ps, ok := moved(a.Body, b.Body)
		if !ok {
			ps = []string{"shape"}
		}
		out[path] = slices.DeleteFunc(ps, func(p string) bool { return p == "/@odata.etag" })
	}
	return out
}

// literal is body's literal at pointer.
func literal(t *testing.T, body []byte, pointer string) string {
	t.Helper()
	sc, ok := scalars(body)
	if !ok {
		t.Fatalf("an unreadable body: %.200s", body)
	}
	return strings.TrimPrefix(sc[pointer], sc[pointer][:min(1, len(sc[pointer]))])
}

// entryAt is the index of the report entry whose MetricId is id.
func entryAt(t *testing.T, body []byte, id string) int {
	t.Helper()
	for i := 0; ; i++ {
		got := literal(t, body, fmt.Sprintf("/MetricValues/%d/MetricId", i))
		if got == "" {
			t.Fatalf("no entry %s", id)
		}
		if got == `"`+id+`"` {
			return i
		}
	}
}

// lengthMoved is how much longer the literals at ps are in is than in was.
func lengthMoved(was, is []byte, ps []string) int {
	a, _ := scalars(was)
	b, _ := scalars(is)
	n := 0
	for _, p := range ps {
		n += len(b[p]) - len(a[p])
	}
	return n
}

func header(h []wire.Header, name string) string {
	for _, x := range h {
		if strings.EqualFold(x.Name, name) {
			return x.Value
		}
	}
	return ""
}

func names(h []wire.Header) []string {
	var out []string
	for _, x := range h {
		out = append(out, x.Name)
	}
	return out
}

// typedHead is the head the BMC answers a Redfish error with, Date last.
func typedHead(r *rig) []wire.Header {
	h := slices.Clone(source{r, answerer.BMC}.Head())
	return append(h, wire.Header{Name: "Date"})
}

// relayedBy says a path is the relayed controller's when its name holds the relay's mark.
func relayedBy(path string) answerer.ID {
	if strings.Contains(path, "/RELAY_") {
		return answerer.ID(relayID)
	}
	return answerer.BMC
}

// craftedStore is a capture of bodies, each answered with the head its controller gives, imported with no family.
func craftedStore(t *testing.T, bodies map[string]string) *importer.Store {
	t.Helper()
	var records []answerer.Record
	add := func(path, body string) {
		head := []answerer.Header{{Name: "Allow", Value: "GET"}, {Name: "ETag", Value: `"0123456789abcdef01234567"`},
			{Name: "Content-Type", Value: "application/json; charset=UTF-8"},
			{Name: "Date", Value: "Mon, 01 Dec 2025 07:59:41 GMT"}}
		if relayedBy(path) == answerer.ID(relayID) {
			head = []answerer.Header{{Name: "Allow", Value: "GET"}, {Name: "ETag", Value: `"7C41E09B2D"`},
				{Name: "Pragma", Value: "no-cache"}, {Name: "Content-Type", Value: "application/json"},
				{Name: "Date", Value: "Mon, 01 Dec 2025 07:59:38 GMT"}}
		}
		head = append(head, answerer.Header{Name: "Content-Length", Value: fmt.Sprint(len(body))})
		records = append(records, answerer.Record{Path: path, Status: 200, Headers: head, Body: []byte(body)})
	}
	add("/redfish/v1", `{"@odata.id":"/redfish/v1"}`)
	for _, p := range slices.Sorted(maps.Keys(bodies)) {
		add(p, bodies[p])
	}
	s, _, err := importer.ImportRecords(records, importer.Options{})
	if err != nil {
		t.Fatalf("the crafted capture does not import: %v", err)
	}
	return s
}

// craftedRecipe is a scripted rig's recipe over bodies, a path holding RELAY_ answered by the relayed controller.
func craftedRecipe(t *testing.T, bodies map[string]string, stated ...platform.StatedRow) recipe {
	t.Helper()
	s := craftedStore(t, bodies)
	var rs []quantity.Resource
	for _, r := range s.Resources() {
		if r.Path != "/redfish/v1" {
			rs = append(rs, quantity.Resource{Path: r.Path, Body: r.Body, Controller: string(relayedBy(r.Path))})
		}
	}
	return recipe{store: s, inputs: rs, owner: relayedBy, p: tierOne(3 * time.Second), stated: stated}
}

// machineRecipe is the recipe of the platform's machine over what its roost says: the capture its builder makes, each
// path answered by the controller the importer's vote names for it by the family's marks, the profile the family's
// relayed controller gives for the skew, the tag and the not-ready body, and the platform tree it names.
func machineRecipe(t *testing.T, m *machines.M) recipe {
	t.Helper()
	s, _ := capturedStore(t, m, fixtures.CrawlDir)
	owner := func(path string) answerer.ID {
		r, ok := s.Resource(path)
		if !ok {
			r, _ = s.Failure(path)
		}
		return cmp.Or(r.Controller, answerer.BMC)
	}
	var rs []quantity.Resource
	for _, r := range s.Resources() {
		rs = append(rs, quantity.Resource{Path: r.Path, Body: r.Body, Controller: string(owner(r.Path))})
	}
	p := tierOne(0)
	relay, id := p.Relays[relayID], m.RelayID(t)
	given := m.Families(t).Defaults[m.Machine.Family].Relays[id]
	relay.Skew, relay.Bodies.ETag, relay.NotReady = given.Skew, given.Bodies.ETag, given.NotReady
	p.Relays = map[string]profile.Relay{id: relay}
	var pl *platform.Platform
	if m.Machine.Platform != "" {
		pl = m.PlatformAt(t, m.Bundles(t)[0])
	}
	aliases := m.Families(t).Rules[m.Machine.Family].Aliases
	return recipe{store: s, inputs: rs, owner: owner, p: p, pl: pl, aliases: &aliases}
}

// treed is r, or a failure for a machine that has no platform tree.
func treed(t *testing.T, r recipe) recipe {
	t.Helper()
	if r.pl == nil {
		t.Fatal("the machine has no platform tree: its case needs the platform")
	}
	return r
}
