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

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/testkit"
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
	cfg := node.Config{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(),
		IPMIAddr: testkit.Loopback(), AdminToken: adminToken, Seed: []byte("roostrun"), Accounts: []controller.Account{{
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
	// Where the node's host is a virtual machine: the node's clock, which is real, the node as the wait for its rest sees
	// it, and the VM's directory, removed once the node is closed. All nil on a node whose clock is driven.
	vmClk clock.Clock
	rest  settler
	vmDir *hosting
	// shared says the node serving is one that later scenarios use, which close leaves up.
	shared bool
}

var _ scenario.Bench = (*engine)(nil)

// unfollowed has a client hand back a redirect as it came, for the scenario to judge.
func unfollowed(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newEngine(w *world, m *machine, tools, own map[string]scenario.Client) *engine {
	return &engine{w: w, m: m, tools: tools, own: own,
		//nolint:gosec // the run's own node, its certificate made for the run
		web: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
			Timeout: time.Minute, CheckRedirect: unfollowed},
		// A transport of its own: machines run in parallel, and closing a shared one's idle connections at one's end
		// broke a request another had just made on one.
		admin: &http.Client{Transport: &http.Transport{}, Timeout: time.Minute, CheckRedirect: unfollowed}}
}

// close stops the node serving now, and the connections to it, and then removes its VM's directory, which the node's VM
// uses until the node has closed it.
func (e *engine) close() {
	e.web.CloseIdleConnections()
	e.admin.CloseIdleConnections()
	if e.lan != nil {
		e.lan.close()
	}
	if e.cur != nil && !e.shared {
		e.cur.close()
	}
	if e.vmDir != nil {
		e.vmDir.remove()
	}
}

// play runs s on m, served from rs, with the clients it runs: the node is stopped however the run ends.
func play(ctx context.Context, w *world, s *roost.Scenario, m *machine, rs *admission.Resolved,
	tools, own map[string]scenario.Client, res Result) (Result, error) {
	if w.vm != nil {
		if rep, ok := scenario.Unoffered(s, unoffered); ok {
			res.Status, res.Why = NotApplicable, rep.Failure.String()
			return res, nil
		}
		if !onFirstPort(rs.Platform()) {
			res.Status, res.Why = NotApplicable, whyConsole
			return res, nil
		}
	}
	e := newEngine(w, m, tools, own)
	defer e.close()
	var err error
	if w.vm == nil {
		e.cur, err = serve(ctx, rs, epoch, w.levelTo(m))
	} else if e.vmDir, err = w.vm.host(); err == nil {
		e.cur, err = serveOn(ctx, rs, clock.Real(), w.levelTo(m), func(c *node.Config) { c.Host = e.vmDir.host })
	}
	switch {
	case errors.Is(err, node.ErrNoHost):
		res.Status, res.Why = NotApplicable, whyNoHost
		return res, nil
	case err != nil:
		res.Status, res.Why = Fail, unmade("node", err)
		return res, nil
	case w.vm != nil && e.cur.n.HostDisks() == 0:
		res.Status, res.Why = NotApplicable, whyNoDrive
		return res, nil
	case w.vm != nil:
		e.vmClk, e.rest = clock.Real(), e.cur.n
	}
	entries, err := s.ScheduleOf(m.name, m.roles)
	loads := make([]node.Entry, len(entries))
	for i, x := range entries {
		loads[i] = node.Entry(x)
	}
	if err != nil || node.Preload(e.cur.n, loads) != nil {
		res.Status, res.Why = Fail, whySchedule
		return res, nil
	}
	return e.run(ctx, s, res)
}

// run runs s on the node serving now, and gives its result.
func (e *engine) run(ctx context.Context, s *roost.Scenario, res Result) (Result, error) {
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
		Admin: scenario.Login{User: adminUser, Password: adminPass}, Golden: e.w.r.Golden}
	if e.w.emu != nil {
		t.Admin = scenario.Login{User: e.w.emu.User, Password: e.w.emu.Password}
	}
	if len(e.tools)+len(e.own) > 0 {
		t.Clients, t.Tools, t.ClientAddr = e.tools, e.own, addr
	}
	if at := e.cur.n.IPMIAddr(); at != nil {
		e.lan = &console{at: at, clk: clock.Real(), fenced: e.w.emu == nil}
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
		return resp.StatusCode, nil, errLevel
	}
	return resp.StatusCode, b, nil
}

// Operate makes the act of the operator API that a scenario names, by its method and path, and gives the status it answered,
// and the reason where it was refused with one.
func (e *engine) Operate(ctx context.Context, act string, body []byte) (int, string, error) {
	switch {
	case e.vmClk != nil && (act == scenario.ClockAdvance || act == scenario.WaitAdvance):
		return e.advance(ctx, body, act == scenario.WaitAdvance)
	case act == scenario.WaitAdvance:
		act = scenario.ClockAdvance
	}
	acts := operator.Acts()
	i := slices.IndexFunc(acts, func(a operator.Act) bool { return a.Name == act })
	if i < 0 {
		return 0, "", errNoAct
	}
	code, answer, err := e.send(ctx, acts[i].Method, acts[i].Path, body, maxAnswer)
	return code, operator.Reason(code, answer), err
}

// advance is an advance of the clock on a node whose clock is real, where nothing moves it: an operator's step waits out
// its whole length on that clock, and a wait's poll waits for the machine to come to rest, for no longer. It answers as
// the operator's act does: 200, or 400 for a body that gives no length.
func (e *engine) advance(ctx context.Context, body []byte, poll bool) (int, string, error) {
	var step struct{ By string }
	if json.Unmarshal(body, &step) != nil {
		return http.StatusBadRequest, "", nil
	}
	by, err := time.ParseDuration(step.By)
	if err != nil || by <= 0 {
		return http.StatusBadRequest, "", nil
	}
	// A node with no settler runs a firmware, which follows the machine with delays of its own.
	if poll && e.rest != nil {
		err = waitSettled(ctx, e.vmClk, e.rest, by)
	} else {
		err = waitOut(ctx, e.vmClk, by)
	}
	if err != nil {
		return 0, "", err
	}
	return http.StatusOK, "", nil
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
	if code, _, err := e.Operate(ctx, "level", body); err != nil || code != http.StatusNoContent {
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
