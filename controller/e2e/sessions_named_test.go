// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
)

const namedSessions = "/redfish/v1/Sessions"

// namedTree is a capture whose root names namedSessions as its session collection, typed as one where typed is set,
// listing the crawler's dead session and a captured next page, with captured answers to queries of it.
func namedTree(typed bool) (captured, reader) {
	typ := ""
	if typed {
		typ = `"@odata.type":"#SessionCollection.SessionCollection",`
	}
	bodies := map[string]string{
		"/redfish/v1": `{"@odata.id":"/redfish/v1","Links":{"Sessions":{"@odata.id":"` + namedSessions + `"}}}`,
		namedSessions: `{` + typ + `"@odata.id":"` + namedSessions + `","Members":[{"@odata.id":"` + namedSessions +
			`/DEADSESSION1"}],"Members@odata.count":2,"Members@odata.nextLink":"` + namedSessions + `?$skip=1"}`,
		namedSessions + "/DEADSESSION1": `{"@odata.id":"` + namedSessions + `/DEADSESSION1","Id":"DEADSESSION1"}`,
		"/redfish/v1/SessionService": `{"@odata.id":"/redfish/v1/SessionService","SessionTimeout":420,` +
			`"Sessions":{"@odata.id":"` + namedSessions + `"}}`,
	}
	page := `{"@odata.id":"` + namedSessions + `","Members":[{"@odata.id":"` + namedSessions + `/DEADSESSION2"}]}`
	r := reader{bodies: bodies, asked: map[string]string{namedSessions + "?$skip=1": page,
		namedSessions + "?$expand=.": strings.Replace(page, "DEADSESSION2", "DEADSESSION3", 1),
		namedSessions + "?$top=5":    strings.Replace(page, "DEADSESSION2", "DEADSESSION4", 1)}}
	tree := captured{}
	for p, b := range bodies {
		tree[p] = ok200(b)
	}
	return tree, r
}

// login logs a in at the collection path, failing unless a session is made there.
func loginAt(t *testing.T, sim *controller.Sim, path string, a controller.Account) (token, location string) {
	t.Helper()
	got := sim.Do(context.Background(), &controller.Request{Method: "POST", Path: path, Body: []byte(loginBody(a))})
	token, location = valueOf(got, "X-Auth-Token"), valueOf(got, "Location")
	if got.Status != 201 || token == "" || !strings.HasPrefix(location, path+"/") {
		t.Fatalf("POST %s = %d %v, want 201 with a token and a member of it", path, got.Status, got.Header)
	}
	return token, location
}

func getQuery(sim *controller.Sim, path, query string, h ...wire.Header) controller.Answer {
	return sim.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: query, Header: h})
}

