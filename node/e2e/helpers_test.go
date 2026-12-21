// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/local"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// profiledAs is table with edit made to the defaults of family and to each of its levels, which a capture at one of them
// is served by in place of the defaults.
func profiledAs(table profile.Table, family string, edit func(*profile.Profile)) profile.Table {
	table.Defaults, table.Images = maps.Clone(table.Defaults), maps.Clone(table.Images)
	p := table.Defaults[family]
	edit(&p)
	table.Defaults[family] = p
	for k, lv := range table.Images {
		if k.Family == family {
			edit(&lv)
			table.Images[k] = lv
		}
	}
	return table
}

// machineReference is m's capture with the probes the second pass sends, on its family with every query served.
func machineReference(t *testing.T, m *machines.M) reference {
	t.Helper()
	table := queriedTable(m.Families(t), servedQueries(3), servedQueries(3))
	dir := fixtures.SanitizedTree(t, fixtures.CaptureDirPasses, m.Tree(t), fixtures.Tree{Seed: 7, Now: crawled}).Dir
	return reference{Name: "machine " + m.Name, Store: importedAs(t, dir, m.Machine.Family, table), Table: table}
}

// probedQuery is the capture holding probes to serve: the relay machine's with its probes. Call it from the top-level
// test.
func probedQuery(t *testing.T) reference {
	return reference{Name: "synthetic", Store: qryProbed(t), Table: qryServed(t)}
}

// craftedForms is a capture of the plain family built here: a collection of two network device functions, one answered
// and one failed in a Redfish error object, and two missing paths, one answered in a page and one empty. Its answers carry
// a stale Date, which a replay never serves.
type craftedForms struct {
	r                         *replay
	members, answered, failed string
	html, empty               string
}

func craftedAnswer(status int, body, contentType string) controller.Resource {
	res := controller.Resource{Status: status, Body: []byte(body),
		Header: []wire.Header{{Name: "OData-Version", Value: "4.0"}, {Name: "Date", Value: staleDate}}}
	if contentType != "" {
		res.Header = append(res.Header, wire.Header{Name: "Content-Type", Value: contentType})
	}
	return res
}

func newCraftedForms(t *testing.T) craftedForms {
	t.Helper()
	c := craftedForms{
		members: "/redfish/v1/Chassis/1/NetworkAdapters/1/NetworkDeviceFunctions",
		html:    "/redfish/v1/Managers/1/Missing",
		empty:   "/redfish/v1/Managers/1/Nothing",
	}
	c.answered, c.failed = c.members+"/1", c.members+"/2"
	failedBody := `{"error":{"code":"Base.1.4.0.GeneralError","message":"x","@Message.ExtendedInfo":[{"MessageId":` +
		`"Base.1.4.0.` + craftedFailure + `"}]}}`
	a := answers{
		c.members: craftedAnswer(200, `{"@odata.id":"`+c.members+`","Members":[{"@odata.id":"`+c.answered+
			`"},{"@odata.id":"`+c.failed+`"}]}`, "application/json"),
		c.answered: craftedAnswer(200, `{"@odata.id":"`+c.answered+`","Id":"1"}`, "application/json"),
		c.failed:   craftedAnswer(404, failedBody, "application/json"),
		c.html:     craftedAnswer(404, "<html>nothing here</html>", "text/html"),
		c.empty:    craftedAnswer(404, "", ""),
	}
	table := local.TestRoost(t)
	c.r = replaying(t, storedAs(t, a, "plain", table), table)
	return c
}

// craftedFailure is the message id of the crafted capture's failed member.
const craftedFailure = "ResourceMissingAtURI"

// ownedBy is the controller of the answerer's vocabulary that the machine file gives the resource at p to: the relayed
// one where its controller goes dark with the host off, else the BMC; on turns the machine's switches on.
func ownedBy(t *testing.T, m *machines.M, p string, on ...string) answerer.ID {
	t.Helper()
	ctl := m.Resource(t, p, on...).Style
	switch tag := m.Machine.Styles[ctl].ETag; {
	case tag != nil && !tag.Quoted:
		return answerer.Unknown // the marks read a quoted tag, and a vote never guesses
	case slices.Contains(m.RelayIDs(t), ctl):
		return answerer.ID(ctl)
	case m.Machine.HostOff != nil && slices.Contains(m.Machine.HostOff.Dark, ctl):
		return m.RelayAnswerer(t)
	}
	return answerer.BMC
}

