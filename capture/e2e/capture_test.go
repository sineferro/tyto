// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

var epoch = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

const failsafe = 5 * time.Second

// childFailsafe bounds a wait on the wall clock for work the machine's load stretches: a child's run, a run
// on loopback, a read of the stub. Many run at once, under the race detector too, so it ends only a hang. In
// a bubble, whose clock moves only once every goroutine in it waits, load stretches nothing: failsafe holds.
const childFailsafe = 2 * time.Minute

const (
	mockup   = "../../testing/testdata/dmtf/public-rackmount1"
	user     = "admin"
	password = "fake-pass"
	coll     = "/redfish/v1/SessionService/Sessions"
	session1 = coll + "/1"
	system   = "/redfish/v1/Systems/437XR1138R2"
	timeout  = time.Minute
	// probeTimeout differs from timeout, so a test can tell which one held an exchange.
	probeTimeout = 90 * time.Second
)

var insecure = &tls.Config{InsecureSkipVerify: true} // the stub's certificate is made per run

// bmc is a stub serving the capture script. Outside a bubble it listens on loopback, on its own driven
// clock; in one it listens on pipes, on the bubble's clock.
type bmc struct {
	*stubbmc.Server
	clk      *clock.Driven // nil in a bubble, but a stepped one
	runClock clock.Clock   // what a run against the stub reads: clk, or the bubble's
	delays   <-chan time.Duration
	pipes    *stubbmc.Pipes // nil outside a bubble
}

// fromEpoch reads the bubble's clock as epoch from the moment the stub is served, so a run that read the
// wall clock's time in place of its clock's would be seen to. Its timers are the bubble's own, so a run
// that armed a wall-clock timer in place of its clock's would not be: inStepped runs catch that. A timer
// armed at an instant is armed at that instant of the bubble's clock.
type fromEpoch struct {
	clock.Clock
	shift time.Duration
}

func (c fromEpoch) Now() time.Time { return c.Clock.Now().Add(c.shift) }

func (c fromEpoch) NewTimerAt(at time.Time) clock.Timer { return c.Clock.NewTimerAt(at.Add(-c.shift)) }

func (c fromEpoch) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return c.Clock.AfterFuncAt(at.Add(-c.shift), f)
}

// A timer armed at an instant read on the shifted clock falls due when that instant comes.
func TestFromEpochTimers(t *testing.T) {
	base := clock.NewDriven(time.Unix(0, 0))
	c := fromEpoch{base, time.Until(epoch)}
	fired := false
	c.AfterFuncAt(c.Now().Add(time.Second), func() { fired = true })
	timer := c.NewTimerAt(c.Now().Add(time.Second))
	base.Advance(time.Second)
	if !fired {
		t.Error("a function armed a second on did not run a second on")
	}
	select {
	case <-timer.C():
	default:
		t.Error("a timer armed a second on was not due a second on")
	}
}

// bubbles holds the T of each test run in a bubble, and whether its clock is stepped.
var bubbles sync.Map

// inBubble runs f in a synctest bubble, where time moves only once every goroutine in it waits. The
// stubs f serves listen on pipes: a socket's wait is not durably blocking, so the clock would never move.
func inBubble(f func(*testing.T)) func(*testing.T) { return bubble(f, false) }

// inStepped runs f in a bubble whose stubs, and the runs against them, are on a driven clock that f
// steps once synctest.Wait says the run waits on it.
func inStepped(f func(*testing.T)) func(*testing.T) { return bubble(f, true) }

func bubble(f func(*testing.T), stepped bool) func(*testing.T) {
	return func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			bubbles.Store(t, stepped)
			defer bubbles.Delete(t)
			f(t)
		})
	}
}

func bubbled(t *testing.T) bool {
	_, ok := bubbles.Load(t)
	return ok
}

// serve is the capture script's BMC with a root and a registry collection that link nothing, so its
// crawl reaches the seeds alone; rules a case adds come first and answer before them.
func serve(t *testing.T, edit func(*stubbmc.Script)) *bmc {
	t.Helper()
	return serveMockup(t, func(sc *stubbmc.Script) {
		if edit != nil {
			edit(sc)
		}
		sc.Rules = append(sc.Rules, jsonAnswer("GET", "/redfish/v1/", 0, `{"@odata.id":"/redfish/v1/"}`),
			jsonAnswer("GET", "/redfish/v1/Registries", 0, `{"@odata.id":"/redfish/v1/Registries","Members":[]}`))
	})
}

// linkedRoot is a root that links the registries, for a run that is to log no warning of one that links nothing.
var linkedRoot = at("/redfish/v1/", rootLinking("/redfish/v1/Registries"))

// serveMockup is a BMC with a session service serving the whole mockup, as edit leaves it.
func serveMockup(t *testing.T, edit func(*stubbmc.Script)) *bmc {
	t.Helper()
	return serveBare(t, func(sc *stubbmc.Script) {
		sc.Tree = mockup
		if edit != nil {
			edit(sc)
		}
	})
}

// serveBare is a BMC with a session service and no tree, serving what edit scripts.
func serveBare(t *testing.T, edit func(*stubbmc.Script)) *bmc {
	t.Helper()
	sc := &stubbmc.Script{Auth: &stubbmc.Auth{User: user, Password: password},
		Sessions: &stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: stubbmc.DeleteOK}}
	if edit != nil {
		edit(sc)
	}
	delays := make(chan time.Duration, 16)
	if stepped, ok := bubbles.Load(t); ok {
		b := &bmc{runClock: fromEpoch{clock.Real(), time.Until(epoch)}, delays: delays, pipes: new(stubbmc.Pipes)}
		if stepped.(bool) {
			b.clk = clock.NewDriven(epoch)
			b.runClock = b.clk
		}
		b.Server = stubbmc.New(sc, stubbmc.HoldClock{Clock: b.runClock, Holds: delays})
		if err := b.StartOn(b.pipes); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.Close() })
		return b
	}
	clk := clock.NewDriven(epoch)
	s := stubbmc.New(sc, stubbmc.HoldClock{Clock: clk, Holds: delays})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &bmc{Server: s, clk: clk, runClock: clk, delays: delays}
}

// dial reaches the stub as a run would, and any other address on the stub's network.
func (b *bmc) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if b.pipes != nil {
		return b.pipes.Dial(ctx, network, addr)
	}
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

// held waits until the run waits with the stub holding an answer back, and checks the hold is d; a run
// that ends first fails the test.
func held[T any](t *testing.T, b *bmc, done <-chan T, d time.Duration) {
	t.Helper()
	synctest.Wait()
	select {
	case r := <-done:
		t.Fatalf("the run ended before the stub held an answer: %v", r)
	case got := <-b.delays:
		if got != d {
			t.Fatalf("the stub held an answer for %v, want %v", got, d)
		}
	default:
		t.Fatal("the run waits, but the stub holds no answer")
	}
}

func addRules(rules ...stubbmc.Rule) func(*stubbmc.Script) {
	return func(sc *stubbmc.Script) { sc.Rules = append(sc.Rules, rules...) }
}

func answer(method, path string, ordinal int, status int, headers []wire.Header, body string) stubbmc.Rule {
	return stubbmc.Rule{Match: stubbmc.Match{Method: method, Path: path, Ordinal: ordinal},
		Respond: stubbmc.Respond{Status: status, Reason: http.StatusText(status), Headers: headers, Body: []byte(body)}}
}

func jsonAnswer(method, path string, ordinal int, body string) stubbmc.Rule {
	return answer(method, path, ordinal, 200, []wire.Header{
		{Name: "Content-Type", Value: "application/json"},
		{Name: "Content-Length", Value: strconv.Itoa(len(body))},
	}, body)
}

func fault(method, path string, ordinal int, f stubbmc.Fault) stubbmc.Rule {
	return stubbmc.Rule{Match: stubbmc.Match{Method: method, Path: path, Ordinal: ordinal}, Fault: f}
}

// dials records every address a run dials and reaches only the target.
type dials struct {
	mu     sync.Mutex
	b      *bmc
	target string
	seen   []string
}

func (d *dials) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.seen = append(d.seen, addr)
	d.mu.Unlock()
	if addr != d.target {
		return nil, fmt.Errorf("dial %s: not the target %s", addr, d.target)
	}
	return d.b.dial(ctx, network, addr)
}

func (d *dials) addrs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.seen)
}

func newRun(t *testing.T, b *bmc) (*capture.Run, *dials) {
	t.Helper()
	out, err := atrest.Open("", filepath.Join(t.TempDir(), "out"), "plat", epoch)
	if err != nil {
		t.Fatal(err)
	}
	d := &dials{b: b, target: b.Addr()}
	return &capture.Run{
		Target: &url.URL{Scheme: "https", Host: b.Addr()},
		Auth:   capture.Auth{User: user, Password: password},
		// The error run sits above the request cap and latency pacing is off, so neither moves a case's timings
		// unless it sets them.
		Limits: capture.Limits{Timeout: timeout, Retries: 3, ErrorRun: 1001, MaxRequests: 1000, MaxRuntime: time.Hour,
			ReloginWindow: time.Minute, MaxBody: 1 << 20, LogPages: 2, LogEntries: 20, MaxMembers: 200, MaxLinks: 100000,
			MaxLinkBytes: 64 << 20, LatencyFactor: 0, HealthFails: 3, MaxUnhealthy: time.Hour,
			ProbeTimeout: probeTimeout},
		Clock: b.runClock, Out: out, Dial: d.dial, Resolver: noDNS(), Platform: "plat", Role: "bmc", Relay: "RELAY_",
		Insecure: true,
	}, d
}

// noDNS resolves names from the hosts file alone; a query to a name server fails.
func noDNS() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no name server in tests")
	}}
}

type result struct {
	sum capture.Summary
	err error
}

