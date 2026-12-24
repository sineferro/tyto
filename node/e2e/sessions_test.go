// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

func TestReplaySessions(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-061", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		r := redfishDo(t, n, "GET", "/redfish/v1", "")
		var root struct {
			Systems, Chassis, Managers, TelemetryService struct {
				ID string `json:"@odata.id"`
			}
			Links struct {
				Sessions struct {
					ID string `json:"@odata.id"`
				}
			}
		}
		if err := json.Unmarshal([]byte(r.Body), &root); r.Status != 200 || err != nil || root.Systems.ID == "" ||
			root.Chassis.ID == "" || root.Managers.ID == "" || root.TelemetryService.ID == "" || root.Links.Sessions.ID == "" {
			t.Fatalf("GET /redfish/v1 with no credentials = %d %q, want 200 linking Systems, Chassis, Managers, "+
				"TelemetryService and Links.Sessions", r.Status, r.Body)
		}
		if r := redfishDo(t, n, "GET", root.Systems.ID, ""); !isUnauthorized(r) {
			t.Errorf("GET %s with no credentials = %d %q, want the unauthorised form: only the root is open", root.Systems.ID,
				r.Status, r.Body)
		}
		token, location := login(t, n)
		var c struct {
			Members []struct {
				ID string `json:"@odata.id"`
			}
		}
		live := redfishDo(t, n, "GET", root.Links.Sessions.ID, "", "X-Auth-Token", token)
		if err := json.Unmarshal([]byte(live.Body), &c); err != nil || len(c.Members) != 1 || c.Members[0].ID != location {
			t.Errorf("Links.Sessions = %d %q, want the live collection listing only the new session %s", live.Status,
				live.Body, location)
		}
	})
	t.Run("T-REPLAY-062", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		token, location := login(t, n)
		u, err := url.Parse(location)
		if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(location, sessionsAt+"/") {
			t.Errorf("Location %q, want a path under %s, not an absolute URL", location, sessionsAt)
		}
		r := redfishDo(t, n, "GET", sessionsAt, "", "X-Auth-Token", token)
		if !strings.Contains(r.Body, `"`+location+`"`) {
			t.Errorf("the collection the service lists is %q, want it to hold %s", r.Body, location)
		}
		if m := redfishDo(t, n, "GET", location, "", "X-Auth-Token", token); m.Status != 200 {
			t.Errorf("GET %s = %d, want 200", location, m.Status)
		}
	})
	t.Run("T-REPLAY-065", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		token, _ := login(t, n)
		readsWith(t, n, "a token", token)
		if r := redfishDo(t, n, "GET", systemsAt, "", "Authorization", basicOf(nodeAdmin)); r.Status != 200 {
			t.Errorf("GET with Basic auth = %d %q, want 200", r.Status, r.Body)
		}
		if r := redfishDo(t, n, "GET", systemsAt, ""); !isUnauthorized(r) {
			t.Errorf("GET with no credentials = %d %v %q, want the unauthorised form", r.Status, r.Header, r.Body)
		}
	})
	t.Run("T-REPLAY-068", func(t *testing.T) {
		baseA, baseB := clock.NewDriven(epoch), clock.NewDriven(epoch)
		a := replayNode(t, sessionCapture(300), baseA, nil)
		b := replayNode(t, sessionCapture(600), baseB, nil)
		expires := func(name string, n *node.Node, base *clock.Driven, idle time.Duration) {
			t.Helper()
			token, _ := login(t, n)
			base.Advance(idle - time.Second)
			readsWith(t, n, fmt.Sprintf("%s, idle %v", name, idle-time.Second), token)
			base.Advance(idle)
			refusedWith(t, n, fmt.Sprintf("%s, idle %v after a use", name, idle), token)
		}
		expires("node A, captured 300 s", a, baseA, 300*time.Second)
		expires("node B, captured 600 s", b, baseB, 600*time.Second)
		adminWant(t, a, 204, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`)
		expires("node A, overridden to 45 s", a, baseA, 45*time.Second)
		expires("node B, after A's override", b, baseB, 600*time.Second)
	})
	t.Run("T-REPLAY-106", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		type sent struct{ method, path, query, auth string }
		var want []sent
		var statuses []int
		step := func(s sent, body string, h ...string) reply {
			t.Helper()
			adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", fmt.Sprintf(`{"by":"%ds"}`, len(want)+1))
			target := s.path
			if s.query != "" {
				target += "?" + s.query
			}
			r := redfishDo(t, n, s.method, target, body, h...)
			want, statuses = append(want, s), append(statuses, r.Status)
			return r
		}
		step(sent{"GET", "/redfish/v1", "", "none"}, "")
		step(sent{"GET", systemsAt, "", "basic"}, "", "Authorization", basicOf(nodeAdmin))
		created := step(sent{"POST", sessionsAt, "", "none"}, loginJSON(nodeAdmin))
		token, location := created.Header.Get("X-Auth-Token"), created.Header.Get("Location")
		step(sent{"GET", systemsAt, "", "token"}, "", "X-Auth-Token", token)
		step(sent{"GET", systemsAt, "$top=1&$skip=x", "token"}, "", "X-Auth-Token", token+"-guess")
		step(sent{"DELETE", location, "", "token"}, "", "X-Auth-Token", token)
		code, body := adminSend(t, n, "GET", "/admin/v1/requests", "")
		var rows []logRow
		if err := json.Unmarshal([]byte(body), &rows); code != 200 || err != nil || len(rows) != len(want) {
			t.Fatalf("the request log = %d %q (%v), want 200 and %d entries", code, body, err, len(want))
		}
		for i, w := range want {
			got := rows[i]
			at := epoch.Add(time.Duration((i+1)*(i+2)/2) * time.Second)
			if got.Method != w.method || got.Path != w.path || got.Query != w.query || got.Auth != w.auth ||
				got.Status != statuses[i] || !got.At.Equal(at) || got.Done.Before(got.At) {
				t.Errorf("entry %d = %+v, want %s %s ?%s auth %s status %d at %v", i, got, w.method, w.path, w.query, w.auth,
					statuses[i], at)
			}
		}
		index := func(method, path string) int {
			return slices.IndexFunc(rows, func(r logRow) bool { return r.Method == method && r.Path == path })
		}
		if create, logout := index("POST", sessionsAt), index("DELETE", location); create < 0 || logout < 0 || create > logout {
			t.Errorf("the log does not show the create (%d) before the logout (%d)", create, logout)
		}
		if token == "" || strings.Contains(body, token) || strings.Contains(body, nodeAdmin.Password) {
			t.Errorf("the request log holds a credential, or no session was made")
		}
	})
	t.Run("T-REPLAY-107", func(t *testing.T) {
		base := clock.NewDriven(epoch)
		n := replayNode(t, sessionCapture(300), base, nil)
		dated := func(want time.Time) {
			t.Helper()
			r := redfishDo(t, n, "GET", "/redfish/v1", "")
			if got := r.Header.Values("Date"); len(got) != 1 || got[0] != want.Format(http.TimeFormat) {
				t.Errorf("Date %q, want only %q", got, want.Format(http.TimeFormat))
			}
		}
		dated(epoch)
		adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"90s"}`)
		dated(epoch.Add(90 * time.Second))
		adminWant(t, n, 200, "POST", "/admin/v1/clock/scale", `{"scale":10}`)
		base.Advance(time.Second)
		dated(epoch.Add(100 * time.Second))
		token, _ := login(t, n)
		adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"299s"}`)
		readsWith(t, n, "idle 299 s by advance", token)
		base.Advance(29 * time.Second)
		readsWith(t, n, "idle 290 s at scale 10", token)
		base.Advance(30 * time.Second)
		refusedWith(t, n, "idle 300 s at scale 10", token)
		code, body := adminSend(t, n, "GET", "/admin/v1/clock", "")
		var c struct {
			Now   time.Time
			Scale float64
		}
		if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil || c.Scale != 10 ||
			!c.Now.Equal(epoch.Add((100+299+290+300)*time.Second)) {
			t.Errorf("GET clock = %d %q, want scale 10 and the node's time", code, body)
		}
	})
}

// collectionBody is a session collection of 90 bytes.
var collectionBody = `{"Members":[],"Name":"` + strings.Repeat("c", 90-len(`{"Members":[],"Name":""}`)) + `"}`

// emulatedSessions are session forms the family gives where no capture does, each with the place it came from.
func emulatedSessions(base profile.Sessions) profile.Sessions {
	base.Timeout = profile.Value[time.Duration]{V: 20 * time.Minute, From: profile.Manual}
	base.Unauthorized = profile.Value[profile.Answer]{V: profile.Answer{Status: 401,
		Headers: [][]string{{"WWW-Authenticate", `Sigil realm="test-realm"`}}}, From: profile.Provisional}
	base.Logout = profile.Value[profile.Answer]{V: profile.Answer{Status: 204}, From: profile.Emulated}
	base.Session = profile.Value[profile.Named]{V: profile.Named{Type: "#Session.v1_9_0.Session", Name: "Test Session"},
		From: profile.Provisional}
	base.Token = profile.Value[profile.Token]{V: profile.Token{Alphabet: "abcdefghijklmnopqrstuvwxyz0123456789", Length: 20},
		From: profile.Emulated}
	base.Collection = profile.Value[string]{V: collectionBody, From: profile.Emulated}
	return base
}

func TestSessionValidity(t *testing.T) {
	t.Parallel()
	needsHooks(t)
	table := withRules(t, func(p *profile.Profile) { p.Sessions = emulatedSessions(p.Sessions) })
	listed := func(s *importer.Store) []operator.Sourced {
		cfg := rootCfg(t, testkit.Loopback())
		cfg.Capture, cfg.Profiles = s, table
		return serving(t, cfg).Validity().Source
	}
	t.Run("the family's session timeout is listed only when the capture holds none", func(t *testing.T) {
		want := operator.Sourced{Controller: "bmc", Name: "session timeout where none is captured", Value: "20m0s",
			From: "manual"}
		if got := listed(importedAs(t, rootDump(t), sessionFamily, table)); !slices.Contains(got, want) {
			t.Errorf("a capture with no SessionService lists %+v, want %+v", got, want)
		}
		if got := listed(sessionStore(t, sessionCapture(300))); slices.ContainsFunc(got, func(s operator.Sourced) bool {
			return s.Name == want.Name
		}) {
			t.Errorf("a capture holding SessionTimeout lists %q", want.Name)
		}
	})
	t.Run("the family's emulated session forms are listed, the unauthorised one with its realm", func(t *testing.T) {
		got := listed(importedAs(t, rootDump(t), sessionFamily, table))
		for _, want := range []operator.Sourced{
			{Controller: "bmc", Name: "logout form", Value: "204", From: "emulated"},
			{Controller: "bmc", Name: "session resource", Value: `#Session.v1_9_0.Session "Test Session"`, From: "provisional"},
			{Controller: "bmc", Name: "token form", Value: "20 of 36 characters", From: "emulated"},
			{Controller: "bmc", Name: "session collection where none is captured", Value: "90 bytes", From: "emulated"},
			{Controller: "bmc", Name: "unauthorised form", Value: `401 Sigil realm="test-realm"`, From: "provisional"},
		} {
			if !slices.Contains(got, want) {
				t.Errorf("source %+v, want %+v", got, want)
			}
		}
	})
}

