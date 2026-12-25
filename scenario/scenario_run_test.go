// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sineferro/tyto/scenario"
)

func TestScenarioUnsaid(t *testing.T) {
	t.Run("a read with no expect must be read, and a write with none must be taken", func(t *testing.T) {
		b := newSCBMC(t)
		made := "{method: POST, path: /redfish/v1/Created, body: {}}"
		scPassed(t, scRun(t, "", ses(get("/redfish/v1/Plain", ""), made), b.target()))
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Nothing", "")), b.target()), 0, 0, 0, "outcome")
		scFailed(t, scRun(t, "", ses("{method: POST, path: /redfish/v1/Refuse, body: {}}"), b.target()), 0, 0, 0, "outcome")
	})
}

func TestScenarioOpenLogsOut(t *testing.T) {
	made := func(over func(w http.ResponseWriter, r *http.Request) bool) (*scBMC, *atomic.Int32) {
		var deleted atomic.Int32
		b := newSCBMC(t)
		b.over = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/9") {
				deleted.Add(1)
				w.WriteHeader(204)
				return true
			}
			return over(w, r)
		}
		return b, &deleted
	}
	t.Run("a created session with no token is ended by the login", func(t *testing.T) {
		b, deleted := made(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "POST" {
				w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/9")
				w.WriteHeader(201)
				return true
			}
			return false
		})
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Plain", "")), b.target()), 0, -1, -1, "login")
		if deleted.Load() != 1 {
			t.Errorf("%d logouts, want 1", deleted.Load())
		}
	})
	t.Run("a created session with a Location that is no path is ended by the id of its answer", func(t *testing.T) {
		b, deleted := made(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "POST" {
				w.Header().Set("X-Auth-Token", "t")
				w.Header().Set("Location", "/redfish/v1/../x")
				w.WriteHeader(201)
				_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/SessionService/Sessions/9"}`))
				return true
			}
			return false
		})
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Plain", "")), b.target()), 0, -1, -1, "login")
		if deleted.Load() != 1 {
			t.Errorf("%d logouts, want 1", deleted.Load())
		}
	})
	t.Run("a refused login ends nothing", func(t *testing.T) {
		b, deleted := made(func(http.ResponseWriter, *http.Request) bool { return false })
		tg := b.target()
		tg.Admin.Password = "wrong"
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Plain", "")), tg), 0, -1, -1, "login")
		if deleted.Load() != 0 {
			t.Errorf("%d logouts, want none", deleted.Load())
		}
	})
}

func TestScenarioHeldClient(t *testing.T) {
	t.Run("a redirect is the answer, and is not followed to another listener", func(t *testing.T) {
		var hits atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
		t.Cleanup(other.Close)
		b := newSCBMC(t)
		b.over = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/redfish/v1/Moved" {
				http.Redirect(w, r, other.URL+"/x", http.StatusFound)
				return true
			}
			return false
		}
		scPassed(t, scRun(t, "", ses(get("/redfish/v1/Moved", "expect: {status: 302}")), b.target()))
		if hits.Load() != 0 {
			t.Errorf("the other listener took %d requests", hits.Load())
		}
	})
}

func TestScenarioPathAfterSubstitution(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Evil"] = `{"A":"/redfish/v1/a%2Fb","B":"/redfish/v1/a%5Cb","C":"/redfish/v1/%2e%2E/x",` +
		`"D":"/redfish/v1/Plain"}`
	for _, c := range []struct{ at, why string }{{"A", "substitution"}, {"B", "substitution"}, {"C", "substitution"}, {"D", ""}} {
		s := scn(t, "", ses(get("/redfish/v1/Evil", "save: [{name: v, at: /"+c.at+"}]"), get("\"{$v}\"", "")))
		if c.why == "" {
			scPassed(t, scGo(t, s, b.target()))
		} else {
			scFailed(t, scGo(t, s, b.target()), 0, 1, -1, c.why)
		}
	}
}