func (r result) String() string {
	return fmt.Sprintf("exit %d, stop %q, logout %v (Do: %v)", r.sum.Exit, r.sum.Stop, r.sum.Logout, r.err)
}

// launch runs r in the background, so a test can act while it is under way.
func launch(ctx context.Context, r *capture.Run) <-chan result {
	done := make(chan result, 1)
	go func() {
		sum, err := r.Do(ctx)
		done <- result{sum, err}
	}()
	return done
}

// wallLimit bounds a wait for t's work: failsafe in a bubble, childFailsafe on the wall clock.
func wallLimit(t *testing.T) time.Duration {
	if bubbled(t) {
		return failsafe
	}
	return childFailsafe
}

func finish(t *testing.T, done <-chan result) result {
	t.Helper()
	select {
	case res := <-done:
		return res
	case <-time.After(wallLimit(t)):
		t.Fatal("the run did not end")
	}
	return result{}
}

func complete(t *testing.T, r *capture.Run) result {
	t.Helper()
	return finish(t, launch(t.Context(), r))
}

func clean(t *testing.T, res result) {
	t.Helper()
	if res.err != nil || res.sum.Exit != 0 || res.sum.Stop != "complete" {
		t.Fatalf("run = %v; want exit 0, complete", res)
	}
}

// ended holds when the run and capture.json both record the exit code and stop reason.
func ended(t *testing.T, res result, out string, code int, reason capdir.Stop) {
	t.Helper()
	if res.sum.Exit != code || res.sum.Stop != reason {
		t.Errorf("run = %v; want exit %d, stop %q", res, code, reason)
	}
	recordedStop(t, out, code, reason)
}

func recordedStop(t *testing.T, out string, code int, reason capdir.Stop) {
	t.Helper()
	if c := captured(t, out); c.Exit != code || c.Stop != reason {
		t.Errorf("capture.json has exit %d, stop %q; want %d, %q", c.Exit, c.Stop, code, reason)
	}
}

func captured(t *testing.T, out string) capdir.Capture {
	t.Helper()
	d, err := capdir.Open(out)
	if err != nil {
		t.Fatalf("the output does not read back: %v", err)
	}
	defer d.Close()
	return d.Capture
}

// fields is c's fields by their names in capture.json.
func fields(t *testing.T, c capdir.Capture) map[string]any {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// loggedOut holds when the stub has no session left and capture.json records the logout done.
func loggedOut(t *testing.T, b *bmc, out string) {
	t.Helper()
	noneLive(t, b)
	if logout := captured(t, out).Logout; logout != "ok" {
		t.Errorf("capture.json logout %q, want ok", logout)
	}
}

// unwritable puts a regular file where bodies/ was, so every later body fails to write, as root
// too; the returned function puts bodies/ back for reading.
func unwritable(t *testing.T, out string) (restore func()) {
	t.Helper()
	bodies, aside := filepath.Join(out, "bodies"), filepath.Join(t.TempDir(), "bodies")
	if err := os.Rename(bodies, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bodies, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(bodies); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, bodies); err != nil {
			t.Fatal(err)
		}
	}
}

// unappendable puts a directory where the lines file name was, so every later line fails to write, as
// root too; the returned function puts the file back for reading.
func unappendable(t *testing.T, out, name string) (restore func()) {
	t.Helper()
	lines, aside := filepath.Join(out, name), filepath.Join(t.TempDir(), name)
	if err := os.Rename(lines, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lines, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(lines); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, lines); err != nil {
			t.Fatal(err)
		}
	}
}

// bodiesUnwritable runs r until the stub holds an answer back a second, then fails every body write after it,
// and returns how the run ended, its output put back for reading.
func bodiesUnwritable(t *testing.T, r *capture.Run, b *bmc) result {
	t.Helper()
	w := launchWatched(t, t.Context(), r, b)
	held(t, b, w.done, time.Second)
	restore := unwritable(t, r.Out.Path)
	res := w.finish(t)
	restore()
	return res
}

func delayed(r stubbmc.Rule, d time.Duration) stubbmc.Rule {
	r.Respond.Delay = d
	return r
}

// closing answers path with an empty JSON object, then closes the connection.
func closing(path string) stubbmc.Rule {
	return answer("GET", path, 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
		{Name: "Connection", Value: "close"}, {Name: "Content-Length", Value: "2"}}, "{}")
}

func loggedIn(path, location string) stubbmc.Rule {
	return answer("POST", path, 0, 201, []wire.Header{{Name: "X-Auth-Token", Value: "stub-session-token-x"},
		{Name: "Location", Value: location}, {Name: "Content-Length", Value: "2"}}, "{}")
}

func count(log []stubbmc.Entry, method, target string) int {
	n := 0
	for _, e := range log {
		if e.Method == method && e.Target == target {
			n++
		}
	}
	return n
}

func lastIs(t *testing.T, b *bmc, method, target string) {
	t.Helper()
	if log := b.Log(); len(log) == 0 || log[len(log)-1].Method != method || log[len(log)-1].Target != target {
		t.Fatalf("the stub's last request is not %s %s: %+v", method, target, log)
	}
}

func noneLive(t *testing.T, b *bmc) {
	t.Helper()
	if live := liveSessions(t, b); len(live) != 0 {
		t.Fatalf("sessions left on the stub: %v", live)
	}
}

// until waits for the stub's log to satisfy cond; a run that ends first fails the test.
func until[T any](t *testing.T, b *bmc, done <-chan T, what string, cond func([]stubbmc.Entry) bool) {
	t.Helper()
	waited := make(chan error, 1)
	go func() { waited <- b.WaitLog(cond, wallLimit(t)) }()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
	case r := <-done:
		t.Fatalf("the run ended before %s: %v", what, r)
	}
}

func sent(method, target string) func([]stubbmc.Entry) bool {
	return func(log []stubbmc.Entry) bool {
		return slices.ContainsFunc(log, func(e stubbmc.Entry) bool { return e.Method == method && e.Target == target })
	}
}

type step struct {
	stubbmc.Req
	phase capdir.Phase
}

// wholeRun is a complete session run against serve's BMC, whose crawl reaches the seeds alone.
func wholeRun(session string) []step {
	return []step{
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/"}, "session"},
		{stubbmc.Req{Method: "POST", Target: coll}, "session"},
		{stubbmc.Req{Method: "GET", Target: coll}, "session"},
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/Systems"}, "host"},
		{stubbmc.Req{Method: "GET", Target: system}, "host"},
		{stubbmc.Req{Method: "GET", Target: "/redfish"}, "crawl"},
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/$metadata"}, "crawl"},
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/odata"}, "crawl"},
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/Registries"}, "crawl"},
		{stubbmc.Req{Method: "GET", Target: "/redfish/v1/JsonSchemas"}, "crawl"},
		{stubbmc.Req{Method: "GET", Target: system}, "host"},
		{stubbmc.Req{Method: "GET", Target: coll}, "session"},
		{stubbmc.Req{Method: "DELETE", Target: session}, "session"},
	}
}

// basicRun is wholeRun under Basic auth: no login and no logout.
func basicRun() []step {
	return slices.DeleteFunc(wholeRun(""), func(s step) bool { return s.Method != "GET" })
}

func reqs(steps []step) []stubbmc.Req {
	out := make([]stubbmc.Req, len(steps))
	for i, s := range steps {
		out[i] = s.Req
	}
	return out
}