// The unauthorised answer a capture's no-credentials probe holds is served for any path asked, naming that path, and a
// query is answered or refused only once the credentials are known.
func TestCapturedUnauthorised(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"plain", "forms", "relay"} {
		t.Run("machine="+name, func(t *testing.T) {
			m := machines.Named(t, name)
			table := m.Families(t)
			table = profiledAs(table, m.Machine.Family, func(p *profile.Profile) { p.Queries = servedQueries(1) })
			s := importedAs(t, m.Sanitized(t, fixtures.CaptureDirPasses), m.Machine.Family, table)
			r := replaying(t, s, table)
			unauth, ok := probeAnswers(t, s)["no-credentials"]
			refused := m.Machine.Answers.Unauthorized
			named := bytes.Contains(unauth.Answer.Body, []byte(`"`+unauth.Target+`"`))
			if !ok || refused == nil || unauth.Answer.Status != refused.Status || !named {
				t.Fatal("the capture holds no unauthorised answer naming its no-credentials probe's target")
			}
			r.Account = controller.Account{}
			for _, path := range []string{m.Chassis(), m.Manager() + "/LogServices", m.Chassis() + "/a'b&c<d>"} {
				want := *unauth.Answer
				quoted, _ := json.Marshal(path)
				want.Body = bytes.ReplaceAll(want.Body, []byte(unauth.Target), quoted[1:len(quoted)-1])
				want.Headers = slices.Clone(want.Headers)
				for i, h := range want.Headers {
					if strings.EqualFold(h.Name, "Content-Length") {
						want.Headers[i].Value = strconv.Itoa(len(want.Body))
					}
				}
				got := r.Fetch(t, "GET", path)
				asCaptured(t, "GET "+path+" with no credentials", got, want)
				if got.Status != refused.Status || bytes.Contains(got.Body, []byte(unauth.Target)) {
					t.Errorf("GET %s with no credentials = %d, want %d naming the path, not the probe's target", path, got.Status,
						refused.Status)
				}
			}
			system := m.System()
			for _, target := range []string{system + "?$top=-1", system + "?$expand=.($levels=1)", system + "?$bogus=1"} {
				r.Account = replayAccount
				if got := r.Fetch(t, "GET", target); got.Status == refused.Status {
					t.Errorf("GET %s with credentials = %d, want it answered", target, got.Status)
				}
				r.Account = controller.Account{}
				if got := r.Fetch(t, "GET", target); got.Status != refused.Status || !bytes.Contains(got.Body, []byte(system)) {
					t.Errorf("GET %s with no credentials = %d %.200q, want the unauthorised form naming the path", target,
						got.Status, got.Body)
				}
			}
			r.Account = replayAccount
			withCredentials := r.Fetch(t, "GET", "/redfish/v1?$top=-1")
			r.Account = controller.Account{}
			if got := r.Fetch(t, "GET", "/redfish/v1?$top=-1"); withCredentials.Status/100 != 4 || got.Status != 200 {
				t.Errorf("GET /redfish/v1?$top=-1 = %d with credentials, %d without; want a refusal, then the root alone",
					withCredentials.Status, got.Status)
			}
		})
	}
}

