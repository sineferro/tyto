// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/scan"
	"github.com/sineferro/tyto/testing/testkit"
)

// spread is the p50, p95, p99 and max of a set of values, nearest rank.
type spread struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

type endpointRow struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Count  int            `json:"count"`
	Status map[string]int `json:"status"`
	TTFB   spread         `json:"ttfb"`
	Dur    spread         `json:"dur"`
}

type cadenceRow struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Count    int    `json:"count"`
	Interval spread `json:"interval"`
}

type countRow struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Count  int    `json:"count"`
}

type patchedRow struct {
	Path       string   `json:"path"`
	Count      int      `json:"count"`
	Properties []string `json:"properties"`
}

type stepRow struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
}

type errorRow struct {
	Status int    `json:"status"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Count  int    `json:"count"`
}

type slowRow struct {
	Method string  `json:"method"`
	Path   string  `json:"path"`
	MaxMs  float64 `json:"maxMs"`
}

// surveyReport is the report summarize writes, as the tests read it.
type surveyReport struct {
	Summary   int             `json:"summary"`
	Marked    bool            `json:"marked"`
	Sanitized json.RawMessage `json:"sanitized"`
	Endpoints []endpointRow   `json:"endpoints"`
	Cadence   []cadenceRow    `json:"cadence"`
	Actions   []countRow      `json:"actions"`
	Patched   []patchedRow    `json:"patched"`
	Flows     []struct {
		Steps []stepRow `json:"steps"`
	} `json:"flows"`
	Concurrency struct {
		MaxConnections  int `json:"maxConnections"`
		SessionsCreated int `json:"sessionsCreated"`
		SessionRequests int `json:"sessionRequests"`
		BasicRequests   int `json:"basicRequests"`
	} `json:"concurrency"`
	Protocol struct {
		Expand        int        `json:"expand"`
		Conditional   int        `json:"conditional"`
		ETags         int        `json:"etags"`
		SSE           int        `json:"sse"`
		Subscriptions int        `json:"subscriptions"`
		AbsoluteLinks []countRow `json:"absoluteLinks"`
	} `json:"protocol"`
	Errors []errorRow `json:"errors"`
	Slow   []slowRow  `json:"slow"`
}

// surveyed runs tyto record summarize on the trace at dir, requires exit 0, and returns its report as read and as
// written.
func surveyed(t *testing.T, dir string) (surveyReport, []byte) {
	t.Helper()
	inv := invoke(t, "summarize", dir)
	if code := inv.ended(t); code != 0 {
		t.Fatalf("summarize exited %d: %q", code, inv.stderr.String())
	}
	raw := []byte(inv.stdout.String())
	var rep surveyReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("the report is not JSON: %v", err)
	}
	if rep.Summary != 1 {
		t.Errorf("summary version %d, want 1", rep.Summary)
	}
	return rep, raw
}

func endpointOf(t *testing.T, rep surveyReport, method, path string) endpointRow {
	t.Helper()
	for _, e := range rep.Endpoints {
		if e.Method == method && e.Path == path {
			return e
		}
	}
	t.Fatalf("no endpoint %s %s in %+v", method, path, rep.Endpoints)
	return endpointRow{}
}

func cadenceOf(t *testing.T, rep surveyReport, method, path string) cadenceRow {
	t.Helper()
	for _, c := range rep.Cadence {
		if c.Method == method && c.Path == path {
			return c
		}
	}
	t.Fatalf("no cadence for %s %s in %+v", method, path, rep.Cadence)
	return cadenceRow{}
}

// timed is a hand line at t seconds, its time to first byte and total in ms, on conn.
func timed(method, rawPath string, status int, at, ttfb, dur float64, conn int) handRow {
	r := row(method, rawPath, status, "")
	r.line.T, r.line.TTFBMs, r.line.DurMs, r.line.Conn = at, ttfb, dur, conn
	return r
}

// shuffled is rows out of their order, odd places last and reversed: the writer writes lines in completion order,
// not seq.
func shuffled(rows []handRow) []handRow {
	var even, odd []handRow
	for i, r := range rows {
		if i%2 == 0 {
			even = append(even, r)
		} else {
			odd = append(odd, r)
		}
	}
	slices.Reverse(odd)
	return append(even, odd...)
}

func TestSummarize(t *testing.T) {
	t.Run("T-REC-040", func(t *testing.T) {
		var rows []handRow
		// One hundred reads of one template, ttfb 1..100 ms and dur twice that, in no order.
		for i := range 100 {
			r := timed("GET", "/redfish/v1/Chassis/C"+strconv.Itoa(i), 200, float64(i), float64(i+1), float64(2*(i+1)), 1)
			r.line.Path = "/redfish/v1/Chassis/{id1}"
			rows = append(rows, r)
		}
		rows = append(rows, timed("GET", "/redfish/v1/Gone", 200, 200, 5, 6, 1),
			timed("GET", "/redfish/v1/Gone", 404, 201, 9, 10, 1),
			timed("GET", "/redfish/v1/Gone", 404, 202, 7, 8, 1), timed("PATCH", "/redfish/v1/Gone", 405, 203, 3, 4, 1))
		reset := timed("GET", "/redfish/v1/Gone", 0, 204, 0, 0, 1)
		reset.line.Status = trace.Status{Failure: trace.Reset}
		own := timed("GET", "/redfish/v1/AccountService/Accounts", 200, 205, 1, 1, 2)
		own.line.Origin = trace.OriginProxy
		rows = append(rows, reset, own)
		for i := range rows {
			rows[i].line.Seq = i + 1
		}
		rep, _ := surveyed(t, penned(t, "write", shuffled(rows)...))
		if len(rep.Endpoints) != 3 {
			t.Errorf("%d endpoints, want 3 (one template, the GET and the PATCH of Gone, the proxy's read left out): %+v",
				len(rep.Endpoints), rep.Endpoints)
		}
		c := endpointOf(t, rep, "GET", "/redfish/v1/Chassis/{id1}")
		if c.Count != 100 || !reflect.DeepEqual(c.Status, map[string]int{"200": 100}) ||
			c.TTFB != (spread{50, 95, 99, 100}) || c.Dur != (spread{100, 190, 198, 200}) {
			t.Errorf("the template: %+v", c)
		}
		g := endpointOf(t, rep, "GET", "/redfish/v1/Gone")
		if g.Count != 4 || !reflect.DeepEqual(g.Status, map[string]int{"200": 1, "404": 2, "reset": 1}) ||
			g.TTFB != (spread{7, 9, 9, 9}) || g.Dur != (spread{8, 10, 10, 10}) {
			t.Errorf("GET Gone: %+v; want the reset counted and its zero times left out", g)
		}
		if p := endpointOf(t, rep, "PATCH", "/redfish/v1/Gone"); p.Count != 1 || p.TTFB != (spread{3, 3, 3, 3}) {
			t.Errorf("PATCH Gone: %+v", p)
		}
	})

	t.Run("T-REC-041", func(t *testing.T) {
		var rows []handRow
		for _, at := range []float64{0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 105} {
			rows = append(rows, timed("GET", "/redfish/v1/Chassis/1/Thermal", 200, at, 1, 1, 1))
		}
		for _, at := range []float64{1, 31, 61, 91} {
			rows = append(rows, timed("GET", "/redfish/v1/Chassis/1/Power", 200, at, 1, 1, 2))
		}
		for _, at := range []float64{2, 62} {
			rows = append(rows, timed("GET", "/redfish/v1/Systems/1", 200, at, 1, 1, 3))
		}
		rows = append(rows, timed("GET", "/redfish/v1/Once", 200, 3, 1, 1, 3))
		for i := range rows {
			rows[i].line.Seq = i + 1
		}
		rep, _ := surveyed(t, penned(t, "write", shuffled(rows)...))
		for _, c := range []struct {
			path  string
			count int
			want  spread
		}{
			{"/redfish/v1/Chassis/1/Thermal", 11, spread{10, 15, 15, 15}},
			{"/redfish/v1/Chassis/1/Power", 4, spread{30, 30, 30, 30}},
			{"/redfish/v1/Systems/1", 2, spread{60, 60, 60, 60}},
		} {
			if got := cadenceOf(t, rep, "GET", c.path); got.Count != c.count || got.Interval != c.want {
				t.Errorf("%s: %+v, want %d requests %+v apart", c.path, got, c.count, c.want)
			}
		}
		if len(rep.Cadence) != 3 {
			t.Errorf("%d cadence rows, want 3: a resource read once has none", len(rep.Cadence))
		}
	})

	t.Run("T-REC-042", func(t *testing.T) {
		reset := "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"
		post := func(path string) handRow { return row("POST", path, 204, "") }
		patch := func(path, body string) handRow {
			r := row("PATCH", path, 200, "")
			r.req = []byte(body)
			return r
		}
		big := row("PATCH", accountsPath+"/7", 200, "")
		big.line.Path = accountsPath + "/{id1}"
		big.line.ReqBody = &trace.Body{Len: 2 << 20, SHA256: strings.Repeat("0", 64), Type: "application/json",
			Reason: trace.ReasonSize}
		rep, raw := surveyed(t, penned(t, "write", post(reset), post(reset), post("/redfish/v1/Managers/1/Actions/Manager.Reset"),
			row("POST", sessionsPath, 201, ""), row("GET", "/redfish/v1/Systems/1/Actions/Info", 200, ""),
			patch("/redfish/v1/Systems/1",
				`{"Boot":{"BootSourceOverrideTarget":"Pxe","BootOrder":["Hdd","Pxe"]},"AssetTag":"tag-q7"}`),
			patch("/redfish/v1/Systems/1", `{"IndicatorLED":"Lit"}`), big))
		wantActions := []countRow{{"POST", "/redfish/v1/Managers/1/Actions/Manager.Reset", 1}, {"POST", reset, 2}}
		byPath := func(a, b countRow) int { return strings.Compare(a.Path, b.Path) }
		if got := slices.SortedFunc(slices.Values(rep.Actions), byPath); !reflect.DeepEqual(got, wantActions) {
			t.Errorf("actions %+v, want %+v", got, wantActions)
		}
		wantPatched := []patchedRow{{accountsPath + "/{id1}", 1, []string{}},
			{"/redfish/v1/Systems/1", 2, []string{"AssetTag", "Boot/BootOrder", "Boot/BootSourceOverrideTarget", "IndicatorLED"}}}
		patchedByPath := func(a, b patchedRow) int { return strings.Compare(a.Path, b.Path) }
		if got := slices.SortedFunc(slices.Values(rep.Patched), patchedByPath); !reflect.DeepEqual(got, wantPatched) {
			t.Errorf("patched %+v, want %+v", got, wantPatched)
		}
		for _, v := range []string{"Pxe", "Hdd", "tag-q7", "Lit"} {
			if strings.Contains(string(raw), `"`+v+`"`) {
				t.Errorf("the report holds the value %q", v)
			}
		}
	})

	t.Run("T-REC-043", func(t *testing.T) {
		const (
			inventory = "/redfish/v1/UpdateService/FirmwareInventory"
			upload    = "/redfish/v1/UpdateService/upload"
			task      = "/redfish/v1/TaskService/Tasks/9"
			resetMgr  = "/redfish/v1/Managers/1/Actions/Manager.Reset"
		)
		up := row("POST", upload, 202, "")
		up.line.ReqBody = &trace.Body{Len: 1 << 20, SHA256: strings.Repeat("0", 64), Type: "multipart/form-data",
			Reason: trace.ReasonUpload}
		poll := func() handRow {
			r := row("GET", task, 200, "")
			r.line.TaskOf = 6
			return r
		}
		rep, _ := surveyed(t, penned(t, "write", row("GET", "/redfish/v1", 200, ""), row("GET", "/redfish/v1/Fabrics", 200, ""),
			row("GET", "/redfish/v1/Chassis", 200, ""), row("GET", "/redfish/v1/Managers", 200, ""),
			row("GET", inventory, 200, ""),
			up, poll(), poll(), poll(), row("POST", resetMgr, 204, ""), row("GET", inventory, 200, ""),
			row("GET", "/redfish/v1/Systems", 200, ""), row("GET", "/redfish/v1/Chassis", 200, ""),
			row("GET", "/redfish/v1/Fabrics", 200, "")))
		want := []stepRow{{"GET", "/redfish/v1/Chassis", "", 1}, {"GET", "/redfish/v1/Managers", "", 1},
			{"GET", inventory, "", 1},
			{"POST", upload, "upload", 1}, {"GET", task, "poll", 3}, {"POST", resetMgr, "action", 1}, {"GET", inventory, "", 1},
			{"GET", "/redfish/v1/Systems", "", 1}, {"GET", "/redfish/v1/Chassis", "", 1}}
		if len(rep.Flows) != 1 || !reflect.DeepEqual(rep.Flows[0].Steps, want) {
			t.Errorf("flows %+v, want one: %+v", rep.Flows, want)
		}
		quietRep, _ := surveyed(t, penned(t, "write", row("GET", "/redfish/v1", 200, ""),
			row("PATCH", "/redfish/v1/Systems/1", 200, "")))
		if len(quietRep.Flows) != 0 {
			t.Errorf("a trace with no upload and no action has flows %+v", quietRep.Flows)
		}
		// Polls of an earlier task before an action are steps of its flow but take no place of the three before it.
		late := func() handRow {
			r := row("GET", task, 200, "")
			r.line.TaskOf = 1
			return r
		}
		lateRep, _ := surveyed(t, penned(t, "write", row("PATCH", "/redfish/v1/Systems/1", 202, ""),
			row("GET", "/redfish/v1/A", 200, ""), row("GET", "/redfish/v1/B", 200, ""), row("GET", "/redfish/v1/C", 200, ""),
			late(), late(), row("POST", resetMgr, 204, "")))
		wantLate := []stepRow{{"GET", "/redfish/v1/A", "", 1}, {"GET", "/redfish/v1/B", "", 1}, {"GET", "/redfish/v1/C", "", 1},
			{"GET", task, "poll", 2}, {"POST", resetMgr, "action", 1}}
		if len(lateRep.Flows) != 1 || !reflect.DeepEqual(lateRep.Flows[0].Steps, wantLate) {
			t.Errorf("flows %+v, want one: %+v", lateRep.Flows, wantLate)
		}
	})

	t.Run("T-REC-044", func(t *testing.T) {
		session := func(at float64, conn int) handRow {
			r := timed("GET", "/redfish/v1/Systems", 200, at, 10, 100, conn)
			r.line.Auth = "session"
			return r
		}
		create := func(at float64, conn int) handRow { return timed("POST", sessionsPath, 201, at, 10, 50, conn) }
		basic := timed("GET", "/redfish/v1/Chassis", 200, 9, 10, 50, 6)
		basic.line.Auth = "basic"
		rep, _ := surveyed(t, penned(t, "write", create(0, 1), timed("GET", "/redfish/v1", 200, 0.2, 10, 1000, 2),
			timed("GET", "/redfish/v1", 200, 0.4, 10, 1000, 3), session(0.6, 4), session(0.6, 1), session(0.8, 2),
			session(3, 1), session(4, 5), session(5, 5), basic))
		c := rep.Concurrency
		if c.MaxConnections != 4 || c.SessionsCreated != 1 || c.SessionRequests != 6 || c.BasicRequests != 1 {
			t.Errorf("concurrency %+v; want 4 at the peak, 1 session created and used by 6 requests, 1 Basic", c)
		}
		// The second connection's first request arrives as the first's last ends: they are not parallel.
		touching := timed("GET", "/redfish/v1/Systems", 200, 1, 10, 1000, 1)
		touching.line.Auth = "session"
		refused := timed("POST", sessionsPath, 401, 6, 10, 50, 3)
		serial := penned(t, "write", create(0, 1), touching, create(2, 2), session(3, 2), create(4, 3), session(5, 3), refused)
		if rep, _ := surveyed(t, serial); rep.Concurrency.MaxConnections != 1 || rep.Concurrency.SessionsCreated != 3 ||
			rep.Concurrency.SessionRequests != 3 {
			t.Errorf("one connection after another, a login a read, a login refused: %+v", rep.Concurrency)
		}
	})

	t.Run("T-REC-045", func(t *testing.T) {
		q := func(name, value string) trace.Param {
			v := trace.Text(value)
			return trace.Param{Name: trace.Text(name), Value: &v}
		}
		expand := row("GET", "/redfish/v1/Systems", 200, "")
		expand.line.Query = []trace.Param{q("$expand", ".($levels=2)")}
		expandToo := row("GET", "/redfish/v1/Chassis", 200, "")
		expandToo.line.Query = []trace.Param{q("$select", "Name"), q("$expand", "*")}
		selected := row("GET", "/redfish/v1/Managers", 200, "")
		selected.line.Query = []trace.Param{q("$select", "Name")}
		ifMatch := row("PATCH", "/redfish/v1/Systems/1", 200, "")
		ifMatch.line.ReqHeaders.IfMatch = true
		ifNone := row("GET", "/redfish/v1/Systems/1", 304, "")
		ifNone.line.ReqHeaders.IfNoneMatch = true
		var tagged []handRow
		for _, p := range []string{"/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"} {
			r := row("GET", p, 200, "")
			r.line.RespHeaders.ETag = true
			tagged = append(tagged, r)
		}
		sse := row("GET", "/redfish/v1/EventService/SSE", 200, "data: {}\n\n")
		sse.line.RespHeaderList = []trace.Field{{Name: "Content-Type", Value: "text/event-stream"}}
		sseTyped := row("GET", "/redfish/v1/EventService/SSE2", 200, "data: {}\n\n")
		sseTyped.line.RespHeaderList = []trace.Field{{Name: "Content-Type", Value: "text/event-stream; charset=utf-8"}}
		notSSE := row("GET", "/redfish/v1/EventService/Other", 200, "data: {}\n\n")
		notSSE.line.RespHeaderList = []trace.Field{{Name: "Content-Type", Value: "text/event-streams"}}
		subscribed := row("POST", "/redfish/v1/EventService/Subscriptions", 201, "")
		refused := row("POST", "/redfish/v1/EventService/Subscriptions", 400, "")
		rows := append([]handRow{expand, expandToo, selected, ifMatch, ifNone, sse, sseTyped, notSSE, subscribed, refused},
			tagged...)
		dir := penned(t, "write", rows...)
		rep, _ := surveyed(t, dir)
		p := rep.Protocol
		if p.Expand != 2 || p.Conditional != 2 || p.ETags != 3 || p.SSE != 2 || p.Subscriptions != 1 {
			t.Errorf("protocol %+v; want 2 expands, 2 conditional, 3 ETags, 2 SSE streams, 1 subscription made", p)
		}
	})

	t.Run("T-REC-046", func(t *testing.T) {
		// A failure is no error code and, whatever it took, no slow path.
		failed := func(kind string, at float64) handRow {
			r := timed("GET", "/redfish/v1/Lost", 0, at, 0, 9000, 1)
			r.line.Status = trace.Status{Failure: kind}
			return r
		}
		rep, _ := surveyed(t, penned(t, "write", timed("GET", "/redfish/v1/A", 404, 0, 5, 6, 1),
			timed("GET", "/redfish/v1/A", 404, 1, 5, 6, 1), timed("GET", "/redfish/v1/B", 503, 2, 5, 6, 1),
			timed("PATCH", "/redfish/v1/C", 400, 3, 5, 6, 1), timed("GET", "/redfish/v1/C", 200, 4, 5, 6, 1),
			timed("GET", "/redfish/v1/Moved", 302, 4.5, 5, 6, 1), timed("GET", "/redfish/v1/Same", 304, 4.6, 5, 6, 1),
			timed("GET", "/redfish/v1/Slow", 200, 5, 3000, 4000, 1), timed("GET", "/redfish/v1/Edge", 200, 10, 900, 1000, 1),
			timed("GET", "/redfish/v1/Under", 200, 12, 900, 999, 1), failed(trace.Reset, 13), failed(trace.Timeout, 14)))
		wantErrors := []errorRow{{400, "PATCH", "/redfish/v1/C", 1}, {404, "GET", "/redfish/v1/A", 2},
			{503, "GET", "/redfish/v1/B", 1}}
		if !reflect.DeepEqual(rep.Errors, wantErrors) {
			t.Errorf("errors %+v, want %+v", rep.Errors, wantErrors)
		}
		wantSlow := []slowRow{{"GET", "/redfish/v1/Edge", 1000}, {"GET", "/redfish/v1/Slow", 4000}}
		if !reflect.DeepEqual(rep.Slow, wantSlow) {
			t.Errorf("slow %+v, want %+v: a path taking 1 s or more", rep.Slow, wantSlow)
		}
	})

	t.Run("T-REC-047", func(t *testing.T) {
		r := newRig(t, script(), nil)
		targets := tour(t, r)
		tr := r.finish()
		rep, raw := surveyed(t, r.out)
		if !rep.Marked || string(rep.Sanitized) != "null" {
			t.Errorf("marked %v, sanitized %s; want the raw input's state", rep.Marked, rep.Sanitized)
		}
		total := 0
		for _, e := range rep.Endpoints {
			total += e.Count
		}
		if total != len(tr.Lines) || len(targets) != len(tr.Lines) {
			t.Errorf("the endpoints count %d requests, the trace holds %d lines for %d sent", total, len(tr.Lines),
				len(targets))
		}
		allowed := map[string]bool{"upload": true, "action": true, "poll": true}
		for _, l := range tr.Lines {
			allowed[string(l.Method)], allowed[string(l.Path)] = true, true
		}
		var doc any
		testkit.Must(t, json.Unmarshal(raw, &doc))
		for _, s := range stringsOf(doc) {
			if !allowed[s] {
				t.Errorf("the report holds %q, neither a method, a template nor a word of its own", s)
			}
		}
		if found := scan.Matched(string(raw), false); len(found) != 0 {
			t.Errorf("the residual scan finds %d matches in the report, the first by %s", len(found), found[0].Matcher)
		}
	})

	t.Run("T-REC-236", func(t *testing.T) {
		const target = "/redfish/v1/Links"
		body := `{"@odata.id":"https://bmc.example/redfish/v1/Links","Members":[` +
			`{"@odata.id":"http://bmc.example/redfish/v1/A"},{"@odata.id":"https://bmc.example/redfish/v1/B"},` +
			`{"@odata.id":"/redfish/v1/C"}]}`
		r := newRig(t, script(answer("GET", target, 200, body, jsonType)), nil)
		got := okExchange(t, r, get(target, r.run.Addr()))
		if _, b, _ := strings.Cut(string(got), "\r\n\r\n"); b != body {
			t.Errorf("the client got %q, want the stub's body unchanged", b)
		}
		tr := r.finish()
		if l := lineFor(t, tr, "GET", target); l.AbsIDs != 3 {
			t.Errorf("absIds %d, want 3", l.AbsIDs)
		}
		rep, _ := surveyed(t, r.out)
		if want := []countRow{{"GET", target, 3}}; !reflect.DeepEqual(rep.Protocol.AbsoluteLinks, want) {
			t.Errorf("absolute links %+v, want %+v", rep.Protocol.AbsoluteLinks, want)
		}
	})
}

// tour reads the mockup's root and every resource it links to through the run, and returns the targets read.
func tour(t *testing.T, r *rig) []string {
	t.Helper()
	targets := []string{"/redfish/v1/"}
	_, body, _ := strings.Cut(string(okExchange(t, r, get("/redfish/v1/", r.run.Addr()))), "\r\n\r\n")
	for _, l := range links([]byte(body)) {
		if strings.HasPrefix(l, "/redfish/v1/") {
			okExchange(t, r, get(l, r.run.Addr()))
			targets = append(targets, l)
		}
	}
	return targets
}

// stringsOf is every string a decoded JSON document holds as a value, not as a member name.
func stringsOf(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, stringsOf(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for _, e := range x {
			out = append(out, stringsOf(e)...)
		}
		return out
	}
	return nil
}

// surveyRefused runs summarize on dir and requires exit 2 with nothing written to standard output.
func surveyRefused(t *testing.T, dir string) {
	t.Helper()
	inv := invoke(t, "summarize", dir)
	if code := inv.ended(t); code != 2 || inv.stdout.String() != "" {
		t.Errorf("summarize exited %d, printed %d bytes; want 2 and nothing", code, len(inv.stdout.String()))
	}
}

func TestSummarizeInput(t *testing.T) {
	t.Run("a trace with no marker reports marked false; a stamped one reports its stamp", func(t *testing.T) {
		bare := penned(t, "write", row("GET", "/redfish/v1", 200, ""))
		testkit.Must(t, os.Remove(filepath.Join(bare, marker.Name)))
		if rep, _ := surveyed(t, bare); rep.Marked || string(rep.Sanitized) != "null" {
			t.Errorf("marked %v, sanitized %s; want false and null", rep.Marked, rep.Sanitized)
		}
		stamped := asSanitized(t, penned(t, "write", row("GET", "/redfish/v1", 200, "")))
		rep, _ := surveyed(t, stamped)
		var got struct {
			Sanitizer string `json:"sanitizer"`
			Output    string `json:"output"`
		}
		if !rep.Marked || json.Unmarshal(rep.Sanitized, &got) != nil || got.Sanitizer != "tyto sanitize test" ||
			len(got.Output) != 64 {
			t.Errorf("marked %v, sanitized %s; want true and the stamp", rep.Marked, rep.Sanitized)
		}
	})

	t.Run("a trace of plain reads reports nothing but its endpoints", func(t *testing.T) {
		rep, _ := surveyed(t, penned(t, "write", timed("GET", "/redfish/v1", 200, 0, 5, 6, 1)))
		if len(rep.Endpoints) != 1 || len(rep.Cadence)+len(rep.Actions)+len(rep.Patched)+len(rep.Flows)+len(rep.Errors)+
			len(rep.Slow)+len(rep.Protocol.AbsoluteLinks) != 0 || rep.Protocol.Expand+rep.Protocol.Conditional+
			rep.Protocol.ETags+rep.Protocol.SSE+rep.Protocol.Subscriptions != 0 || rep.Concurrency.MaxConnections != 1 ||
			rep.Concurrency.SessionsCreated+rep.Concurrency.SessionRequests+rep.Concurrency.BasicRequests != 0 {
			t.Errorf("report %+v, want one endpoint and nothing else", rep)
		}
	})

	t.Run("query values never reach the report", func(t *testing.T) {
		v := trace.Text(".($levels=7)")
		r := row("GET", "/redfish/v1/Systems", 200, "")
		r.line.RawQuery = "$expand=.($levels=7)&token=qv-secret-0047"
		r.line.Query = []trace.Param{{Name: "$expand", Value: &v}, {Name: "token"}}
		_, raw := surveyed(t, penned(t, "write", r))
		for _, s := range []string{"levels=7", "qv-secret-0047", "token"} {
			if strings.Contains(string(raw), s) {
				t.Errorf("the report holds %q", s)
			}
		}
	})

	t.Run("property names come from a stored body of up to 1 MiB; one byte more is not read", func(t *testing.T) {
		body := func(n int) []byte {
			head := `{"Pad":"`
			tail := `","Key` + strconv.Itoa(n) + `":1}`
			return []byte(head + strings.Repeat("p", n-len(head)-len(tail)) + tail)
		}
		at, over := row("PATCH", "/redfish/v1/At", 200, ""), row("PATCH", "/redfish/v1/Over", 200, "")
		at.req, over.req = body(1<<20), body(1<<20+1)
		rep, _ := surveyed(t, penned(t, "write", at, over))
		want := []patchedRow{{"/redfish/v1/At", 1, []string{"Key1048576", "Pad"}}, {"/redfish/v1/Over", 1, []string{}}}
		if !reflect.DeepEqual(rep.Patched, want) {
			t.Errorf("patched %+v, want %+v", rep.Patched, want)
		}
	})

	t.Run("a sidecar not the length its line says refuses the trace", func(t *testing.T) {
		patch := row("PATCH", "/redfish/v1/Systems/1", 200, "")
		patch.req = []byte(`{"AssetTag":"a"}`)
		grown := penned(t, "write", patch)
		more := []byte(`{"AssetTag":"a","More":"m"}`)
		testkit.Must(t, os.WriteFile(filepath.Join(grown, "bodies", "1.req"), more, 0o600))
		surveyRefused(t, grown)
	})

	t.Run("a sanitized trace's stored bodies give the property names", func(t *testing.T) {
		patch := row("PATCH", "/redfish/v1/Systems/1", 200, "")
		patch.req = []byte(`{"AssetTag":"tag-x","Boot":{"BootSourceOverrideTarget":"Pxe"}}`)
		out, _ := scrubbed(t, penned(t, "write", patch))
		rep, _ := surveyed(t, out)
		want := []patchedRow{{"/redfish/v1/Systems/1", 1, []string{"AssetTag", "Boot/BootSourceOverrideTarget"}}}
		if !reflect.DeepEqual(rep.Patched, want) {
			t.Errorf("patched %+v, want %+v", rep.Patched, want)
		}
	})
}

