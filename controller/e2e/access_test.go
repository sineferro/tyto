// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
)

const relayedPath = "/redfish/v1/Chassis/RELAY_0"

var (
	methods   = []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE"}
	openPaths = []string{"/redfish", "/redfish/v1", "/redfish/v1/", "/redfish/v1/$metadata", "/redfish/v1/odata"}
)

// refusedCredentials are credentials that name nobody, alone or because they come with others.
func refusedCredentials(tok, other string) map[string][]wire.Header {
	return map[string][]wire.Header{
		"no credentials":           nil,
		"an invalid token":         {bearing(tok + "0")},
		"wrong Basic":              {basicRaw(admin.UserName + ":nope")},
		"another scheme":           {wireAuth("Bearer " + tok)},
		"two good tokens":          {bearing(tok), bearing(other)},
		"the same token twice":     {bearing(tok), bearing(tok)},
		"a good token and Basic":   {bearing(tok), basicFor(admin)},
		"two good Basic headers":   {basicFor(admin), basicFor(admin2)},
		"good Basic and a bad one": {basicFor(admin), basicRaw(admin.UserName + ":nope")},
	}
}

func TestEveryMethodNeedsCredentials(t *testing.T) {
	t.Run("without credentials that name one account, every method on a guarded path gets the unauthorised form",
		func(t *testing.T) {
			for name, rules := range map[string]sessionRules{"A": rulesA, "B": rulesB} {
				r, spy := spied(t, rules, "seed-methods", relayedPath)
				tok, loc := r.login(admin)
				other, _ := r.login(admin2)
				guarded := []string{systemsPath, "/redfish/v1/SessionService", loc, sessionsPath + "/no-such-session",
					"/redfish/v1/NoSuchThing", relayedPath, "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"}
				for what, h := range refusedCredentials(tok, other) {
					for _, m := range methods {
						paths := guarded
						if m != "POST" {
							paths = append(append([]string{sessionsPath, sessionsPath + "/"}, paths...), "")
						}
						if m != "GET" && m != "HEAD" {
							paths = append(paths, openPaths...)
						}
						for _, p := range paths {
							r.wantForm(name+": "+m+" "+p+" with "+what, r.do(m, p, `{"x":1}`, h...), rules.Unauthorized)
						}
					}
				}
				if seen := spy.Seen(); len(seen) != 0 {
					t.Errorf("%s: %d refused requests reached the relay, want none", name, len(seen))
				}
				r.wantReads(name+": the session after every refusal", tok)
				if got := r.do("GET", relayedPath, "", bearing(tok)); got.Status != 200 || len(spy.Seen()) != 1 {
					t.Errorf("%s: a relayed GET with a good token = %d after %d relayed, want 200 relayed once", name,
						got.Status, len(spy.Seen()))
				}
			}
		})
	t.Run("a relay that is shut answers its not-ready error only past the session table", func(t *testing.T) {
		spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
			return controller.Answer{Status: 200}
		}), shut: true}
		r := riggedWith(t, rulesA, treeWith(420), "seed-shut", relaying(func(p string) bool {
			return p == relayedPath
		}, spy))
		tok, _ := r.login(admin)
		other, _ := r.login(admin2)
		for what, h := range refusedCredentials(tok, other) {
			r.wantForm("GET of a shut relay's path with "+what, r.do("GET", relayedPath, "", h...), rulesA.Unauthorized)
		}
		if got := r.do("GET", relayedPath, "", bearing(tok)); got.Status != 503 || len(spy.Seen()) != 0 {
			t.Errorf("GET of a shut relay's path with a good token = %d after %d relayed, want 503 relayed never",
				got.Status, len(spy.Seen()))
		}
	})
	t.Run("a session create takes no notice of the credentials beside it", func(t *testing.T) {
		rules := rulesA
		rules.Cap = 100
		r := rigged(t, rules, treeWith(420), "seed-create-creds")
		tok, _ := r.login(admin)
		other, _ := r.login(admin2)
		for what, h := range refusedCredentials(tok, other) {
			for _, p := range []string{sessionsPath, sessionsPath + "/"} {
				wantStatus(t, r.do("POST", p, loginBody(viewer), h...), 201, "POST %s with a good login and %s", p, what)
				r.wantForm("POST "+p+" with a wrong login and "+what, r.do("POST", p, `{"UserName":"x","Password":"y"}`,
					h...), rules.LoginRefused)
			}
		}
	})
	t.Run("good credentials reach every method", func(t *testing.T) {
		r, _ := spied(t, rulesB, "seed-methods-good", relayedPath)
		tok, _ := r.login(admin)
		for _, h := range []wire.Header{bearing(tok), basicFor(admin)} {
			for _, m := range methods {
				if got := r.do(m, systemsPath, `{"x":1}`, h); isForm(got, rulesB.Unauthorized) {
					t.Errorf("%s with %s got the unauthorised form", m, h.Name)
				}
			}
		}
	})
}

