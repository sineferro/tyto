// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/scenario"
)

// scHit is one request the fake service took.
type scHit struct{ method, path, query, token, ifMatch, ifNone, body string }

// scBMC is a Redfish service of fixed answers, with sessions, whose answers may follow a driven clock.
type scBMC struct {
	srv     *httptest.Server
	mu      sync.Mutex
	hits    []scHit
	res     map[string]string               // GET answers by path
	dyn     map[string]func() (int, string) // answers that move, by path and method
	headers map[string]http.Header          // extra headers of a path's answer
	over    func(w http.ResponseWriter, r *http.Request) bool
	logouts int
	logins  int
}

const scPW = "pw"

func newSCBMC(t *testing.T) *scBMC {
	t.Helper()
	b := &scBMC{res: map[string]string{
		"/redfish/v1/": `{"Name":"root"}`,
		"/redfish/v1/Systems/1": `{"Id":"1","PowerState":"On","Status":{"State":"Enabled"},"Boot":{"BootOrder":["Pxe","Hdd"]},` +
			`"N":3,"Plant":"PLANTED-ANSWER"}`,
		"/redfish/v1/Systems/2":   `{"Id":"2"}`,
		"/redfish/v1/Systems":     `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"},{"@odata.id":"/redfish/v1/Systems/2"}]}`,
		"/redfish/v1/Plain":       `{"Id":"plain"}`,
		"/redfish/v1/Strings":     `{"Members":["/redfish/v1/Systems/1","/redfish/v1/Systems/2"]}`,
		"/redfish/v1/Numbers":     `{"Members":[1,2]}`,
		"/redfish/v1/Secret":      `{"Password":"hunter2-marker"}`,
		"/redfish/v1/Where":       `{"To":"/redfish/v1/Systems/1","Bad":"/redfish/v1/../Secret","Query":"/redfish/v1/Plain?a b"}`,
		"/redfish/v1/Where/Other": `{"To":"@host/redfish/v1/Plain"}`,
		"/redfish/v1/Where/Slant": `{"To":"/redfish/v1/Plain\\x"}`,
	}, dyn: map[string]func() (int, string){}, headers: map[string]http.Header{}}
	b.srv = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *scBMC) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.hits = append(b.hits, scHit{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Auth-Token"), r.Header.Get("If-Match"),
		r.Header.Get("If-None-Match"), string(body)})
	over, dyn, res := b.over, b.dyn[r.Method+" "+r.URL.Path], b.res[r.URL.Path]
	b.mu.Unlock()
	switch {
	case over != nil && over(w, r):
	case r.Method == "POST" && r.URL.Path == "/redfish/v1/SessionService/Sessions":
		if !strings.Contains(string(body), `"Password":"`+scPW+`"`) {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"PLANTED-ANSWER bad login"}`))
			return
		}
		b.mu.Lock()
		b.logins++
		n := b.logins
		b.mu.Unlock()
		w.Header().Set("X-Auth-Token", "tok"+strconv.Itoa(n))
		w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/"+strconv.Itoa(n))
		w.WriteHeader(201)
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/redfish/v1/SessionService/Sessions/"):
		b.mu.Lock()
		b.logouts++
		b.mu.Unlock()
		w.WriteHeader(204)
	case dyn != nil:
		code, text := dyn()
		w.WriteHeader(code)
		_, _ = w.Write([]byte(text))
	case r.URL.Path == "/redfish/v1/Refuse":
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"PLANTED-ANSWER refused"}`))
	case r.URL.Path == "/redfish/v1/Created" && r.Method == "POST":
		w.Header().Set("Location", "/redfish/v1/Systems/2")
		w.WriteHeader(201)
	case res != "" && r.Method == "GET":
		for k, vs := range b.headers[r.URL.Path] {
			w.Header()[k] = vs
		}
		w.Header().Set("ETag", `"e`+r.URL.Path+`"`)
		_, _ = w.Write([]byte(res))
	case res != "":
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"PLANTED-ANSWER nothing"}`))
	}
}

func (b *scBMC) sent() []scHit {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]scHit(nil), b.hits...)
}

// reads is the paths of the GETs the scenario sent: neither the root nor a session's.
func (b *scBMC) reads() []string {
	var out []string
	for _, h := range b.sent() {
		if h.method == "GET" && h.path != "/redfish/v1/" {
			out = append(out, h.path)
		}
	}
	return out
}

func (b *scBMC) loggedOut() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.logouts
}

func (b *scBMC) target() scenario.Target {
	return scenario.Target{Client: b.srv.Client(), Redfish: b.srv.URL, Admin: scenario.Login{User: "admin", Password: scPW},
		Roles: map[string]string{"system": "/redfish/v1/Systems/1"}}
}

// scOp is one act the engine made of the node, and the body it gave.
type scOp struct{ act, body string }

// scNode is a node of fixed answers over a driven clock, which records what the engine asked of it.
type scNode struct {
	clk      *clock.Driven
	mu       sync.Mutex
	advances []time.Duration
	clockOps []string // the act and body the clock was advanced by, each
	ops      []scOp   // what was asked of it, other than to advance the clock
	opErr    error    // what every act fails with
	refuse   int      // the status every act answers, in place of its success
	because  string   // the reason it answers with
	status   string
	captured map[string][]byte
	heads    map[string]scCap
	bound    map[string][]string
	level    func(bundle string) error
	onCapt   func()
	reads    atomic.Int32 // how many times the status was asked for
}

func newSCNode() *scNode {
	return &scNode{clk: clock.NewDriven(time.Unix(1000, 0)), status: `{"runValidity":{"source":[]}}`,
		captured: map[string][]byte{}, heads: map[string]scCap{}, bound: map[string][]string{}}
}

// Operate answers 204 to an act, 200 to the clock's advance, by the operator or a wait, which it takes, or what refuse says.
func (n *scNode) Operate(_ context.Context, act string, body []byte) (int, string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.opErr != nil:
		return 0, "", n.opErr
	case n.refuse != 0:
		return n.refuse, n.because, nil
	case act == scenariofile.ActClockAdvance || act == scenario.WaitAdvance:
		var in struct{ By string }
		if err := json.Unmarshal(body, &in); err != nil {
			return http.StatusBadRequest, "", nil
		}
		d, err := time.ParseDuration(in.By)
		if err != nil {
			return http.StatusBadRequest, "", nil
		}
		n.advances, n.clockOps = append(n.advances, d), append(n.clockOps, act+" "+string(body))
		n.clk.Advance(d)
		return http.StatusOK, "", nil
	}
	n.ops = append(n.ops, scOp{act, string(body)})
	return http.StatusNoContent, "", nil
}

func (n *scNode) Status(context.Context) ([]byte, error) {
	n.reads.Add(1)
	return []byte(n.status), nil
}

func (n *scNode) Captured(path string) ([]byte, bool) {
	if n.onCapt != nil {
		n.onCapt()
	}
	b, ok := n.captured[path]
	return b, ok
}

// scCap is the status and the headers a capture holds.
type scCap struct {
	status int
	head   http.Header
}

func (n *scNode) CapturedHead(path string) (int, http.Header, bool) {
	h, ok := n.heads[path]
	return h.status, h.head, ok
}

func (n *scNode) BoundTo(path string) []string { return n.bound[path] }

func (n *scNode) Level(_ context.Context, bundle string) error {
	if n.level == nil {
		return errors.New("no level")
	}
	return n.level(bundle)
}

func (n *scNode) advanced() []time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]time.Duration(nil), n.advances...)
}

const scHead = "apiVersion: roost/v1\nkind: Scenario\n"

// scn reads a scenario of the header lines and the steps given.
func scn(t *testing.T, head, steps string) *scenariofile.Scenario {
	t.Helper()
	s, err := scenariofile.Read([]byte(scHead + head + "steps:\n" + steps))
	if err != nil {
		t.Fatalf("the scenario under test does not load: %v", err)
	}
	return s
}

// ses is a session step of the requests given, as admin.
func ses(reqs ...string) string {
	return "  - session:\n      login: admin\n      requests:\n        - " + strings.Join(reqs, "\n        - ") + "\n"
}

func get(path, rest string) string {
	if !strings.HasPrefix(path, "\"") {
		path = "\"" + path + "\""
	}
	if rest != "" {
		rest = ", " + rest
	}
	return "{method: GET, path: " + path + rest + "}"
}

// scRun runs the scenario of a head and steps against a service.
func scRun(t *testing.T, head, steps string, tg scenario.Target) scenario.Report {
	t.Helper()
	return scGo(t, scn(t, head, steps), tg)
}

// scGo runs a scenario against a service.
func scGo(t *testing.T, s *scenariofile.Scenario, tg scenario.Target) scenario.Report {
	t.Helper()
	rep, err := scenario.Run(t.Context(), s, tg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return rep
}

func scPassed(t *testing.T, rep scenario.Report) {
	t.Helper()
	if rep.Status != scenario.Passed {
		t.Fatalf("want a pass, got %s", rep)
	}
}

func scFailed(t *testing.T, rep scenario.Report, step, req, check int, why string) {
	t.Helper()
	want := scenario.Failure{Step: step, Request: req, Check: check, Why: why}
	if rep.Status != scenario.Failed || rep.Failure != want {
		t.Fatalf("want a failure %v, got %s", want, rep)
	}
}

func context_WithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithCancel(t.Context())
}

func jsonCompact(out *bytes.Buffer, s string) error { return json.Compact(out, []byte(s)) }