func TestNamedSessionCollection(t *testing.T) {
	t.Run("the collection the root names is the session table's, to log in at and to list, with any query", func(t *testing.T) {
		tree, r := namedTree(true)
		rg := riggedWith(t, rulesA, tree, "named", reads(r))
		token, location := loginAt(t, rg.sim, namedSessions, admin)
		for _, q := range []string{"", "$skip=1", "$expand=.", "$top=5"} {
			got := getQuery(rg.sim, namedSessions, q, bearing(token))
			if got.Status != 200 || strings.Contains(string(got.Body), "DEADSESSION") ||
				!strings.Contains(string(got.Body), `"`+location+`"`) || strings.Contains(string(got.Body), "nextLink") {
				t.Errorf("GET %s?%s = %d %s, want the live listing alone", namedSessions, q, got.Status, got.Body)
			}
		}
		if got := getQuery(rg.sim, namedSessions+"/DEADSESSION1", "", bearing(token)); got.Status != 404 {
			t.Errorf("GET the captured dead session = %d %s, want not found", got.Status, got.Body)
		}
		if got := getQuery(rg.sim, location, "", bearing(token)); got.Status != 200 ||
			!strings.Contains(string(got.Body), `"`+location+`"`) {
			t.Errorf("GET %s = %d %s, want the live session named there", location, got.Status, got.Body)
		}
		// The standard path stays the table's too, its sessions named in the collection the root names.
		got := rg.do("POST", sessionsPath, loginBody(admin2))
		if got.Status != 201 || !strings.HasPrefix(valueOf(got, "Location"), namedSessions+"/") {
			t.Errorf("POST %s = %d %v, want a session of %s", sessionsPath, got.Status, got.Header, namedSessions)
		}
	})
	t.Run("a collection the root names but that is no session collection is served as captured", func(t *testing.T) {
		tree, r := namedTree(false)
		rg := riggedWith(t, rulesA, tree, "untyped", reads(r))
		got := rg.do("POST", namedSessions, loginBody(admin))
		if got.Status == 201 || valueOf(got, "X-Auth-Token") != "" {
			t.Errorf("POST an untyped collection = %d %v, want no login", got.Status, got.Header)
		}
		token, _ := rg.login(admin)
		got = getQuery(rg.sim, namedSessions, "$skip=1", bearing(token))
		if !strings.Contains(string(got.Body), "DEADSESSION2") {
			t.Errorf("GET its captured page = %d %s, want it as captured", got.Status, got.Body)
		}
	})
}

func TestSessionsExpanded(t *testing.T) {
	t.Run("an expand inlines the live listing and live sessions, never the captured ones", func(t *testing.T) {
		tree, r := namedTree(true)
		rg := riggedWith(t, rulesA, tree, "expand", reads(r))
		token, location := loginAt(t, rg.sim, namedSessions, admin)
		got := getQuery(rg.sim, "/redfish/v1/SessionService", "$expand=.($levels=2)", bearing(token))
		if got.Status != 200 {
			t.Fatalf("expand = %d %s", got.Status, got.Body)
		}
		body := string(got.Body)
		for _, p := range got.Parts {
			body += string(p)
		}
		if strings.Contains(body, "DEADSESSION") || !strings.Contains(body, `"Id":"`+location[len(namedSessions)+1:]+`"`) {
			t.Errorf("expand = %s, want the live session inlined and no captured one", body)
		}
	})
	t.Run("an expand that reaches no session collection inlines what was captured", func(t *testing.T) {
		tree, r := namedTree(true)
		r.bodies["/redfish/v1/SessionService"] = `{"@odata.id":"/redfish/v1/SessionService","Other":{"@odata.id":"/o"}}`
		r.bodies["/o"] = `{"Captured":"DEADSESSION9"}`
		tree["/redfish/v1/SessionService"] = ok200(r.bodies["/redfish/v1/SessionService"])
		rg := riggedWith(t, rulesA, tree, "expand", reads(r))
		token, _ := loginAt(t, rg.sim, namedSessions, admin)
		got := getQuery(rg.sim, "/redfish/v1/SessionService", "$expand=.", bearing(token))
		body := string(got.Body)
		for _, p := range got.Parts {
			body += string(p)
		}
		if !strings.Contains(body, "DEADSESSION9") {
			t.Errorf("expand = %d %s, want the captured resource inlined", got.Status, body)
		}
	})
}

func TestSessionListingUnlinked(t *testing.T) {
	tree := treeWith(420)
	tree[sessionsPath] = ok200(`{"@odata.id":"` + sessionsPath + `","Members":[],"Members@odata.count":0,` +
		`"Members@odata.nextLink":"` + sessionsPath + `?$skip=1","Name":"kept"}`)
	rg := rigged(t, rulesA, tree, "unlinked")
	token, _ := rg.login(admin)
	got := rg.do("GET", sessionsPath, "", bearing(token))
	if strings.Contains(string(got.Body), "nextLink") || !strings.Contains(string(got.Body), `"Name":"kept"`) {
		t.Errorf("listing = %s, want the captured members but its next page", got.Body)
	}
}
