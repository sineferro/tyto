// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/scenario"
)

// The run's own account and operator token, which only the node it serves knows.
const (
	adminToken = "roostrun-admin-token" //nolint:gosec // a name for the run's own node, not a credential
	adminUser  = "roostrun"
	adminPass  = "roostrun-password"
)

// The bounds of what the engine reads of the node's operator API.
const (
	maxAnswer = 1 << 20 // a status, a clock, an act's answer
)

var (
	errAct   = errors.New("roostrun: the node refused the operator's act")
	errNoAct = errors.New("roostrun: the operator API has no such act")
	errLevel = errors.New("roostrun: bundle refused")
	errLong  = errors.New("roostrun: the operator API's answer is past the bound")
)

// served is one node serving a start: stopped by close, on every path out of the run.
type served struct {
	n      *node.Node
	cancel context.CancelFunc
	done   chan struct{}
}

// newNode is how a node is made, which a test makes fail.
var newNode = node.New

// serve is a node of rs, on a driven clock set to at, listening on addresses of its own.
func serve(ctx context.Context, rs *admission.Resolved, at time.Time, level func(string) (*admission.Resolved, error)) (
	*served, error) {
	return serveOn(ctx, rs, clock.NewDriven(at), level, nil)
}

// serveOn is serve on clk, with the node's settings changed by with where that is not nil.
func serveOn(ctx context.Context, rs *admission.Resolved, clk clock.Clock, level func(string) (*admission.Resolved, error),
	with func(*node.Config)) (*served, error) {
	cfg := node.Config{RedfishAddr: testkit.Loopback(),
		Admin:    endpoint.Config{Address: testkit.Loopback(), Token: adminToken},
		IPMIAddr: testkit.Loopback(), Seed: []byte("roostrun"), Accounts: []controller.Account{{
			UserName: adminUser, Password: adminPass, RoleID: "Administrator"}}, Level: level}
	if with != nil {
		with(&cfg)
	}
	n, err := newNode(rs, cfg, clk)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &served{n: n, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		_ = n.Serve(ctx) // it ends with the context, and no other end has anyone to tell
	}()
	return s, nil
}

func (s *served) close() {
	s.cancel()
	<-s.done
}

// bench is one way a run's nodes are made. serve has e's node serving where s starts on it, and sets e to what a scenario
// finds of such a node. Where there is no run to make it gives the status and the why of the result instead, and its error
// is that of a run cut short.
type bench interface {
	serve(ctx context.Context, e *engine, s *scenariofile.Scenario, l roostdir.Launch, rs *admission.Resolved) (Status, string,
		error)
}

// engine is a served machine as the scenario engine sees it: the operator's acts, status and clock over its operator
// API, what its capture holds, and the move to another bundle.
type engine struct {
	w     *world
	m     *machine
	cur   *served
	tools map[string]scenario.Client // the built-in clients the scenario runs
	own   map[string]scenario.Client // the roost's tools it runs
	web   *http.Client               // to the Redfish service
	admin *http.Client               // to the operator API
	lan   *console                   // to IPMI over LAN, nil until a scenario is given it

	login  scenario.Login    // the account a scenario's admin is
	over   map[string]string // the node's own paths, over those of the machine's family
	fenced bool              // as a console's
	// advance makes the clock's advance that a step asks for, or where poll is set a wait's poll.
	advance func(ctx context.Context, body []byte, poll bool) (int, string, error)
	cleanup []func() // what close undoes, the last first
}

var _ scenario.Bench = (*engine)(nil)

// unfollowed has a client hand back a redirect as it came, for the scenario to judge.
func unfollowed(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// newEngine is an engine of a node on a driven clock, with the run's own account.
func newEngine(w *world, m *machine, tools, own map[string]scenario.Client) *engine {
	e := &engine{w: w, m: m, tools: tools, own: own, fenced: true,
		login: scenario.Login{User: adminUser, Password: adminPass},
		//nolint:gosec // the run's own node, its certificate made for the run
		web: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
			Timeout: time.Minute, CheckRedirect: unfollowed},
		// A transport of its own: machines run in parallel, and closing a shared one's idle connections at one's end
		// broke a request another had just made on one.
		admin: &http.Client{Transport: &http.Transport{}, Timeout: time.Minute, CheckRedirect: unfollowed}}
	e.advance = func(ctx context.Context, body []byte, _ bool) (int, string, error) {
		return e.operator(ctx, scenariofile.ActClockAdvance, body)
	}
	return e
}