// family is the profile the machine's roost gives its family.
func family(t *testing.T, m *machines.M) profile.Profile {
	t.Helper()
	p, ok := m.Families(t).Defaults[m.Machine.Family]
	if !ok {
		t.Fatalf("machine %s names the family %s, which its roost lacks", m.Name, m.Machine.Family)
	}
	return p
}

// relayErrors are the error forms the machine's family gives the relayed controller that goes dark with the host off.
func relayErrors(t *testing.T, m *machines.M) profile.Errors {
	t.Helper()
	return family(t, m).Relays[string(ownedBy(t, m, m.Relayed(0)))].Errors
}

// rewritten is the capture directory at path with the body of each record edit names replaced by what edit gives.
func rewritten(t *testing.T, path string, edit map[string]func([]byte) []byte) string {
	t.Helper()
	return redumped(t, path, func(recs []answerer.Record) []answerer.Record {
		seen := 0
		for i := range recs {
			if f, ok := edit[recs[i].Path]; ok {
				seen++
				recs[i].Body = f(slices.Clone(recs[i].Body))
			}
		}
		if seen != len(edit) {
			t.Fatalf("the capture holds %d of the %d records to edit", seen, len(edit))
		}
		return recs
	})
}

// relayName is the controller the machine file relays through: the one it takes dark with the host off.
func relayName(t *testing.T, m *machines.M) string {
	t.Helper()
	if m.Machine.HostOff == nil || len(m.Machine.HostOff.Dark) != 1 {
		t.Fatalf("machine %s relays through no one controller", m.Name)
	}
	return m.Machine.HostOff.Dark[0]
}

type logRow struct {
	Method, Path, Query, Auth string
	Status                    int
	At, Done                  time.Time
}

func manual[T any](v T) profile.Value[T] { return nodetest.Manual(v) }

// editedCfg is capturedCfg modelled on a copy of m's platform tree that edit has changed, at bundle.
func editedCfg(t *testing.T, m *machines.M, bundle string, edit func(tree string)) rig {
	t.Helper()
	cfg := capturedCfg(t, m)
	cfg.roost, cfg.Platform, cfg.Bundle = m.EditedRoost(t, edit), m.Machine.Platform, bundle
	return cfg
}

// dupText is a body that is JSON to a tolerant reader and no JSON to a strict one, which a BMC served.
const dupText = `{"@odata.type":"#Thing.v1_0_0.Thing","Name":"first","Name":"second","Note":"kept as captured"}`

// servedOf is res served on its own clock until the test ends, as one node or as replicas of one deployment.
func servedOf(t *testing.T, res *admission.Resolved, replicas int) []*replay {
	t.Helper()
	cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret,
		Accounts: []controller.Account{replayAccount}, Seed: []byte("modelled")}.config()
	nodes, err := node.Bind(res, cfg, node.Replicas{Count: replicas, Deployment: "deployment-defects", Deployed: true},
		clock.NewDriven(epoch))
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
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("Serve = %v after its context ended", err)
			}
		})
		out = append(out, &replay{n: n, client: wireClient(t, n.RedfishAddr().String()), account: replayAccount})
	}
	return out
}

// captured defects, by the row of run validity that names each.
func rowsOf(r *replay) (rows []string) {
	for _, s := range r.n.Validity().Source {
		if s.Name == "captured defect" {
			rows = append(rows, s.Controller+": "+s.Value.(string)+" from "+s.From)
		}
	}
	return rows
}

func failureAt(t *testing.T, s *importer.Store, p string) importer.Resource {
	t.Helper()
	for _, f := range s.Failures() {
		if f.Path == p {
			return f
		}
	}
	t.Fatalf("the capture holds no failure at %s", p)
	return importer.Resource{}
}