// redirectedAs fails unless the answer is a 301 with no body and the one Location want.
func redirectedAs(t *testing.T, what string, got *wire.Response, want string) {
	t.Helper()
	if loc, n := value(got.Headers, "Location"); got.Status != 301 || len(got.Body) != 0 || n != 1 || loc != want {
		t.Errorf("%s = %d %.100q, Location %q (%d of them); want 301 to %q", what, got.Status, got.Body, loc, n, want)
	}
}

// afterDelay sends a GET of target and fails unless it is answered only once the node clock has moved delay past
// the moment the node began to wait: nothing a second before, the answer at it.
func afterDelay(t *testing.T, r *replay, target string, delay time.Duration) *wire.Response {
	t.Helper()
	return afterDelayWith(t, r, target, delay, wire.Header{Name: "Host", Value: "bmc"})
}

// afterDelayWith is afterDelay sending the headers hs, and no others.
func afterDelayWith(t *testing.T, r *replay, target string, delay time.Duration, hs ...wire.Header) *wire.Response {
	t.Helper()
	type result struct {
		resp *wire.Response
		err  error
	}
	waiting := r.clk.Waiters()
	done := make(chan result, 1)
	go func() {
		req := &wire.Request{Method: "GET", Target: target, Proto: "HTTP/1.1", Headers: append(r.Credentials(), hs...)}
		var body []byte
		resp, _, err := r.Client.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
			var err error
			body, err = io.ReadAll(b)
			return err
		})
		if resp != nil {
			resp.Body = body
		}
		done <- result{resp, err}
	}()
	if err := r.clk.BlockUntil(waiting+1, 10*time.Second); err != nil {
		select {
		case res := <-done:
			t.Fatalf("GET %.80s was answered at once, %v, not after the delay", target, res.err)
		default:
			t.Fatalf("GET %.80s never waited on the node clock: %v", target, err)
		}
	}
	r.clk.Advance(delay - time.Second)
	select {
	case <-done:
		t.Fatalf("GET %.80s was answered a second before its delay", target)
	default:
	}
	r.clk.Advance(time.Second)
	res := nodetest.Within(t, done)
	if res.err != nil {
		t.Fatalf("GET %.80s: %v", target, res.err)
	}
	return res.resp
}