func TestOpenQuery(t *testing.T) {
	r, spy := spied(t, rulesA, "seed-open-query", openPaths...)
	tok, _ := r.login(admin)
	other, _ := r.login(admin2)
	const q = "$expand=*($levels=2)&only"
	readBy := func(method string, h []wire.Header) controllertest.Seen {
		t.Helper()
		before := len(spy.Seen())
		got := r.sim.Do(t.Context(), &controller.Request{Method: method, Path: "/redfish/v1", RawQuery: q, Header: h})
		seen := spy.Seen()
		if got.Status != 200 || len(seen) != before+1 {
			t.Fatalf("%s /redfish/v1?%s = %d with %d relayed, want 200 relayed once", method, q, got.Status, len(seen)-before)
		}
		return seen[len(seen)-1]
	}
	read := func(h []wire.Header) controllertest.Seen { t.Helper(); return readBy("GET", h) }
	t.Run("an open path read without good credentials reaches the answerer with no query", func(t *testing.T) {
		for what, h := range refusedCredentials(tok, other) {
			for _, method := range []string{"GET", "HEAD"} {
				if s := readBy(method, h); s.RawQuery != "" || s.Path != "/redfish/v1" {
					t.Errorf("%s with %s: the answerer saw %s?%s, want the path alone", method, what, s.Path, s.RawQuery)
				}
			}
		}
	})
	t.Run("with good credentials the query reaches the answerer whole", func(t *testing.T) {
		for what, h := range map[string][]wire.Header{"a token": {bearing(tok)}, "Basic": {basicFor(viewer)}} {
			if s := read(h); s.RawQuery != q {
				t.Errorf("with %s the answerer saw the query %q, want %q", what, s.RawQuery, q)
			}
		}
	})
	t.Run("a token used on an open path is refreshed", func(t *testing.T) {
		r.clk.Advance(419 * time.Second)
		read([]wire.Header{bearing(tok)})
		r.clk.Advance(419 * time.Second)
		r.wantReads("a session last used on an open path 419 s ago", tok)
		r.wantForm("a session idle 838 s", r.do("GET", systemsPath, "", bearing(other)), rulesA.Unauthorized)
	})
}

func TestLogShowsAnsweredRequests(t *testing.T) {
	var r *rig
	var during []controller.LogEntry
	spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
		during = r.sim.Log()
		return controller.Answer{Status: 200}
	})}
	r = riggedWith(t, rulesB, treeWith(420), "seed-done", relaying(func(p string) bool {
		return p == relayedPath
	}, spy))
	tok, _ := r.login(admin)
	r.do("GET", relayedPath, "", bearing(tok))
	if len(during) != 1 || during[0].Method != "POST" {
		t.Errorf("mid-request the log held %+v, want only the create answered before it", during)
	}
	if after := r.sim.Log(); len(after) != 2 || after[1].Path != relayedPath || after[1].Status != 200 {
		t.Errorf("once answered the log holds %+v, want the relayed read last", after)
	}
}