// sessionsWork fails unless a session create and its delete, writes both, still work on r.
func sessionsWork(t *testing.T, r *replay) {
	t.Helper()
	login, _ := json.Marshal(map[string]string{"UserName": r.account.UserName, "Password": r.account.Password})
	created := r.fetch(t, "POST", "/redfish/v1/SessionService/Sessions", string(login))
	loc, _ := value(created.Headers, "Location")
	if _, n := value(created.Headers, "X-Auth-Token"); created.Status != 201 || n != 1 || loc == "" {
		t.Fatalf("a session create = %d, want 201 with a token and a Location", created.Status)
	}
	if got := r.fetch(t, "DELETE", loc); got.Status/100 != 2 {
		t.Errorf("DELETE %s = %d, want 2xx", loc, got.Status)
	}
	if got := r.fetch(t, "GET", loc); got.Status != 404 {
		t.Errorf("GET %s after its delete = %d, want 404", loc, got.Status)
	}
}

// qryEdited is the machine's records as edit leaves its records, imported as its family.
func qryEdited(t *testing.T, edit func([]answerer.Record) []answerer.Record) *importer.Store {
	t.Helper()
	return qryImport(t, redumped(t, qryDump(t), edit))
}

// fanned is the reference capture with the system linking target n times, a pad of pad bytes beside, and target's
// body padded to its own size.
func fanned(t *testing.T, target string, n, pad, size int) *importer.Store {
	t.Helper()
	return qryEdited(t, func(recs []answerer.Record) []answerer.Record {
		if size > 0 {
			i := recordAt(t, recs, target)
			grow := `"TytoGrow":"` + strings.Repeat("g", max(size-len(recs[i].Body)-14, 0)) + `",`
			recs[i].Body = slices.Concat([]byte("{"), []byte(grow), recs[i].Body[1:])
		}
		i := recordAt(t, recs, qrySystem)
		refs := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"`+target+`"},`, n), ",")
		fan := `"TytoPad":"` + strings.Repeat("p", pad) + `","TytoFan":[` + refs + "],"
		recs[i].Body = slices.Concat([]byte("{"), []byte(fan), recs[i].Body[1:])
		return recs
	})
}

// wantDark fails unless r's node answers nothing at all on m: no read, no write, no login.
func wantDark(t *testing.T, r *replay, m *machines.M) {
	t.Helper()
	r.wantDropped(t, "GET", "/redfish/v1")
	r.wantDropped(t, "GET", m.System())
	r.wantDropped(t, "PATCH", m.System(), `{"AssetTag":"dark"}`)
	login, _ := json.Marshal(map[string]string{"UserName": r.account.UserName, "Password": r.account.Password})
	r.wantDropped(t, "POST", "/redfish/v1/SessionService/Sessions", string(login))
}

// darkOf is the controllers status shows held aside, dark at the node's level.
func darkOf(t *testing.T, n served) []string {
	t.Helper()
	var dark []string
	if raw, ok := statusBlock(t, n)["dark"]; ok {
		testkit.Must(t, json.Unmarshal(raw, &dark))
	}
	return dark
}

// desyncing is an edit giving the levels BMC's set at file the desync effects given.
func desyncing(file, effects string) machines.Change {
	return machines.Replace(file, levelsReset, levelsReset+"  desync: {effects: ["+effects+"]}\n")
}

// desyncByName is each controller's desync report in the node's status, by its name.
func desyncByName(t *testing.T, n served) map[string]belief.Report {
	t.Helper()
	var doc struct {
		Desync struct{ Controllers []belief.Report } `json:"desync"`
	}
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "GET", "/admin/v1/status", "")), &doc))
	out := map[string]belief.Report{}
	for _, r := range doc.Desync.Controllers {
		out[r.Controller] = r
	}
	return out
}

// controllersOf is the controllers member of a snapshot, raw.
func controllersOf(t *testing.T, snap string) string {
	t.Helper()
	var top struct{ Controllers json.RawMessage }
	if err := json.Unmarshal([]byte(snap), &top); err != nil {
		t.Fatal(err)
	}
	return string(top.Controllers)
}

func faultList(t *testing.T, n served) []operator.Fault {
	t.Helper()
	code, out := adminSend(t, n, "GET", faultsAt, "")
	var l []operator.Fault
	if code != 200 || json.Unmarshal([]byte(out), &l) != nil {
		t.Fatalf("listing faults = %d %q", code, out)
	}
	return l
}

// pinnedOn serves the records of m's capture with edit applied to its records, on m's own families.
func pinnedOn(t *testing.T, m *machines.M, edit func([]answerer.Record) []answerer.Record, cfg func(*rig)) *replay {
	t.Helper()
	dump := m.Crawl(t, fixtures.CrawlDir)
	if edit != nil {
		dump = redumped(t, dump, edit)
	}
	return replayingOn(t, importedAs(t, dump, m.Machine.Family, m.Families(t)), m.Families(t), cfg)
}

// pinnedBody is body with the member name, as the machine file declares it, set to text: the member is found once or the
// test fails, and the change is a real one.
func pinnedBody(t *testing.T, body []byte, name, declared, text string) []byte {
	t.Helper()
	if declared == text {
		t.Fatalf("the pin of %s to %s changes nothing", name, text)
	}
	return replacedOnce(t, body, `("`+name+`":\s*)`+regexp.QuoteMeta(declared), "${1}"+text)
}

// replacedOnce is b with the one match of pattern replaced by repl, which may name its groups; the test fails unless
// pattern matches exactly once.
func replacedOnce(t *testing.T, b []byte, pattern, repl string) []byte {
	t.Helper()
	re := regexp.MustCompile(pattern)
	if n := len(re.FindAllIndex(b, -1)); n != 1 {
		t.Fatalf("%s matches %d times, want once", pattern, n)
	}
	return re.ReplaceAll(b, []byte(repl))
}

func jsonString(s string) string {
	b, _ := jsontext.AppendQuote(nil, s)
	return string(b)
}

// servedAs fails unless got is want's status and head, but for the Date and the length that frames it, and body. A
// body the pins changed is tagged afresh by the rule of the family's profile for the controller that owns it, in its
// head and where it repeats the captured tag.
func servedAs(t *testing.T, r *replay, what string, got *wire.Response, want importer.Resource, body []byte) {
	t.Helper()
	rule := r.profile.Bodies.ETag.V
	if rl, ok := r.profile.Relays[string(want.Controller)]; ok {
		rule = rl.Bodies.ETag.V
	}
	captured := capturedTag(want.Headers)
	if fresh := rule.Tag(nil, "", captured, want.Body, body); fresh != captured {
		want.Headers = slices.Clone(want.Headers)
		for i, h := range want.Headers {
			if strings.EqualFold(h.Name, "ETag") {
				want.Headers[i].Value = fresh
			}
		}
		repeated := []byte(`"@odata.etag":` + jsonString(captured))
		body = bytes.Replace(body, repeated, []byte(`"@odata.etag":`+jsonString(fresh)), 1)
	}
	unframed := func(h []string) []string {
		return slices.DeleteFunc(h, func(s string) bool { return strings.HasPrefix(strings.ToLower(s), "content-length:") })
	}
	differs(t, what, got.Status, unframed(head(got.Headers)), got.Body, want.Status, unframed(capturedHead(want.Headers)),
		body)
	if n, _ := value(got.Headers, "Content-Length"); n != strconv.Itoa(len(got.Body)) {
		t.Errorf("%s: Content-Length %s for %d bytes", what, n, len(got.Body))
	}
}

const pinnedState = `"Paused"`

// componentOf is the id of the first component of kind in pl.
func componentOf(t *testing.T, pl *platform.Platform, kind string) string {
	t.Helper()
	for _, id := range slices.Sorted(maps.Keys(pl.Hardware.Components)) {
		if pl.Hardware.Components[id].Kind == kind {
			return id
		}
	}
	t.Fatalf("the platform has no %s", kind)
	return ""
}

// relayIDs are ids the relayed controller of a crafted roost takes: one that sorts after the BMC, and one before it.
var relayIDs = []string{"zz1", "aa1"}

// relayedAt is the relay machine of a roost crafted to name its relayed controller id.
func relayedAt(t *testing.T, id string) *machines.M {
	t.Helper()
	ms, err := machines.Of(machines.Crafted(t, machines.RelayedAs(id)...))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "relay" })
	if i < 0 {
		t.Fatal("no relay machine")
	}
	return ms[i]
}

func requestLog(t *testing.T, n served) []operator.Request {
	t.Helper()
	code, out := adminSend(t, n, "GET", "/admin/v1/requests", "")
	var l []operator.Request
	if code != 200 || json.Unmarshal([]byte(out), &l) != nil {
		t.Fatalf("reading the request log = %d %q", code, out)
	}
	return l
}

// tokenOf logs r's account in by a session and returns its token.
func tokenOf(t *testing.T, r *replay) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"UserName": r.account.UserName, "Password": r.account.Password})
	created := r.fetch(t, "POST", "/redfish/v1/SessionService/Sessions", string(body))
	token, _ := value(created.Headers, "X-Auth-Token")
	if created.Status != 201 || token == "" {
		t.Fatalf("a session create = %d, want 201 with a token", created.Status)
	}
	return token
}

// readWith is the status a GET of path in the session of token is answered with.
func readWith(t *testing.T, r *replay, path, token string) int {
	t.Helper()
	req := &wire.Request{Method: "GET", Target: path, Proto: "HTTP/1.1",
		Headers: []wire.Header{{Name: "Host", Value: "bmc"}, {Name: "X-Auth-Token", Value: token}}}
	return r.send(t, req).Status
}

func pinsOf(t *testing.T, raw json.RawMessage) []pinRow {
	t.Helper()
	var rows []pinRow
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		t.Fatalf("pins %s (%v), want a list", raw, err)
	}
	return rows
}

// pinRow is one active pin as status lists it.
type pinRow struct {
	Controller, Path, Pointer string
	MetricProperty            string `json:"metricProperty"`
	MetricID                  string `json:"metricId"`
	Value                     json.RawMessage
	At                        string
}

// feedBody is the operator's body naming m's one external feed.
func feedBody(t *testing.T, m *machines.M) string {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	return fmt.Sprintf(`{"feed":%q}`, nodetest.OnlyKey(t, "power sources", pl.Hardware.Power.Sources))
}

var getWith = nodetest.GetWith

// imageOf is the version the machine's image resource shows.
func imageOf(t *testing.T, r *replay) string {
	t.Helper()
	got := r.fetch(t, "GET", levelsImage)
	var body struct{ Version string }
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %q, want the image", levelsImage, got.Status, got.Body)
	}
	return body.Version
}

// levelRig is the machine named modelled on b1, its roost's bundles one act away; of a copy of the test roost with
// changes made, where any are given.
func levelRig(t *testing.T, name string, changes ...machines.Change) rig {
	t.Helper()
	m := machines.Named(t, name)
	if len(changes) > 0 {
		ms, err := machines.Of(machines.Crafted(t, changes...))
		testkit.Must(t, err)
		m = ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == name })]
	}
	cfg := modelledCfg(t, m, "b1")
	cfg.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: m.Machine.Platform})
	cfg.Seed = []byte("level")
	return cfg
}

// levelsRig is the levels machine modelled on b1, its roost's bundles one act away.
func levelsRig(t *testing.T) rig { return levelRig(t, "levels") }

var loginAt = nodetest.LoginAt

func pairOf(t *testing.T) *machines.M {
	t.Helper()
	return machines.Named(t, "pair")
}

var readWhole = nodetest.ReadWhole

type served = nodetest.Served

// surfaceRig is the levels machine, its BMC given the surface life at both its levels.
func surfaceRig(t *testing.T, life string) rig {
	t.Helper()
	return levelRig(t, "levels", surfacing(levelsL1, life), surfacing(levelsL2, life))
}

// surfaceRigs gives the levels machine with its BMC's surface given a life, built once for each life t asks for: building
// it costs far more than serving a node of it, and a node leaves it as it was.
func surfaceRigs(t *testing.T) func(life string) rig {
	t.Helper()
	built := map[string]rig{}
	return func(life string) rig {
		if _, ok := built[life]; !ok {
			built[life] = surfaceRig(t, life)
		}
		return built[life]
	}
}

// surfacing is an edit giving the levels BMC's set at file the life of its Redfish surface, as a flow mapping.
func surfacing(file, life string) machines.Change {
	return machines.Replace(file, levelsReset, levelsReset+"  surface-life: {redfish: "+life+"}\n")
}

// wantDropped fails unless r's node drops method on path unanswered: its controller down while it boots.
func (r *replay) wantDropped(t *testing.T, method, path string, body ...string) {
	t.Helper()
	req := r.request(method, path, nil, body...)
	if resp, _, err := r.client.Do(context.Background(), req, func(*wire.Response, io.Reader) error { return nil }); err ==
		nil {
		t.Errorf("%s %s = %d, want the connection dropped unanswered", method, path, resp.Status)
	}
}

// wantWriteNotReady fails unless r's node answers a write to path with a 503 while its controller boots.
func (r *replay) wantWriteNotReady(t *testing.T, method, path, body string) {
	t.Helper()
	if got := r.fetch(t, method, path, body); got.Status != http.StatusServiceUnavailable {
		t.Errorf("%s %s = %d, want 503 while the controller boots", method, path, got.Status)
	}
}

// statusOf is the status r's node answers method on path with, sent as fetch sends it: 0 for none, so that a
// goroutine that may outlive its test can call it.
func (r *replay) statusOf(method, path string) int {
	drain := func(_ *wire.Response, b io.Reader) error { _, err := io.Copy(io.Discard, b); return err }
	resp, _, err := r.client.Do(context.Background(), r.request(method, path, r.extra), drain)
	if err != nil {
		return 0
	}
	return resp.Status
}

// later sends method on path with body, on a connection of its own, and gives the status it was answered: 0 for none.
func (r *replay) later(t *testing.T, method, path string, body ...string) <-chan int {
	t.Helper()
	c, req := wireClient(t, r.n.RedfishAddr().String()), r.request(method, path, r.extra, body...)
	req.Once = true
	got := make(chan int, 1)
	go func() {
		resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
			_, err := io.Copy(io.Discard, b)
			return err
		})
		if err != nil {
			got <- 0
			return
		}
		got <- resp.Status
	}()
	return got
}

// launchedNodes binds r's nodes of cfg, on loopback with the test's token, a driven clock and one shared log, and
// serves them until the test ends, when ServeAll must end without an error; it returns their addresses, node by node,
// and the log.
func launchedNodes(t *testing.T, cfg rig, r node.Replicas) (redfish, admin []string, log *guardedBuffer) {
	t.Helper()
	log = &guardedBuffer{}
	cfg.RedfishAddr, cfg.AdminAddr, cfg.AdminToken, cfg.Log = testkit.Loopback(), testkit.Loopback(), adminSecret, log
	nodes, err := cfg.Bind(t, r, clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- node.ServeAll(ctx, nodes) }()
	t.Cleanup(func() {
		cancel()
		if err := nodetest.Within(t, done); err != nil {
			t.Errorf("the nodes ended with %v (log %q), want nil", err, log.String())
		}
	})
	for _, n := range nodes {
		redfish, admin = append(redfish, n.RedfishAddr().String()), append(admin, n.AdminAddr().String())
	}
	return redfish, admin, log
}

// machineAt is the value the node's machine holds at key, read from the snapshot the operator takes.
func machineAt(t *testing.T, n served, key machine.Key) machine.Value {
	t.Helper()
	var snap struct {
		Machine struct{ State map[machine.Key]machine.Value }
	}
	if err := json.Unmarshal([]byte(snapshotOf(t, n)), &snap); err != nil {
		t.Fatal(err)
	}
	return snap.Machine.State[key]
}