// A level that answers every query alike, after a delay, answers only a client the session table lets through: one
// without credentials is refused at once, as on any path it guards.
func TestUnreadQueryNeedsCredentials(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "plain")
	table := m.Families(t)
	redirects := refusedQueries()
	redirects.All = manual(profile.Refusal{Status: 301, Form: profile.Empty, Location: "https://"})
	redirects.AllAfter = manual(10 * time.Second)
	table = profiledAs(table, m.Machine.Family, func(p *profile.Profile) { p.Queries = redirects })
	s, err := importedMachine(t, m, fixtures.CrawlDir, nil, table)
	testkit.Must(t, err)
	moved := replaying(t, s, table)
	target := m.System() + "?$select=Id"
	moved.Account = controller.Account{}
	if got := moved.Fetch(t, "GET", target); got.Status != 401 || moved.clk.Waiters() != 0 {
		t.Errorf("GET ?$select=Id with no credentials = %d, %d waits on the node clock; want 401 at once", got.Status,
			moved.clk.Waiters())
	}
	moved.Account = replayAccount
	redirectedAs(t, "GET ?$select=Id with credentials", afterDelay(t, moved, target, 10*time.Second),
		"https://bmc"+m.System()+"/?$select=Id")
}

// TestPasswordChangeSessions pins that a password change ends the account's sessions, but on a machine whose platform
// names password-keeps-sessions.
func TestPasswordChangeSessions(t *testing.T) {
	t.Parallel()
	const keeping = "password-keeps-sessions"
	t.Run("kept where the platform names it", func(t *testing.T) {
		machines.Each(t, []string{keeping}, func(t *testing.T, m *machines.M) { changed(t, m, true) })
	})
	t.Run("ended where it does not", func(t *testing.T) {
		m := machines.Named(t, "relay")
		if m.Has(keeping) {
			t.Fatalf("machine %s names %s", m.Name, keeping)
		}
		changed(t, m, false)
	})
}