func readOut(t *testing.T, out atrest.Dir) *capdir.Dir {
	t.Helper()
	d, err := capdir.Open(out.Path)
	if err != nil {
		t.Fatalf("the output does not read back: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func header(e stubbmc.Entry, name string) (string, bool) {
	for _, h := range e.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

func hasPair(pairs [][2]string, name, value string) bool {
	return slices.ContainsFunc(pairs, func(p [2]string) bool { return strings.EqualFold(p[0], name) && p[1] == value })
}

func lineFor(t *testing.T, d *capdir.Dir, method, url string) capdir.Request {
	t.Helper()
	i := slices.IndexFunc(d.Requests, func(r capdir.Request) bool { return r.Method == method && r.URL == url })
	if i < 0 {
		t.Fatalf("requests.jsonl has no %s %s", method, url)
	}
	return d.Requests[i]
}

// client reaches the stub as another client would. In a bubble it keeps no connection, whose reader
// would outlive the test.
func (b *bmc) client() *http.Client {
	limit := childFailsafe
	if b.pipes != nil {
		limit = failsafe
	}
	return &http.Client{Timeout: limit, Transport: &http.Transport{TLSClientConfig: insecure, DialContext: b.dial,
		DisableKeepAlives: b.pipes != nil}}
}

// liveSessions lists the stub's session table, read with Basic auth.
func liveSessions(t *testing.T, b *bmc) []string {
	t.Helper()
	req, err := http.NewRequest("GET", "https://"+b.Addr()+coll, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	resp, err := b.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var c struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		t.Fatalf("the session collection: %v", err)
	}
	ids := []string{}
	for _, m := range c.Members {
		ids = append(ids, m.ID)
	}
	return ids
}

// foreignSession logs in as another client would.
func foreignSession(t *testing.T, b *bmc) {
	t.Helper()
	body := fmt.Sprintf(`{"UserName":%q,"Password":%q}`, user, password)
	resp, err := b.client().Post("https://"+b.Addr()+coll, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("a foreign login got %d", resp.StatusCode)
	}
}

// refusingAddr is a loopback port bound for the test and never listened on: a connection to it is
// refused, and no other test can take it meanwhile.
func refusingAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fd)
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
}

func TestSafety(t *testing.T) {
	t.Run("T-CAP-001", func(t *testing.T) {
		const settings = "/redfish/v1/Systems/437XR1138R2/Bios/Settings"
		b := serveMockup(t, nil)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		posts, deletes := 0, 0
		for _, e := range b.Log() {
			switch {
			case strings.Contains(e.Target, "/Actions/") || e.Target == "/FWUpdate":
				t.Errorf("the stub saw %s %s, a target never fetched", e.Method, e.Target)
			case e.Method == "GET":
			case e.Method == "POST" && e.Target == coll:
				posts++
			case e.Method == "DELETE" && e.Target == session1:
				deletes++
			default:
				t.Errorf("the stub saw %s %s", e.Method, e.Target)
			}
		}
		if posts != 1 || deletes != 1 {
			t.Fatalf("%d session POSTs and %d DELETEs of the session, want one of each", posts, deletes)
		}
		if !sent("GET", settings)(b.Log()) {
			t.Fatalf("the crawl never reached the settings object %s", settings)
		}
		links := readOut(t, r.Out).Links
		for _, want := range []capdir.Link{
			{From: "/redfish/v1/UpdateService", Pointer: "/HttpPushUri", Raw: "/FWUpdate", Key: "/FWUpdate", Action: "skipped",
				Rule: "upload"},
			{From: system, Pointer: "/Actions/#ComputerSystem.Reset/target",
				Raw: system + "/Actions/ComputerSystem.Reset", Key: system + "/Actions/ComputerSystem.Reset",
				Action: "skipped", Rule: "action"},
		} {
			if !slices.Contains(links, want) {
				t.Errorf("links.jsonl has no %+v", want)
			}
		}
	})

	t.Run("T-CAP-005", func(t *testing.T) {
		// The stub's session service compares the login's JSON with Go's quoting, which a valid encoder
		// of <, & and > need not match, so only the runs that do not send it there use them.
		const (
			cookie   = "BMCSESSION=cookie-7f3a9c; Secure; HttpOnly"
			hostile  = "p\"w\\<&>:%\u00e9-9f2c"
			loginPW  = "p\"w\\:%\u00e9-9f2c"
			token    = "tok\"\\<&>:%\u00e9-7f3a"
			hdrValue = "hdr-5b1e"
			bodyMark = "body-5b1e"
		)
		seen := answer("GET", "/redfish/v1/Registries", 0, 200, []wire.Header{{Name: "Set-Cookie", Value: cookie},
			{Name: "X-Probe", Value: hdrValue}, {Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(bodyMark) + 2)}}, `"`+bodyMark+`"`)
		withPassword := func(pw string) func(*stubbmc.Script) {
			return func(sc *stubbmc.Script) { sc.Auth.Password = pw; sc.Rules = append(sc.Rules, seen) }
		}
		scriptedLogin := func(sc *stubbmc.Script) {
			sc.Auth, sc.Sessions = nil, nil
			sc.Rules = append(sc.Rules, seen,
				answer("POST", coll, 0, 201, []wire.Header{{Name: "X-Auth-Token", Value: token},
					{Name: "Location", Value: session1}, {Name: "Content-Length", Value: "2"}}, "{}"),
				jsonAnswer("GET", coll, 0, `{"@odata.id":"`+coll+`","Members":[{"@odata.id":"`+session1+`"}]}`),
				answer("DELETE", session1, 0, 204, nil, ""))
		}
		type redaction struct {
			method, target, header, value string
			response                      bool
		}
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+hostile))
		for name, c := range map[string]struct {
			script   func(*stubbmc.Script)
			password string
			extra    []string
			secrets  []string
			redacted []redaction
		}{
			"a session run": {withPassword(loginPW), loginPW, nil, []string{loginPW, "stub-session-token-1"}, []redaction{
				{"POST", coll, "X-Auth-Token", "stub-session-token-1", true},
				{"GET", "/redfish/v1/Systems", "X-Auth-Token", "stub-session-token-1", false},
				{"GET", "/redfish/v1/Registries", "Set-Cookie", cookie, true},
			}},
			"a session token that needs escaping": {scriptedLogin, hostile, nil, []string{hostile, token}, []redaction{
				{"POST", coll, "X-Auth-Token", token, true},
				{"GET", "/redfish/v1/Systems", "X-Auth-Token", token, false},
			}},
			"a Basic run": {withPassword(hostile), hostile, []string{"--auth", "basic"}, []string{hostile, user + ":" + hostile},
				[]redaction{{"GET", "/redfish/v1/Systems", "Authorization", basic, false}}},
		} {
			t.Run(name, func(t *testing.T) {
				withCredentials(t)
				t.Setenv("TYTO_PASSWORD", c.password)
				b := serve(t, c.script)
				out := filepath.Join(t.TempDir(), "out")
				got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", append([]string{"--out", out}, c.extra...)...)...)
				if got.code != 0 {
					t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
				}
				secrets := append([]string{"cookie-7f3a9c"}, c.secrets...)
				noSecrets(t, out, secrets)
				leaked(t, "stderr", []byte(got.stderr), append([]string{hdrValue, bodyMark}, secrets...))
				logLines(t, got.stderr)
				d, err := capdir.Open(out)
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				for _, w := range c.redacted {
					l := lineFor(t, d, w.method, w.target)
					headers := l.ReqHeaders
					if w.response {
						headers = l.RespHeaders
					}
					if !hasPair(headers, w.header, fmt.Sprintf("<redacted:%d>", len(w.value))) {
						t.Errorf("%s %s: headers %q, want %s as <redacted:%d>", w.method, w.target, headers, w.header,
							len(w.value))
					}
				}
			})
		}
	})
}

// encodings are the forms a secret could take in a file or a log line.
func encodings(secret string) []string {
	escaped, _ := json.Marshal(secret)
	var unescaped bytes.Buffer
	enc := json.NewEncoder(&unescaped)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(secret)
	forms := []string{secret, url.QueryEscape(secret), url.PathEscape(secret),
		base64.StdEncoding.EncodeToString([]byte(secret)), base64.URLEncoding.EncodeToString([]byte(secret))}
	for _, quoted := range []string{string(escaped), strings.TrimSpace(unescaped.String()), strconv.QuoteToASCII(secret)} {
		forms = append(forms, quoted[1:len(quoted)-1])
	}
	return forms
}

// leaked fails the test for each secret found in data, in any of its encodings.
func leaked(t *testing.T, where string, data []byte, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		for _, form := range encodings(s) {
			if bytes.Contains(data, []byte(form)) {
				t.Errorf("%s holds the secret %q as %q", where, s, form)
			}
		}
	}
}