// hold has e run on s, a node of its own, which close stops.
func (e *engine) hold(s *served) {
	e.cur = s
	e.cleanup = append(e.cleanup, s.close)
}

// close closes the connections to the node, and then does what cleanup holds. A node that e does not hold stays up.
func (e *engine) close() {
	e.web.CloseIdleConnections()
	e.admin.CloseIdleConnections()
	if e.lan != nil {
		e.lan.close()
	}
	for _, f := range slices.Backward(e.cleanup) {
		f()
	}
}

// play runs s on m, served from rs as the world's bench does it, with the clients it runs: what the engine holds is
// stopped however the run ends.
func play(ctx context.Context, w *world, s *scenariofile.Scenario, m *machine, l roostdir.Launch, rs *admission.Resolved,
	tools, own map[string]scenario.Client, res Result) (Result, error) {
	e := newEngine(w, m, tools, own)
	defer e.close()
	status, why, err := w.bench.serve(ctx, e, s, l, rs)
	if status != 0 || err != nil {
		res.Status, res.Why = status, why
		return res, err
	}
	return e.run(ctx, s, res)
}

// driven is the bench of a node whose clock is driven and whose machine is simulated.
type driven struct{}

func (driven) serve(ctx context.Context, e *engine, s *scenariofile.Scenario, _ roostdir.Launch, rs *admission.Resolved) (
	Status, string, error) {
	n, err := serve(ctx, rs, epoch, e.w.levelTo(e.m))
	if status, why := unserved(err); status != 0 {
		return status, why, nil
	}
	e.hold(n)
	status, why := e.schedule(s)
	return status, why, nil
}

// unserved is the result where a node of the engine's own could not be made for err, and no status where err is nil.
func unserved(err error) (Status, string) {
	switch {
	case errors.Is(err, node.ErrNoHost):
		return NotApplicable, whyNoHost
	case err != nil:
		return Fail, unmade("node", err)
	}
	return 0, ""
}

// schedule loads what s schedules for the machine on the node, and gives the result where it is refused.
func (e *engine) schedule(s *scenariofile.Scenario) (Status, string) {
	entries, err := s.ScheduleOf(e.m.name, e.m.roles)
	loads := make([]node.Entry, len(entries))
	for i, x := range entries {
		loads[i] = node.Entry(x)
	}
	if err != nil || node.Preload(e.cur.n, loads) != nil {
		return Fail, whySchedule
	}
	return 0, ""
}

// run runs s on the node serving now, and gives its result.
func (e *engine) run(ctx context.Context, s *scenariofile.Scenario, res Result) (Result, error) {
	rep, err := scenario.Run(ctx, s, e.target())
	res.Captures = e.cur.n.Served()
	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case err != nil:
		res.Status, res.Why = Fail, unmade("steps", err)
	case rep.Status == scenario.Passed:
		res.Status = Pass
	default:
		res.Status, res.Why = Fail, rep.Failure.String()
	}
	return res, nil
}

// target is where a scenario runs now: the machine's node as it serves at this moment.
func (e *engine) target() scenario.Target {
	addr := e.cur.n.RedfishAddr().String()
	t := scenario.Target{Client: e.web, Redfish: "https://" + addr, Roles: e.roles(), Machine: e.m.name, Bench: e,
		Admin: e.login, Golden: e.w.r.Golden}
	if len(e.tools)+len(e.own) > 0 {
		t.Clients, t.Tools, t.ClientAddr = e.tools, e.own, addr
	}
	if at := e.cur.n.IPMIAddr(); at != nil {
		e.lan = &console{at: at, clk: clock.Real(), fenced: e.fenced}
		t.IPMI = e.lan
	}
	return t
}

// send is a request to the operator API of the node serving now, and what it answered, cut at limit bytes.
func (e *engine) send(ctx context.Context, method, path string, body []byte, limit int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+e.cur.n.AdminAddr().String()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := e.admin.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, err
	}
	if int64(len(b)) > limit {
		return resp.StatusCode, nil, errLong
	}
	return resp.StatusCode, b, nil
}