// changed creates an account on m, logs it in, changes its password, and fails unless its session then reads as keeps
// says.
func changed(t *testing.T, m *machines.M, keeps bool) {
	t.Helper()
	const account = `{"UserName":"pwk-a","Password":"pw-pwk-0123","RoleId":"ReadOnly","Enabled":true}`
	r := firstModelled(t, m)
	made := r.Fetch(t, "POST", "/redfish/v1/AccountService/Accounts", account)
	loc, _ := wire.Get(made.Headers, "Location")
	if made.Status != http.StatusCreated || loc == "" {
		t.Fatalf("the account's create = %d at %q, want 201", made.Status, loc)
	}
	bare := func(method, path, token, body string) *wire.Response {
		req := r.Request(method, path, nil, body)
		req.Headers = []wire.Header{{Name: "Host", Value: "bmc"}, {Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))}}
		if token != "" {
			req.Headers = append(req.Headers, wire.Header{Name: "X-Auth-Token", Value: token})
		}
		return r.Send(t, req)
	}
	login := bare("POST", "/redfish/v1/SessionService/Sessions", "", `{"UserName":"pwk-a","Password":"pw-pwk-0123"}`)
	token, _ := wire.Get(login.Headers, "X-Auth-Token")
	if login.Status != http.StatusCreated || token == "" {
		t.Fatalf("the account's login = %d, want 201 and a token", login.Status)
	}
	if got := r.Fetch(t, "PATCH", loc, `{"Password":"pw-pwk-4567"}`); got.Status/100 != 2 {
		t.Fatalf("the password change = %d, want it done", got.Status)
	}
	got := bare("GET", m.System(), token, "")
	if want := map[bool]int{true: http.StatusOK, false: http.StatusUnauthorized}[keeps]; got.Status != want {
		t.Errorf("a read with the session made before the change = %d, want %d", got.Status, want)
	}
}

// TestRequestsDropped pins that run validity counts the request-log entries that gave way to newer ones, since a
// client's own requests may be among them, and lists none while the log holds every request.
func TestRequestsDropped(t *testing.T) {
	t.Parallel()
	machines.Sample(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		r := firstModelled(t, m)
		dropped := func() (int, bool) {
			raw, ok := statusBlock(t, r.n)["requestsDropped"]
			var n int
			if ok && json.Unmarshal(raw, &n) != nil {
				t.Fatalf("requestsDropped %s", raw)
			}
			return n, ok
		}
		held := len(requestLog(t, r.n))
		for range 4096 - held {
			r.Fetch(t, "GET", "/redfish/v1")
		}
		if n, ok := dropped(); ok {
			t.Fatalf("with the log full the block counts %d dropped, want none listed", n)
		}
		for range 3 {
			r.Fetch(t, "GET", "/redfish/v1")
		}
		if n, _ := dropped(); n != 3 {
			t.Errorf("the block counts %d dropped, want the 3 that gave way", n)
		}
	})
}

// TestRequestsKeptAcrossReset pins that a client's reset of the manager keeps the log, so counts nothing dropped.
func TestRequestsKeptAcrossReset(t *testing.T) {
	t.Parallel()
	t.Run("a client's reset of the manager keeps the log, so counts nothing dropped", func(t *testing.T) {
		m := machines.Named(t, "relay")
		mgr := m.Manager()
		if mgr == "" || m.Declared(t, mgr, "/Actions/#Manager.Reset") == "" {
			t.Fatal("the relay machine's manager advertises no reset")
		}
		r := firstModelled(t, m)
		for range 20 {
			r.Fetch(t, "GET", "/redfish/v1/EvidenceOfAProbe")
		}
		before := len(requestLog(t, r.n))
		if got := r.Fetch(t, "POST", mgr+"/Actions/Manager.Reset", `{"ResetType":"GracefulRestart"}`); got.Status/100 != 2 {
			t.Fatalf("the reset = %d, want it done", got.Status)
		}
		if held := len(requestLog(t, r.n)); held != before+1 || accounted(t, r.n) != held {
			t.Errorf("after the reset %d logged and %d accounted, want %d logged and nothing dropped", held,
				accounted(t, r.n), before+1)
		}
	})
}