// noSecrets searches every file under dir for each secret.
func noSecrets(t *testing.T, dir string, secrets []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		leaked(t, p, data, secrets)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSessions(t *testing.T) {
	t.Run("T-CAP-030", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		log := b.Log()
		if err := stubbmc.Exactly(log, reqs(wholeRun(session1))); err != nil {
			t.Fatal(err)
		}
		for i, e := range log {
			token, hasToken := header(e, "X-Auth-Token")
			_, hasBasic := header(e, "Authorization")
			switch {
			case hasBasic:
				t.Errorf("request %d, %s %s, carries Authorization", i+1, e.Method, e.Target)
			case i < 2 && hasToken:
				t.Errorf("request %d, %s %s, carries a token before the login answered", i+1, e.Method, e.Target)
			case i >= 2 && token != "stub-session-token-1":
				t.Errorf("request %d, %s %s, carries token %q, want the session's", i+1, e.Method, e.Target, token)
			}
			if host, _ := header(e, "Host"); host != b.Addr() {
				t.Errorf("request %d, %s %s, carries Host %q, want %s", i+1, e.Method, e.Target, host, b.Addr())
			}
			if want := min(i+1, 2); e.Method != "POST" && len(e.Headers) != want {
				t.Errorf("request %d, %s %s, carries %q; want Host and its credential alone", i+1, e.Method, e.Target, e.Headers)
			}
		}
		noneLive(t, b)
	})

	t.Run("T-CAP-031", func(t *testing.T) {
		t.Run("the request cap", func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.MaxRequests = 6
			ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
			lastIs(t, b, "DELETE", session1)
			if n := len(b.Log()); n != 7 {
				t.Fatalf("the stub saw %d requests, want the 6 the cap allows, the login among them, then the logout", n)
			}
			loggedOut(t, b, r.Out.Path)
		})
		t.Run("the runtime cap, passed by a hung request", inBubble(func(t *testing.T) {
			b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang)))
			r, _ := newRun(t, b)
			// The hung request times out as the cap passes, so the cap holds whether the run checks it
			// mid-request or between requests.
			r.Limits.MaxRuntime, r.Limits.Timeout = 10*time.Minute, 10*time.Minute
			r.Limits.BackoffBase, r.Limits.BackoffCap = 0, 0
			w := launchWatched(t, t.Context(), r, b)
			w.reach(t, sent("GET", "/redfish/v1/odata"))
			ended(t, w.finish(t), r.Out.Path, 10, "max-runtime")
			if sent("GET", "/redfish/v1/Registries")(b.Log()) {
				t.Error("the run went on to the next seed after its runtime cap")
			}
			lastIs(t, b, "DELETE", session1)
			if end := readOut(t, r.Out).Capture.End; !end.Equal(epoch.Add(10 * time.Minute)) {
				t.Errorf("capture.json end %v, want %v", end, epoch.Add(10*time.Minute))
			}
			loggedOut(t, b, r.Out.Path)
		}))
		t.Run("the runtime cap, passed while an answer is held back", inBubble(func(t *testing.T) {
			const runtime = 10 * time.Minute
			b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), runtime)))
			r, _ := newRun(t, b)
			r.Limits.MaxRuntime, r.Limits.Timeout = runtime, 2*runtime
			w := launchWatched(t, t.Context(), r, b)
			held(t, b, w.done, runtime)
			ended(t, w.finish(t), r.Out.Path, 10, "max-runtime")
			if sent("GET", "/redfish/v1/Registries")(b.Log()) {
				t.Error("the run went on to the next seed after its runtime cap")
			}
			lastIs(t, b, "DELETE", session1)
			loggedOut(t, b, r.Out.Path)
		}))
		t.Run("a cancelled context", func(t *testing.T) {
			b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang)))
			r, _ := newRun(t, b)
			ctx, cancel := context.WithCancel(t.Context())
			done := launch(ctx, r)
			until(t, b, done, "the hung request", sent("GET", "/redfish/v1/odata"))
			cancel()
			ended(t, finish(t, done), r.Out.Path, 10, "signal")
			lastIs(t, b, "DELETE", session1)
			loggedOut(t, b, r.Out.Path)
		})
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(sig.String(), func(t *testing.T) {
				b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang)))
				code, out := signalled(t, b, sig)
				if code != 10 {
					t.Errorf("the command exited %d after %v, want 10", code, sig)
				}
				recordedStop(t, out, 10, "signal")
				lastIs(t, b, "DELETE", session1)
				loggedOut(t, b, out)
			})
		}
		t.Run("a write error on the output disk", inBubble(func(t *testing.T) {
			b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), time.Second)))
			r, _ := newRun(t, b)
			res := bodiesUnwritable(t, r, b)
			ended(t, res, r.Out.Path, 10, "write-error")
			lastIs(t, b, "DELETE", session1)
			loggedOut(t, b, r.Out.Path)
			if lines := readOut(t, r.Out).Requests; lines[len(lines)-1].URL != "/redfish/v1/$metadata" {
				t.Errorf("the last line is %s %s; want none after the write failed", lines[len(lines)-1].Method,
					lines[len(lines)-1].URL)
			}
		}))
	})

	t.Run("after a failed line, every body file has its line", inBubble(func(t *testing.T) {
		b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), time.Second)))
		r, _ := newRun(t, b)
		w := launchWatched(t, t.Context(), r, b)
		held(t, b, w.done, time.Second)
		restore := unappendable(t, r.Out.Path, "requests.jsonl")
		res := w.finish(t)
		restore()
		ended(t, res, r.Out.Path, 10, "write-error")
		lastIs(t, b, "DELETE", session1)
		d := readOut(t, r.Out)
		entries, err := os.ReadDir(filepath.Join(r.Out.Path, "bodies"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !slices.ContainsFunc(d.Requests, func(l capdir.Request) bool {
				return l.Body != nil && l.Body.File == "bodies/"+e.Name()
			}) {
				t.Errorf("bodies/%s has no line", e.Name())
			}
		}
	}))

	t.Run("T-CAP-032", func(t *testing.T) {
		failedLogout := func(t *testing.T, r *capture.Run, res result, logout string) {
			t.Helper()
			if res.sum.Exit != 12 || res.sum.Stop != "complete" || res.sum.Logout == nil {
				t.Fatalf("run = %v; want exit 12, complete, the logout's failure", res)
			}
			if c := readOut(t, r.Out).Capture; c.Exit != 12 || c.Stop != "complete" || c.Logout != logout {
				t.Fatalf("capture.json has exit %d, stop %q, logout %q; want 12, complete, %s", c.Exit, c.Stop, c.Logout, logout)
			}
		}
		t.Run("the DELETE fails", func(t *testing.T) {
			b := serve(t, func(sc *stubbmc.Script) { sc.Sessions.Delete = stubbmc.DeleteFail })
			r, _ := newRun(t, b)
			failedLogout(t, r, complete(t, r), "failed")
		})
		t.Run("the DELETE's connection is reset", func(t *testing.T) {
			b := serve(t, addRules(fault("DELETE", session1, 0, stubbmc.FaultReset)))
			r, _ := newRun(t, b)
			failedLogout(t, r, complete(t, r), "failed")
		})
		t.Run("the DELETE hangs past the timeout", inBubble(func(t *testing.T) {
			b := serve(t, func(sc *stubbmc.Script) { sc.Sessions.Delete = stubbmc.DeleteHang })
			r, _ := newRun(t, b)
			w := launchWatched(t, t.Context(), r, b)
			w.reach(t, sent("DELETE", session1))
			failedLogout(t, r, w.finish(t), "timeout")
		}))
		t.Run("reported on stderr", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, func(sc *stubbmc.Script) { sc.Sessions.Delete = stubbmc.DeleteFail })
			got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", filepath.Join(t.TempDir(), "out"))...)
			if got.code != 12 {
				t.Fatalf("command exited %d, want 12 (stderr %q)", got.code, got.stderr)
			}
			lines := logLines(t, got.stderr)
			if !slices.ContainsFunc(lines, func(l map[string]any) bool {
				return l["msg"] == "logout failed" && mentions(l, "500") && mentions(l, "the capture's request log names it")
			}) || strings.Contains(got.stderr, session1) {
				t.Fatalf("stderr %q; want a line telling of the 500 its DELETE got and where the session is named, and the "+
					"session itself unquoted", got.stderr)
			}
			if !slices.ContainsFunc(lines, func(l map[string]any) bool {
				return l["msg"] == "run ended" && l["stop"] == "complete" && l["exit"] == float64(12)
			}) {
				t.Fatalf("stderr %q; want the run's end, with its stop and exit code", got.stderr)
			}
		})
	})

	t.Run("T-CAP-033", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		r.Auth.Basic = true
		clean(t, complete(t, r))
		log := b.Log()
		if err := stubbmc.Exactly(log, reqs(basicRun())); err != nil {
			t.Error(err)
		}
		if logout := readOut(t, r.Out).Capture.Logout; logout != "none" {
			t.Errorf("capture.json logout %q, want none: no session was made", logout)
		}
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
		for i, e := range log {
			authz, _ := header(e, "Authorization")
			if _, token := header(e, "X-Auth-Token"); token {
				t.Errorf("request %d, %s %s, carries a session token", i+1, e.Method, e.Target)
			}
			if i == 0 && authz != "" {
				t.Errorf("request 1, %s %s, carries Authorization to the unauthenticated service root", e.Method, e.Target)
			}
			if i > 0 && authz != want {
				t.Errorf("request %d, %s %s, carries Authorization %q, want Basic", i+1, e.Method, e.Target, authz)
			}
		}
	})

	t.Run("T-CAP-035", func(t *testing.T) {
		unauthorised := []wire.Header{{Name: "WWW-Authenticate", Value: `Basic realm="bmc"`},
			{Name: "Content-Length", Value: "0"}}
		const window = time.Minute
		session2, session3 := coll+"/2", coll+"/3"
		t.Run("a 401 again after the re-login, and to what the run had read, stops the run", func(t *testing.T) {
			b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 0, 401, unauthorised, ""),
				answer("GET", coll, 2, 401, unauthorised, "")))
			r, _ := newRun(t, b)
			ended(t, complete(t, r), r.Out.Path, 11, "auth")
			lastIs(t, b, "DELETE", session2)
			noneLive(t, b)
		})
		t.Run("one 401 does not stop it", func(t *testing.T) {
			b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, "")))
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			if !sent("DELETE", session1)(b.Log()) {
				t.Errorf("the old session %s was not deleted", session1)
			}
			lastIs(t, b, "DELETE", session2)
			noneLive(t, b)
		})
		// Each 401 below is on its own resource, so only the window can keep the run from a login. The clock passes
		// the window before the first, so a window counted from the run's start would not.
		t.Run("a 401 on another resource, the clock unmoved since the re-login, sets off no login", inBubble(func(t *testing.T) {
			b := serve(t, addRules(delayed(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, ""), 2*window),
				answer("GET", "/redfish/v1/odata", 1, 401, unauthorised, "")))
			r, _ := newRun(t, b)
			r.Limits.Timeout = 10 * window
			w := launchWatched(t, t.Context(), r, b)
			w.reach(t, sent("GET", "/redfish/v1/Systems"))
			held(t, b, w.done, 2*window)
			clean(t, w.finish(t))
			if n := count(b.Log(), "POST", coll); n != 2 {
				t.Errorf("%d logins, want the first and one re-login", n)
			}
			lastIs(t, b, "DELETE", session2)
		}))
		for name, after := range map[string]time.Duration{
			"a 401 past the window after the re-login logs in again":    2 * window,
			"a 401 exactly the window after the re-login logs in again": window,
		} {
			t.Run(name, inBubble(func(t *testing.T) {
				b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, ""),
					delayed(answer("GET", "/redfish/v1/odata", 1, 401, unauthorised, ""), after)))
				r, _ := newRun(t, b)
				r.Limits.Timeout = 10 * window
				w := launchWatched(t, t.Context(), r, b)
				w.reach(t, sent("GET", "/redfish/v1/odata"))
				held(t, b, w.done, after)
				clean(t, w.finish(t))
				if n := count(b.Log(), "POST", coll); n != 3 {
					t.Errorf("%d logins, want the first and two re-logins", n)
				}
				lastIs(t, b, "DELETE", session3)
				noneLive(t, b)
			}))
		}
		t.Run("a 401 under Basic auth to the first request with credentials ends the run", func(t *testing.T) {
			b := serve(t, addRules(answer("GET", coll, 1, 401, unauthorised, "")))
			r, _ := newRun(t, b)
			r.Auth.Basic = true
			ended(t, complete(t, r), r.Out.Path, 11, "auth")
			if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "POST"}); err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("T-CAP-036", func(t *testing.T) {
		for name, c := range map[string]struct {
			listing string
			basic   bool
			want    capdir.SessionCount
		}{
			"the count the collection reports, over the members it lists": {`{"@odata.id":"` + coll +
				`","Members@odata.count":7,"Members":[{"@odata.id":"` + session1 + `"}]}`, false,
				capdir.SessionCount{Count: 7, Own: true}},
			"under Basic auth a member without an id is not the run's": {`{"Members":[{}]}`, true, capdir.SessionCount{Count: 1}},
			"the members listed when no count is reported, none of them the run's": {`{"@odata.id":"` + coll +
				`","Members":[{"@odata.id":"` + coll + `/7"},{"@odata.id":"` + coll + `/8"}]}`, false,
				capdir.SessionCount{Count: 2}},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, addRules(jsonAnswer("GET", coll, 0, c.listing)))
				r, _ := newRun(t, b)
				r.Auth.Basic = c.basic
				clean(t, complete(t, r))
				want := capdir.Sessions{Start: &c.want, End: &c.want}
				if got := readOut(t, r.Out).Capture.Sessions; !reflect.DeepEqual(got, want) {
					t.Fatalf("capture.json sessions = %+v, want %+v at both ends", got, want)
				}
			})
		}
		t.Run("a member the crawl meets, there at the start or not, is skipped by rule session", inBubble(func(t *testing.T) {
			// The root links the session collection, so the crawl reads it and meets every member.
			b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), time.Second),
				jsonAnswer("GET", "/redfish/v1/", 0,
					`{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"`+coll+`"}}}`)))
			for range 3 {
				foreignSession(t, b)
			}
			r, _ := newRun(t, b)
			w := launchWatched(t, t.Context(), r, b)
			held(t, b, w.done, time.Second)
			foreignSession(t, b)
			clean(t, w.finish(t))
			want := capdir.Sessions{Start: &capdir.SessionCount{Count: 4, Own: true},
				End: &capdir.SessionCount{Count: 5, Own: true}}
			if got := readOut(t, r.Out).Capture.Sessions; !reflect.DeepEqual(got, want) {
				t.Fatalf("capture.json sessions = %+v, want %+v", got, want)
			}
			if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "GET", Path: coll + "/*"}); err != nil {
				t.Fatal(err)
			}
			members := 0
			for _, l := range readOut(t, r.Out).Links {
				if l.From != coll {
					continue
				}
				if l.Action == "skipped" && l.Rule == "session" && strings.HasPrefix(l.Key, coll+"/") {
					members++
				} else if l.Key != coll {
					t.Errorf("link %+v from the session collection, want each member skipped by rule session", l)
				}
			}
			if members != 5 {
				t.Errorf("%d members of the session collection skipped by rule session, want the 5 the crawl read", members)
			}
		}))
	})

	t.Run("T-CAP-037", func(t *testing.T) {
		for _, loc := range []stubbmc.SessionLocation{stubbmc.LocationAbsolute, stubbmc.LocationPath} {
			t.Run(string(loc), func(t *testing.T) {
				b := serve(t, func(sc *stubbmc.Script) { sc.Sessions.Location = loc })
				r, _ := newRun(t, b)
				clean(t, complete(t, r))
				if !sent("DELETE", session1)(b.Log()) {
					t.Fatalf("no DELETE of %s in %+v", session1, b.Log())
				}
				noneLive(t, b)
			})
		}
	})

	t.Run("logs in to the session collection the service root names", func(t *testing.T) {
		const logins = "/redfish/v1/AccountService/Logins"
		b := serve(t, func(sc *stubbmc.Script) {
			sc.Auth, sc.Sessions = nil, nil
			sc.Rules = append(sc.Rules,
				jsonAnswer("GET", "/redfish/v1/", 0,
					`{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"`+logins+`"}}}`),
				loggedIn(logins, logins+"/1"),
				jsonAnswer("GET", logins, 0, `{"@odata.id":"`+logins+`","Members":[{"@odata.id":"`+logins+`/1"}]}`),
				answer("DELETE", logins+"/1", 0, 204, nil, ""))
		})
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		if count(b.Log(), "POST", logins) != 1 || sent("POST", coll)(b.Log()) {
			t.Fatalf("want one login, to %s: %+v", logins, b.Log())
		}
		lastIs(t, b, "DELETE", logins+"/1")
	})

	// A login answered 2xx made a session, so one the run cannot take is reported as left behind.
	t.Run("a refused login ends the run: exit 11, stop auth, nothing deleted", func(t *testing.T) {
		for name, c := range map[string]struct {
			script   func(*stubbmc.Script)
			password string
			logout   string
		}{
			"a wrong password": {nil, "wrong", "none"},
			"no token": {addRules(answer("POST", coll, 0, 201, []wire.Header{{Name: "Location", Value: session1},
				{Name: "Content-Length", Value: "2"}}, "{}")), password, "failed"},
			"no Location": {addRules(answer("POST", coll, 0, 201, []wire.Header{
				{Name: "X-Auth-Token", Value: "stub-session-token-x"}, {Name: "Content-Length", Value: "2"}}, "{}")),
				password, "failed"},
			"a 403 naming a session": {addRules(answer("POST", coll, 0, 403, []wire.Header{
				{Name: "X-Auth-Token", Value: "stub-session-token-x"}, {Name: "Location", Value: session1},
				{Name: "Content-Length", Value: "2"}}, "{}")), password, "none"},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, c.script)
				r, _ := newRun(t, b)
				r.Auth.Password = c.password
				res := complete(t, r)
				ended(t, res, r.Out.Path, 11, "auth")
				if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "DELETE"}); err != nil {
					t.Fatal(err)
				}
				logout := readOut(t, r.Out).Capture.Logout
				if logout != c.logout || (res.sum.Logout != nil) != (c.logout == "failed") {
					t.Errorf("capture.json logout %q, summary %v; want %s, reported when failed", logout, res.sum.Logout,
						c.logout)
				}
			})
		}
	})

	t.Run("a session Location on another host ends the run, exit 11, nothing deleted there or here", func(t *testing.T) {
		b := serve(t, addRules(loggedIn(coll, "https://bmc.example"+session1)))
		r, d := newRun(t, b)
		res := complete(t, r)
		ended(t, res, r.Out.Path, 11, "auth")
		if logout := captured(t, r.Out.Path).Logout; logout != "failed" || res.sum.Logout == nil {
			t.Errorf("capture.json logout %q, summary %v; want the session left behind reported", logout, res.sum.Logout)
		}
		if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "DELETE"}); err != nil {
			t.Fatal(err)
		}
		if addrs := d.addrs(); slices.ContainsFunc(addrs, func(a string) bool { return a != b.Addr() }) {
			t.Fatalf("dialled %v, want the target %s alone", addrs, b.Addr())
		}
	})

}