func TestScenarioSameOfNothing(t *testing.T) {
	b := newSCBMC(t)
	b.over = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/redfish/v1/Empty", "/redfish/v1/Empty2":
			w.WriteHeader(401)
			return true
		case "/redfish/v1/Empty3":
			w.WriteHeader(403)
			return true
		}
		return false
	}
	save := get("/redfish/v1/Empty", "expect: {status: 401}, save: [{name: no, answer: true}]")
	same := func(path string, status int) string {
		return get(path, fmt.Sprintf("expect: {status: %d, at: {\"\": {same: no}}}", status))
	}
	scPassed(t, scRun(t, "", ses(save, same("/redfish/v1/Empty2", 401)), b.target()))
	scFailed(t, scRun(t, "", ses(save, same("/redfish/v1/Empty3", 403)), b.target()), 0, 1, 1, "same")
	scFailed(t, scRun(t, "", ses(save, same("/redfish/v1/Plain", 200)), b.target()), 0, 1, 1, "same")
}

func TestScenarioEachRefreshesTheTag(t *testing.T) {
	var mu sync.Mutex
	tag := 1
	b := newSCBMC(t)
	b.over = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/redfish/v1/Tagged" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("ETag", fmt.Sprintf("\"t%d\"", tag))
		if r.Method == "PATCH" {
			if r.Header.Get("If-Match") != fmt.Sprintf("\"t%d\"", tag) {
				w.WriteHeader(412)
				return true
			}
			tag++
			w.Header().Set("ETag", fmt.Sprintf("\"t%d\"", tag))
			w.WriteHeader(204)
			return true
		}
		_, _ = w.Write([]byte(`{"L":["a","b","c"]}`))
		return true
	}
	each := "{method: PATCH, path: /redfish/v1/Tagged, match: true, body: {V: \"{item}\"}, each: {in: l}, " +
		"expect: {outcome: ok}}"
	steps := ses(get("/redfish/v1/Tagged", "save: [{name: l, at: /L}]"), each)
	scPassed(t, scRun(t, "", steps, b.target()))
	if tag != 4 {
		t.Errorf("%d writes took, want 3", tag-1)
	}
}

// pipes is a listener of in-memory connections, which a test inside a synctest bubble can serve HTTP over.
type pipes struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

func (p *pipes) Addr() net.Addr { return &net.UnixAddr{Name: "pipes", Net: "unix"} }

// piped is b's target served over in-memory connections by a client with no timeout of its own. It must be called inside
// the bubble, and the server ends with the test.
func piped(t *testing.T, b *scBMC) scenario.Target {
	l := &pipes{conns: make(chan net.Conn), done: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(b.serve)}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	tg := b.target()
	tg.Redfish = "http://bmc"
	tg.Client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, s := net.Pipe()
		select {
		case l.conns <- s:
			return c, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}}
	return tg
}

func TestScenarioLogoutBound(t *testing.T) {
	// unanswered holds every DELETE unanswered until its client gives it up, and answers a login as login says.
	unanswered := func(login func(w http.ResponseWriter) bool) *scBMC {
		b := newSCBMC(t)
		b.over = func(w http.ResponseWriter, r *http.Request) bool {
			switch {
			case r.Method == "DELETE":
				<-r.Context().Done()
				return true
			case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/Sessions"):
				return login(w)
			}
			return false
		}
		return b
	}
	t.Run("a logout the service never answers is given up, and the run ends", func(t *testing.T) {
		b := unanswered(func(http.ResponseWriter) bool { return false })
		synctest.Test(t, func(t *testing.T) {
			scPassed(t, scRun(t, "", ses(get("/redfish/v1/Plain", "")), piped(t, b)))
		})
	})
	t.Run("an abandon the service never answers is given up, and the run ends", func(t *testing.T) {
		b := unanswered(func(w http.ResponseWriter) bool {
			w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/9")
			w.WriteHeader(201)
			return true
		})
		synctest.Test(t, func(t *testing.T) {
			scFailed(t, scRun(t, "", ses(get("/redfish/v1/Plain", "")), piped(t, b)), 0, -1, -1, "login")
		})
	})
}