// Operate makes the act of the operator API that a scenario names, by its method and path, and gives the status it answered,
// and the reason where it was refused with one.
func (e *engine) Operate(ctx context.Context, act string, body []byte) (int, string, error) {
	if act == scenariofile.ActClockAdvance || act == scenario.WaitAdvance {
		return e.advance(ctx, body, act == scenario.WaitAdvance)
	}
	return e.operator(ctx, act, body)
}

// operator is Operate of an act that the operator API itself makes.
func (e *engine) operator(ctx context.Context, act string, body []byte) (int, string, error) {
	acts := operator.Acts()
	i := slices.IndexFunc(acts, func(a operator.Act) bool { return a.Name == act })
	if i < 0 {
		return 0, "", errNoAct
	}
	code, answer, err := e.send(ctx, acts[i].Method, acts[i].Path, body, maxAnswer)
	return code, operator.Reason(code, answer), err
}

// onClock is the clock's advance on a node whose clock is clk, which is real, where nothing moves it: an operator's step
// waits out its whole length on that clock, and a wait's poll waits as poll does. It answers as the operator's act does:
// 200, or 400 for a body that gives no length.
func onClock(clk clock.Clock, poll func(context.Context, time.Duration) error,
) func(context.Context, []byte, bool) (int, string, error) {
	return func(ctx context.Context, body []byte, polled bool) (int, string, error) {
		var step struct{ By string }
		if json.Unmarshal(body, &step) != nil {
			return http.StatusBadRequest, "", nil
		}
		by, err := time.ParseDuration(step.By)
		if err != nil || by <= 0 {
			return http.StatusBadRequest, "", nil
		}
		if polled {
			err = poll(ctx, by)
		} else {
			err = waitOut(ctx, clk, by)
		}
		if err != nil {
			return 0, "", err
		}
		return http.StatusOK, "", nil
	}
}

// Status is the operator's status document.
func (e *engine) Status(ctx context.Context) ([]byte, error) {
	code, body, err := e.send(ctx, http.MethodGet, "/admin/v1/status", nil, maxAnswer)
	if err != nil || code != http.StatusOK {
		return nil, errAct
	}
	return body, nil
}

func (e *engine) Captured(path string) ([]byte, bool) { return capturedBody(e.cur.n.Capture(), path) }

func (e *engine) CapturedHead(path string) (int, http.Header, bool) {
	return capturedHead(e.cur.n.Capture(), path)
}

func (e *engine) BoundTo(path string) []string { return e.cur.n.BoundTo(path) }

// Level moves the machine to another bundle by the node's own act, which keeps its address.
func (e *engine) Level(ctx context.Context, bundle string) error {
	body, err := json.Marshal(struct {
		Bundle string `json:"bundle"`
	}{bundle})
	if err != nil {
		return errLevel
	}
	if code, _, err := e.Operate(ctx, scenariofile.ActLevel, body); err != nil || code != http.StatusNoContent {
		return errLevel
	}
	return nil
}

// capturedBody is the body the capture holds at path.
func capturedBody(store *importer.Store, path string) ([]byte, bool) {
	res, ok := capturedAt(store, path)
	return res.Body, ok
}

// capturedHead is the status and head the capture holds at path.
func capturedHead(store *importer.Store, path string) (int, http.Header, bool) {
	res, ok := capturedAt(store, path)
	h := http.Header{}
	for _, v := range res.Headers {
		h.Add(v.Name, v.Value)
	}
	return res.Status, h, ok
}

// capturedAt is the answer a capture holds to path, with or without its one trailing slash. A roost machine's capture holds
// no answer to a query, so a path that carries one is none.
func capturedAt(store *importer.Store, path string) (importer.Resource, bool) {
	res, ok := store.Resource(path)
	if !ok {
		res, ok = store.Resource(strings.TrimSuffix(path, "/"))
	}
	return res, ok
}

func (d dataNode) Captured(path string) ([]byte, bool) { return capturedBody(d.store, path) }

// CapturedHead is nothing: a require judges no head, since it sends nothing.
func (dataNode) CapturedHead(string) (int, http.Header, bool) { return 0, nil, false }