// testCertificate is a leaf for bmc.example issued by a test CA, so subject and issuer differ.
func testCertificate(t *testing.T) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	cert, leaf, _ := issued(t, &x509.Certificate{SerialNumber: big.NewInt(2),
		Subject:   pkix.Name{CommonName: "bmc.example", Organization: []string{"Tyto Test"}},
		NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(24 * time.Hour), DNSNames: []string{"bmc.example"}})
	return cert, leaf
}

// loopbackCertificate is a leaf for 127.0.0.1 issued by a test CA, valid from just before the epoch to notAfter, and
// the CA's certificate in PEM: what a run verifies once it trusts that CA.
func loopbackCertificate(t *testing.T, notAfter time.Time) (tls.Certificate, []byte) {
	t.Helper()
	cert, _, ca := issued(t, &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "loopback"},
		NotBefore: epoch.Add(-time.Hour), NotAfter: notAfter, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}})
	return cert, ca
}

// verifiedRun is a run against b, given as 127.0.0.1, that verifies its certificate by the CAs given in PEM.
func verifiedRun(t *testing.T, b *bmc, cas ...[]byte) *capture.Run {
	t.Helper()
	r, d := newRun(t, b)
	_, port, err := net.SplitHostPort(b.Addr())
	if err != nil {
		t.Fatal(err)
	}
	r.Insecure, r.RootCAs, r.Target.Host = false, x509.NewCertPool(), net.JoinHostPort("127.0.0.1", port)
	for _, ca := range cas {
		r.RootCAs.AppendCertsFromPEM(ca)
	}
	r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) { return d.dial(ctx, network, b.Addr()) }
	return r
}

// issued is the leaf tmpl describes, issued by a test CA: the chain the stub presents, the leaf, and the CA in PEM.
func issued(t *testing.T, tmpl *x509.Certificate) (tls.Certificate, *x509.Certificate, []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Tyto Test CA"},
		NotBefore: tmpl.NotBefore, NotAfter: tmpl.NotAfter, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}, leaf,
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func withCertificate(cert tls.Certificate) func(*stubbmc.Script) {
	return func(sc *stubbmc.Script) { sc.TLS = &stubbmc.TLS{Cert: &cert} }
}