func TestSummarizeBounds(t *testing.T) {
	t.Run("a PATCH body cut short gives no property names", func(t *testing.T) {
		cut := row("PATCH", "/redfish/v1/Systems/1", 200, "")
		cut.req = []byte(`{"AssetTag":"a","Pa`)
		dir := penned(t, "write", cut)
		// The line says the body was longer than its sidecar holds, as a cap leaves it.
		p := filepath.Join(dir, trace.File)
		data, err := os.ReadFile(p)
		testkit.Must(t, err)
		lines := strings.SplitN(string(data), "\n", 3)
		var l trace.Line
		testkit.Must(t, json.Unmarshal([]byte(lines[1]), &l))
		was := `"len":` + strconv.Itoa(len(cut.req)) + `,`
		lines[1] = strings.Replace(lines[1], was, `"len":`+strconv.Itoa(len(cut.req)+9)+`,`, 1)
		lines[1] = strings.Replace(lines[1], `"stored":`+strconv.Itoa(len(cut.req)), `"stored":`+strconv.Itoa(len(cut.req))+
			`,"truncated":true`, 1)
		testkit.Must(t, os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o600))
		rep, _ := surveyed(t, dir)
		if want := []patchedRow{{"/redfish/v1/Systems/1", 1, []string{}}}; !reflect.DeepEqual(rep.Patched, want) {
			t.Errorf("patched %+v, want %+v", rep.Patched, want)
		}
	})

	t.Run("a response sidecar missing refuses the trace", func(t *testing.T) {
		dir := penned(t, "write", row("GET", "/redfish/v1", 200, `{"Name":"Root"}`))
		testkit.Must(t, os.Remove(filepath.Join(dir, "bodies", "1.resp")))
		surveyRefused(t, dir)
	})

	t.Run("a body names at most 512 properties, and none deeper than 64", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("{")
		for i := range 600 {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `"P%03d":1`, i)
		}
		b.WriteString("}")
		nest := func(n int) string { return strings.Repeat(`{"N":`, n) + "1" + strings.Repeat("}", n) }
		wide, shallow, deep := row("PATCH", "/redfish/v1/Wide", 200, ""), row("PATCH", "/redfish/v1/Shallow", 200, ""),
			row("PATCH", "/redfish/v1/Deep", 200, "")
		wide.req, shallow.req, deep.req = []byte(b.String()), []byte(nest(60)), []byte(nest(70))
		rep, _ := surveyed(t, penned(t, "write", wide, shallow, deep))
		got := map[string]int{}
		for _, p := range rep.Patched {
			got[p.Path] = len(p.Properties)
		}
		if got["/redfish/v1/Wide"] != 512 || got["/redfish/v1/Shallow"] != 1 || got["/redfish/v1/Deep"] != 0 {
			t.Errorf("property counts %v; want 512 of 600, 1 at depth 60, none at 70", got)
		}
	})
}