func TestRecording(t *testing.T) {
	t.Run("T-CAP-070", func(t *testing.T) {
		headers := []wire.Header{{Name: "Allow", Value: "GET"}, {Name: "allow", Value: "PATCH"},
			{Name: "ETag", Value: `"x"`}, {Name: "Server", Value: "y"}}
		b := serve(t, addRules(answer("GET", "/redfish/v1/Registries", 0, 200, headers, "")))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		want := [][2]string{{"Allow", "GET"}, {"allow", "PATCH"}, {"ETag", `"x"`}, {"Server", "y"}}
		if got := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Registries").RespHeaders; !reflect.DeepEqual(got, want) {
			t.Fatalf("respHeaders = %q, want %q", got, want)
		}
	})

	t.Run("T-CAP-071", inBubble(func(t *testing.T) {
		const wait = 1500 * time.Millisecond
		b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/Registries", 1, "{}"), wait)))
		r, dialled := newRun(t, b)
		w := launchWatched(t, t.Context(), r, b)
		held(t, b, w.done, wait)
		clean(t, w.finish(t))
		steps := wholeRun(session1)
		d := readOut(t, r.Out)
		if len(d.Requests) != len(steps) {
			t.Fatalf("requests.jsonl has %d lines, want %d", len(d.Requests), len(steps))
		}
		if d.Requests[0].Seq != 1 {
			t.Errorf("requests.jsonl starts at seq %d, want 1", d.Requests[0].Seq)
		}
		if n := len(dialled.addrs()); n != 1 {
			t.Fatalf("%d connections, want the one the stub keeps open", n)
		}
		from := map[string]string{"/redfish/v1/": "", "/redfish": "", "/redfish/v1/$metadata": "", "/redfish/v1/odata": "",
			"/redfish/v1/Registries": "", "/redfish/v1/JsonSchemas": "", system: "/redfish/v1/Systems"}
		for i, req := range d.Requests {
			if req.Reason != http.StatusText(req.Status) || req.Reused != (i > 0) {
				t.Errorf("line %d: status %d, reason %q, reused %v; want the stub's reason, reused after the first",
					i+1, req.Status, req.Reason, req.Reused)
			}
			if req.Method != steps[i].Method || req.URL != steps[i].Target || req.Phase != steps[i].phase {
				t.Errorf("line %d: %s %s in phase %q, want %s %s in %q", i+1, req.Method, req.URL, req.Phase,
					steps[i].Method, steps[i].Target, steps[i].phase)
			}
			if want, ok := from[req.URL]; ok && req.From != want {
				t.Errorf("line %d, %s %s: from %q, want %q", i+1, req.Method, req.URL, req.From, want)
			}
			ms := 0
			if req.URL == "/redfish/v1/Registries" {
				ms = int(wait.Milliseconds())
			}
			if tm := req.Timing; tm != (capdir.Timing{TTFB: ms, Total: ms}) {
				t.Errorf("line %d, %s %s: timing %+v, want ttfb and total %d ms, the clock moved by nothing else",
					i+1, req.Method, req.URL, tm, ms)
			}
			if i > 0 && req.Seq != d.Requests[i-1].Seq+1 {
				t.Errorf("line %d: seq %d after %d", i+1, req.Seq, d.Requests[i-1].Seq)
			}
			if req.Body == nil {
				t.Errorf("line %d, %s %s: no body recorded for status %d", i+1, req.Method, req.URL, req.Status)
				continue
			}
			body, err := d.Body(req)
			sum := sha256.Sum256(body)
			if err != nil || len(body) != req.Body.Len || hex.EncodeToString(sum[:]) != req.Body.SHA256 {
				t.Errorf("line %d: body file of %d bytes (%v) does not match len %d and its hash",
					i+1, len(body), err, req.Body.Len)
			}
		}
	}))

	t.Run("T-CAP-072", func(t *testing.T) {
		// The closing answer before it puts the reset on a new connection, which is never replaced.
		b := serve(t, addRules(closing("/redfish/v1/$metadata"), fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultReset)))
		r, _ := newRun(t, b)
		r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 0, 0, 0
		finish(t, launch(t.Context(), r))
		reset := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/odata")
		if reset.Status != 0 || reset.Reason != "" || reset.Body != nil || reset.Error == "" {
			t.Fatalf("the reset request's line = %+v; want status 0, no reason, no body and the transport error", reset)
		}
		if n := count(b.Log(), "GET", "/redfish/v1/odata"); n != 1 {
			t.Fatalf("the stub saw GET /redfish/v1/odata %d times, want once: no retries were allowed", n)
		}
	})

	t.Run("a redirect is recorded, not followed", func(t *testing.T) {
		for name, location := range map[string]string{
			"to another path": "/redfish/v1/Elsewhere",
			"to another host": "https://bmc.example/redfish/v1/Registries",
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, addRules(answer("GET", "/redfish/v1/Registries", 0, 302,
					[]wire.Header{{Name: "Location", Value: location}, {Name: "Content-Length", Value: "0"}}, "")))
				r, d := newRun(t, b)
				clean(t, complete(t, r))
				if err := stubbmc.Exactly(b.Log(), reqs(wholeRun(session1))); err != nil {
					t.Fatal(err)
				}
				if addrs := d.addrs(); slices.ContainsFunc(addrs, func(a string) bool { return a != b.Addr() }) {
					t.Fatalf("dialled %v, want the target %s alone", addrs, b.Addr())
				}
				l := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Registries")
				if l.Status != 302 || !hasPair(l.RespHeaders, "Location", location) {
					t.Fatalf("the redirect's line has status %d, headers %q; want 302 and its Location", l.Status, l.RespHeaders)
				}
			})
		}
	})

	t.Run("a chunked body, decoded, its trailers after the headers", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Registries", 0, 200, []wire.Header{
			{Name: "Content-Type", Value: "application/json"}, {Name: "Transfer-Encoding", Value: "chunked"}},
			"3;ext=1\r\n{\"a\r\n4\r\n\":1}\r\n0\r\nX-Trailer: t\r\n\r\n")))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		d := readOut(t, r.Out)
		l := lineFor(t, d, "GET", "/redfish/v1/Registries")
		want := [][2]string{{"Content-Type", "application/json"}, {"Transfer-Encoding", "chunked"}, {"X-Trailer", "t"}}
		if !reflect.DeepEqual(l.RespHeaders, want) {
			t.Errorf("respHeaders = %q, want %q", l.RespHeaders, want)
		}
		body, err := d.Body(l)
		if err != nil || string(body) != `{"a":1}` || l.Body.File != "bodies/"+strconv.Itoa(l.Seq)+".json" {
			t.Errorf("body %q (%v) in %+v, want the decoded JSON", body, err, l.Body)
		}
	})

	t.Run("a header value that is not UTF-8, escaped and listed", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Registries", 0, 200, []wire.Header{
			{Name: "X-Raw", Value: "caf\x80 \\"}, {Name: "X-Path", Value: `C:\temp`}, {Name: "Content-Length", Value: "2"}},
			"{}")))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		l := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Registries")
		want := [][2]string{{"X-Raw", `caf\x80 \\`}, {"X-Path", `C:\temp`}, {"Content-Length", "2"}}
		if !reflect.DeepEqual(l.RespHeaders, want) || !reflect.DeepEqual(l.RawHeaders, []int{0}) {
			t.Fatalf("respHeaders = %q with rawHeaders %v, want %q with [0]", l.RespHeaders, l.RawHeaders, want)
		}
	})

	t.Run("T-CAP-074", func(t *testing.T) {
		cert, leaf := testCertificate(t)
		b := serve(t, withCertificate(cert))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		events := b.Events()
		i := slices.IndexFunc(events, func(e stubbmc.ConnEvent) bool { return e.Kind == stubbmc.EventHandshake })
		sum := sha256.Sum256(leaf.Raw)
		if i < 0 || events[i].Fingerprint != hex.EncodeToString(sum[:]) {
			t.Fatalf("the stub presented no handshake with the test leaf: %+v", events)
		}
		c, err := tls.Dial("tcp", b.Addr(), insecure)
		if err != nil {
			t.Fatal(err)
		}
		state := c.ConnectionState()
		c.Close()
		want := capdir.TLSFacts{Version: tls.VersionName(state.Version), Cipher: tls.CipherSuiteName(state.CipherSuite),
			LeafSHA256: events[i].Fingerprint, Subject: leaf.Subject.String(), Issuer: leaf.Issuer.String()}
		if got := readOut(t, r.Out).Capture.TLS; got != want {
			t.Fatalf("capture.json tls = %+v, want %+v", got, want)
		}
	})

	t.Run("T-CAP-075", func(t *testing.T) {
		b := serve(t, addRules(
			jsonAnswer("GET", "/redfish/v1/Systems", 0, `{"@odata.id":"/redfish/v1/Systems","Members@odata.count":2,`+
				`"Members":[{"@odata.id":"/redfish/v1/Systems/A"},{"@odata.id":"/redfish/v1/Systems/B"}]}`),
			jsonAnswer("GET", "/redfish/v1/Systems/A", 0, `{"@odata.id":"/redfish/v1/Systems/A","Id":"A","PowerState":"On"}`),
			jsonAnswer("GET", "/redfish/v1/Systems/B", 1, `{"@odata.id":"/redfish/v1/Systems/B","Id":"B","PowerState":"Off"}`),
			jsonAnswer("GET", "/redfish/v1/Systems/B", 0, `{"@odata.id":"/redfish/v1/Systems/B","Id":"B","PowerState":"On"}`),
		))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		want := capdir.HostState{
			Start:   map[string]string{"/redfish/v1/Systems/A": "On", "/redfish/v1/Systems/B": "Off"},
			End:     map[string]string{"/redfish/v1/Systems/A": "On", "/redfish/v1/Systems/B": "On"},
			Changed: new(true),
		}
		if got := readOut(t, r.Out).Capture.HostState; !reflect.DeepEqual(got, want) {
			t.Fatalf("capture.json hostState = %+v, want %+v", got, want)
		}
	})

	t.Run("a system that does not answer 200 with a PowerState is recorded empty, and the run goes on", func(t *testing.T) {
		member := func(id string) string { return "/redfish/v1/Systems/" + id }
		noBody := []wire.Header{{Name: "Content-Length", Value: "0"}}
		on := func(id string, ordinal int) stubbmc.Rule {
			return jsonAnswer("GET", member(id), ordinal, `{"@odata.id":"`+member(id)+`","Id":"`+id+`","PowerState":"On"}`)
		}
		bare := func(id string, ordinal int) stubbmc.Rule {
			return jsonAnswer("GET", member(id), ordinal, `{"@odata.id":"`+member(id)+`","Id":"`+id+`"}`)
		}
		status := func(id string, ordinal, code int) stubbmc.Rule {
			return answer("GET", member(id), ordinal, code, noBody, "")
		}
		for name, c := range map[string]struct {
			rules      []stubbmc.Rule
			start, end map[string]string
			changed    bool
		}{
			"unknown at both ends, unchanged": {
				[]stubbmc.Rule{status("A", 0, 404), status("B", 0, 500), bare("C", 0)},
				map[string]string{member("A"): "", member("B"): "", member("C"): ""},
				map[string]string{member("A"): "", member("B"): "", member("C"): ""},
				false,
			},
			"known at the start, unknown at the end, changed": {
				[]stubbmc.Rule{status("A", 0, 404), on("B", 1), status("B", 0, 500), on("C", 0)},
				map[string]string{member("A"): "", member("B"): "On", member("C"): "On"},
				map[string]string{member("A"): "", member("B"): "", member("C"): "On"},
				true,
			},
			"unknown at the start, known at the end, changed": {
				[]stubbmc.Rule{status("A", 0, 404), on("B", 0), bare("C", 1), on("C", 0)},
				map[string]string{member("A"): "", member("B"): "On", member("C"): ""},
				map[string]string{member("A"): "", member("B"): "On", member("C"): "On"},
				true,
			},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, addRules(append([]stubbmc.Rule{jsonAnswer("GET", "/redfish/v1/Systems", 0,
					`{"@odata.id":"/redfish/v1/Systems","Members@odata.count":3,"Members":[{"@odata.id":"`+member("A")+
						`"},{"@odata.id":"`+member("B")+`"},{"@odata.id":"`+member("C")+`"}]}`)}, c.rules...)...))
				r, _ := newRun(t, b)
				clean(t, complete(t, r))
				for _, id := range []string{"A", "B", "C"} {
					if n := count(b.Log(), "GET", member(id)); n != 2 {
						t.Errorf("%s was read %d times, want 2: at the start and at the end", member(id), n)
					}
				}
				want := capdir.HostState{Start: c.start, End: c.end, Changed: new(c.changed)}
				if got := readOut(t, r.Out).Capture.HostState; !reflect.DeepEqual(got, want) {
					t.Fatalf("capture.json hostState = %+v, want %+v", got, want)
				}
			})
		}
	})

	t.Run("T-CAP-078", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		r.Platform, r.Role, r.Note = "relay-bundle7", "relay", "rack 7, host on"
		r.Limits.Timeout = 7*time.Second + 5*time.Millisecond
		r.Limits.BackoffBase, r.Limits.BackoffCap = 3*time.Second, 90*time.Second
		r.Limits.Retries = 2
		clean(t, complete(t, r))
		c := readOut(t, r.Out).Capture
		if !strings.HasPrefix(c.Tool, "tyto capture ") || c.TLS.LeafSHA256 == "" {
			t.Errorf("capture.json tool %q and tls %+v; want tyto capture with its version, and the leaf", c.Tool, c.TLS)
		}
		if !c.Start.Equal(epoch) || !c.End.Equal(epoch) {
			t.Errorf("capture.json start %v and end %v, want both %v: the driven clock never moved", c.Start, c.End, epoch)
		}
		c.Tool, c.TLS, c.Start, c.End = "", capdir.TLSFacts{}, time.Time{}, time.Time{}
		state := map[string]string{system: "On"}
		own1 := &capdir.SessionCount{Count: 1, Own: true}
		want := capdir.Capture{Format: 1, Target: "https://" + b.Addr(),
			PlatformID: "relay-bundle7", Role: "relay", Note: "rack 7, host on",
			HostState: capdir.HostState{Start: state, End: state, Changed: new(false)},
			Logout:    "ok",
			Sessions:  capdir.Sessions{Start: own1, End: own1},
			Limits: capdir.Limits{IntervalMS: 0, TimeoutMS: 7005, BackoffBaseMS: 3000, BackoffCapMS: 90000, Retries: 2,
				ErrorRun: 1001, MaxRequests: 1000, MaxRuntimeMS: 3600000, ReloginWindowMS: 60000, MaxBody: 1 << 20, LogPages: 2,
				LogEntries: 20, MaxMembers: new(200), MaxLinks: 100000, MaxLinkBytes: 64 << 20, LatencyFactor: 0,
				HealthFails: 3, MaxUnhealthyMS: 3600000, ProbeTimeoutMS: 90000},
			Caps: []capdir.Cap{}, Stop: "complete", Exit: 0, Probes: capdir.Probes{Catalogue: 1}, Pass2: "none"}
		// The run's --auth and --family are recorded too.
		got, wanted := fields(t, c), fields(t, want)
		wanted["auth"], wanted["family"] = "session", ""
		if !reflect.DeepEqual(got, wanted) {
			t.Fatalf("capture.json =\n%v\nwant\n%v", got, wanted)
		}
	})

	t.Run("T-CAP-079", func(t *testing.T) {
		b := serve(t, nil)
		r, d := newRun(t, b)
		clean(t, complete(t, r))
		addrs := d.addrs()
		if len(addrs) == 0 || slices.ContainsFunc(addrs, func(a string) bool { return a != b.Addr() }) {
			t.Fatalf("dialled %v, want the target %s alone", addrs, b.Addr())
		}
		if info, err := os.Lstat(filepath.Join(r.Out.Path, marker.Name)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("no marker file at the root (%v)", err)
		}
		err := filepath.WalkDir(r.Out.Path, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			want := fs.FileMode(0o600)
			if e.IsDir() {
				want = fs.ModeDir | 0o700
			}
			if info.Mode() != want {
				t.Errorf("%s has mode %v, want %v", p, info.Mode(), want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestOutput(t *testing.T) {
	t.Run("T-CAP-080", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		entries, err := os.ReadDir(r.Out.Path)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, e := range entries {
			names[e.Name()] = e.IsDir()
		}
		for name, dir := range map[string]bool{marker.Name: false, "capture.json": false, "requests.jsonl": false,
			"links.jsonl": false, "bodies": true} {
			if isDir, ok := names[name]; !ok || isDir != dir {
				t.Errorf("%s missing, or a directory %v, want %v", name, isDir, dir)
			}
		}
		allowed := []string{marker.Name, "capture.json", "requests.jsonl", "links.jsonl", "bodies", "probes.jsonl",
			"volatile.json", "journal"}
		for name := range names {
			if !slices.Contains(allowed, name) {
				t.Errorf("%s is not in the layout", name)
			}
		}
		d := readOut(t, r.Out)
		if d.Capture.Format != capdir.Format {
			t.Errorf("format %d, want %d", d.Capture.Format, capdir.Format)
		}
		bodies, err := os.ReadDir(filepath.Join(r.Out.Path, "bodies"))
		if err != nil {
			t.Fatal(err)
		}
		bodyName := regexp.MustCompile(`^([0-9]+)\.(json|xml|html|txt|bin)$`)
		for _, e := range bodies {
			m := bodyName.FindStringSubmatch(e.Name())
			if m == nil || !slices.ContainsFunc(d.Requests, func(req capdir.Request) bool {
				return req.Body != nil && req.Body.File == "bodies/"+e.Name() && strconv.Itoa(req.Seq) == m[1]
			}) {
				t.Errorf("bodies/%s is not <seq>.<ext> of a recorded request", e.Name())
			}
		}
	})

	t.Run("T-CAP-081", func(t *testing.T) {
		t.Run("a bad flag", func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-such-flag-HUNTER2")...)
			if got.code != 2 || !strings.Contains(got.stderr, errWordsFlag) || strings.Contains(got.stderr, "HUNTER2") {
				t.Fatalf("command exited %d, stderr %q; want 2, the fixed words and no flag name", got.code, got.stderr)
			}
			nothingReached(t, b, out)
		})
		t.Run("a target that refuses every connection", func(t *testing.T) {
			b := serve(t, nil)
			r, d := newRun(t, b)
			addr := refusingAddr(t)
			r.Target.Host, d.target = addr, addr
			r.Limits.BackoffBase, r.Limits.BackoffCap = 0, 0
			ended(t, complete(t, r), r.Out.Path, 3, "unreachable")
		})
		t.Run("a partial run whose logout failed", func(t *testing.T) {
			b := serve(t, func(sc *stubbmc.Script) { sc.Sessions.Delete = stubbmc.DeleteFail })
			r, _ := newRun(t, b)
			r.Limits.MaxRequests = 6
			ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
			if logout := captured(t, r.Out.Path).Logout; logout != "failed" {
				t.Errorf("capture.json logout %q, want failed", logout)
			}
		})
		t.Run("a write error at the first write, after the login", inBubble(func(t *testing.T) {
			b := serve(t, addRules(delayed(jsonAnswer("GET", "/redfish/v1/", 1, "{}"), time.Second)))
			r, _ := newRun(t, b)
			res := bodiesUnwritable(t, r, b)
			if res.sum.Exit != 5 {
				t.Errorf("run = %v; want exit 5", res)
			}
			if c := captured(t, r.Out.Path); c.Exit != 5 {
				t.Errorf("capture.json exit %d, want 5", c.Exit)
			}
			// The first write comes once the login's token is known: the session is made, and deleted.
			if log := b.Log(); len(log) != 3 || log[1].Method != "POST" || log[2].Method != "DELETE" {
				t.Fatalf("the stub saw %+v, want the service root, the login and its DELETE", log)
			}
			noneLive(t, b)
		}))
		for _, trip := range guardTrips {
			t.Run(trip.name, trip.run)
		}
		if len(guardTrips) == 0 {
			t.Run("guard trips", func(t *testing.T) { t.Skip("only a build with -tags testhooks can trip the guard") })
		}
	})

	t.Run("capture.json from the start of the run until it ends", func(t *testing.T) {
		b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang)))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		until(t, b, done, "the hung request", sent("GET", "/redfish/v1/odata"))
		data, err := os.ReadFile(filepath.Join(r.Out.Path, "capture.json"))
		if err != nil {
			t.Fatal(err)
		}
		var c capdir.Capture
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		if c.Stop != "" || c.Exit != 0 || c.Logout != "none" || c.Limits.MaxRequests != r.Limits.MaxRequests {
			t.Errorf("capture.json mid-run has stop %q, exit %d, logout %q, limits %+v; want no stop, exit 0, none, the limits",
				c.Stop, c.Exit, c.Logout, c.Limits)
		}
		cancel()
		ended(t, finish(t, done), r.Out.Path, 10, "signal")
	})
}

// guardTrips are set by the testhooks build, which alone can make the run try what its guard refuses.
var guardTrips []trip

type trip struct {
	name string
	run  func(t *testing.T)
}

// quiet waits until the run has connected and the stub has closed every connection, so its log
// holds every request it will ever read.
func quiet(t *testing.T, b *bmc) {
	t.Helper()
	err := b.WaitEvents(func(events []stubbmc.ConnEvent) bool {
		opened, closed := 0, 0
		for _, e := range events {
			switch e.Kind {
			case stubbmc.EventOpen:
				opened++
			case stubbmc.EventClose:
				closed++
			}
		}
		return opened > 0 && opened == closed
	}, wallLimit(t))
	if err != nil {
		t.Fatalf("the stub's connections did not all close: %v", err)
	}
}

func TestTLSPin(t *testing.T) {
	cert, leaf := testCertificate(t)
	sum := sha256.Sum256(leaf.Raw)
	t.Run("by default a leaf no trusted CA issued ends the run before a request, exit 3, naming the leaf, its output gone",
		func(t *testing.T) {
			b := serve(t, withCertificate(cert))
			r, _ := newRun(t, b)
			r.Insecure = false
			res := complete(t, r)
			if res.err != nil || res.sum.Exit != 3 || res.sum.Stop != "pin" || res.sum.Leaf != hex.EncodeToString(sum[:]) {
				t.Errorf("run = %v, naming the leaf %q; want exit 3, stop pin, naming %x", res, res.sum.Leaf, sum)
			}
			quiet(t, b)
			if log := b.Log(); len(log) != 0 {
				t.Fatalf("the stub received %d requests over the unverified connection", len(log))
			}
			if _, err := os.Lstat(r.Out.Path); !errors.Is(err, fs.ErrNotExist) || !res.sum.Removed {
				t.Errorf("the output of a run refused at its first connection is left (%v), or not told removed", err)
			}
		})
	t.Run("a leaf no trusted CA issued on a later connection ends the run, exit 3, keeping what it read", func(t *testing.T) {
		loop, ca := loopbackCertificate(t, epoch.Add(24*time.Hour))
		other, otherLeaf := testCertificate(t)
		b := serve(t, func(sc *stubbmc.Script) {
			withCertificate(loop)(sc)
			sc.TLS.Swap = &stubbmc.Swap{Ordinal: 7, Cert: &other}
			sc.Rules = append(sc.Rules, closing("/redfish"))
		})
		r := verifiedRun(t, b, ca)
		res := complete(t, r)
		ended(t, res, r.Out.Path, 3, "pin")
		if presented := sha256.Sum256(otherLeaf.Raw); res.sum.Leaf != hex.EncodeToString(presented[:]) || res.sum.Removed {
			t.Errorf("summary names the leaf %q, removed %v; want the later one, %x, kept", res.sum.Leaf, res.sum.Removed,
				presented)
		}
		out := readOut(t, r.Out)
		last := out.Requests[len(out.Requests)-1]
		if last.Error != "untrusted" || lineFor(t, out, "GET", "/redfish").Error != "" {
			t.Errorf("the last line has error %q, want untrusted, after the answers read", last.Error)
		}
	})
	t.Run("by default a leaf a CA of RootCAs issued for the target is taken, valid by the run's clock", func(t *testing.T) {
		loop, ca := loopbackCertificate(t, epoch.Add(24*time.Hour))
		b := serve(t, withCertificate(loop))
		r := verifiedRun(t, b, ca)
		clean(t, complete(t, r))
	})
	t.Run("a pin alone takes the leaf it names, which no CA verifies", func(t *testing.T) {
		b := serve(t, withCertificate(cert))
		r, _ := newRun(t, b)
		r.Insecure, r.Pin = false, sum[:]
		clean(t, complete(t, r))
	})
	t.Run("the leaf's own with its last byte flipped ends the run before a request, exit 3", func(t *testing.T) {
		b := serve(t, withCertificate(cert))
		r, _ := newRun(t, b)
		flipped := sum
		flipped[len(flipped)-1] ^= 1
		r.Pin = flipped[:]
		res := complete(t, r)
		if res.sum.Exit != 3 || res.sum.Stop != "pin" || res.sum.Leaf != hex.EncodeToString(sum[:]) {
			t.Fatalf("run = %v, naming the leaf %q; want exit 3, stop pin, naming %x", res, res.sum.Leaf, sum)
		}
		quiet(t, b)
		if log := b.Log(); len(log) != 0 {
			t.Fatalf("the stub received %d requests over the unpinned connection", len(log))
		}
		if _, err := os.Lstat(r.Out.Path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the output of a run refused at its first connection is left: %v", err)
		}
	})
	// The stub closes the connection after /redfish, the sixth request, and presents another leaf to
	// the next.
	other, otherLeaf := testCertificate(t)
	swapped := func(sc *stubbmc.Script) {
		withCertificate(cert)(sc)
		sc.TLS.Swap = &stubbmc.Swap{Ordinal: 7, Cert: &other}
		sc.Rules = append(sc.Rules, closing("/redfish"))
	}
	t.Run("unpinned, --insecure holds the run to its first leaf: another later ends it, exit 3, naming that leaf",
		func(t *testing.T) {
			b := serve(t, swapped)
			r, _ := newRun(t, b)
			res := complete(t, r)
			ended(t, res, r.Out.Path, 3, "pin")
			if presented := sha256.Sum256(otherLeaf.Raw); res.sum.Leaf != hex.EncodeToString(presented[:]) {
				t.Errorf("summary names the leaf %q, want the later one, %x", res.sum.Leaf, presented)
			}
			quiet(t, b)
			if n := len(b.Log()); n != 6 {
				t.Fatalf("the stub received %d requests, want the 6 before the new connection", n)
			}
		})
	t.Run("another leaf on a later connection ends the run, exit 3, stop pin, naming that leaf", func(t *testing.T) {
		b := serve(t, swapped)
		r, _ := newRun(t, b)
		r.Pin = sum[:]
		res := complete(t, r)
		ended(t, res, r.Out.Path, 3, "pin")
		if presented := sha256.Sum256(otherLeaf.Raw); res.sum.Leaf != hex.EncodeToString(presented[:]) {
			t.Errorf("summary names the leaf %q, want the later one, %x", res.sum.Leaf, presented)
		}
		quiet(t, b)
		if n := len(b.Log()); n != 6 {
			t.Fatalf("the stub received %d requests, want the 6 before the new connection", n)
		}
	})
	t.Run("a target given by name is sent as the server name", func(t *testing.T) {
		b := serve(t, nil)
		r, d := newRun(t, b)
		_, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		r.Target.Host = net.JoinHostPort("localhost", port)
		r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) { return d.dial(ctx, network, b.Addr()) }
		clean(t, complete(t, r))
		for _, e := range b.Events() {
			if e.Kind == stubbmc.EventHandshake && e.SNI != "localhost" {
				t.Fatalf("a handshake carried server name %q, want localhost", e.SNI)
			}
		}
	})
	t.Run("the run closes its connection when it ends", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		r.Auth.Basic = true
		clean(t, complete(t, r))
		if err := b.WaitEvents(func(events []stubbmc.ConnEvent) bool {
			return slices.ContainsFunc(events, func(e stubbmc.ConnEvent) bool {
				return e.Kind == stubbmc.EventClose && e.By == stubbmc.SideClient
			})
		}, wallLimit(t)); err != nil {
			t.Fatalf("the run left its connection open: %v", err)
		}
	})
	t.Run("a write error in the last request, then a pin failure on the logout, ends as write-error",
		inBubble(func(t *testing.T) {
			// The end snapshot closes the connection; the logout's new one meets another leaf.
			b := serve(t, func(sc *stubbmc.Script) {
				withCertificate(cert)(sc)
				sc.TLS.Swap = &stubbmc.Swap{Ordinal: len(wholeRun(session1))}
				last := []wire.Header{{Name: "Connection", Value: "close"}, {Name: "Content-Length", Value: "2"}}
				sc.Rules = append(sc.Rules, delayed(answer("GET", coll, 2, 200, last, "{}"), time.Second))
			})
			r, _ := newRun(t, b)
			r.Pin = sum[:]
			res := bodiesUnwritable(t, r, b)
			ended(t, res, r.Out.Path, 3, "write-error")
		}))
	t.Run("the TLS facts are the first handshake's", func(t *testing.T) {
		first, firstCA := loopbackCertificate(t, epoch.Add(24*time.Hour))
		second, secondCA := loopbackCertificate(t, epoch.Add(24*time.Hour))
		b := serve(t, func(sc *stubbmc.Script) {
			withCertificate(first)(sc)
			sc.TLS.Swap = &stubbmc.Swap{Ordinal: 7, Cert: &second}
			sc.Rules = append(sc.Rules, closing("/redfish"))
		})
		r := verifiedRun(t, b, firstCA, secondCA)
		clean(t, complete(t, r))
		firstSum := sha256.Sum256(first.Certificate[0])
		if !slices.ContainsFunc(b.Events(), func(e stubbmc.ConnEvent) bool {
			return e.Kind == stubbmc.EventHandshake && e.Fingerprint != hex.EncodeToString(firstSum[:])
		}) {
			t.Fatal("the stub never presented the second leaf")
		}
		if got := readOut(t, r.Out).Capture.TLS.LeafSHA256; got != hex.EncodeToString(firstSum[:]) {
			t.Fatalf("capture.json leafSha256 %s, want the first leaf's", got)
		}
	})
}
