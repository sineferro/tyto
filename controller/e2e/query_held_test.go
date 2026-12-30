// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
)

const (
	heldLog    = "/redfish/v1/Log"
	heldLogged = heldLog + "/Entries"
	heldEvents = "/redfish/v1/EventService"
	heldSubs   = heldEvents + "/Subscriptions"
	heldStream = heldEvents + "/SSE"
	heldLinks  = "/redfish/v1/Links" // links the account collection
	staleLinks = "/redfish/v1/Stale" // links an account that the capture holds and the controller does not
)

// expandReader is a reader whose capture holds answers to an $expand.
type expandReader struct {
	reader
	expands []controller.QueryAnswer
}

func (r expandReader) Expands() []controller.QueryAnswer { return r.expands }

// heldRig is a controller that answers queries by q and holds members of its own in each collection that it can: accounts,
// two sessions, a Task, log entries and a subscription. Its capture holds another account, and an answer to an expand of each
// collection.
func heldRig(t *testing.T, q profile.Queries) *wrig {
	t.Helper()
	tree := acctTree(acctMap, acctRoles, policyA)
	tree[updateService] = writeTree()[updateService]
	coll := func(path, typ, members string) {
		tree[path] = allowing("GET", `{"@odata.id":"`+path+`","@odata.type":"#`+typ+`Collection.`+typ+`Collection","Members":[`+
			members+`],"Members@odata.count":0}`)
	}
	coll(acctsPath, "ManagerAccount", ref(acctsPath+"/DEAD"))
	tree[acctsPath+"/DEAD"] = allowing("GET", `{"@odata.id":"`+acctsPath+`/DEAD"}`)
	coll(sessionsPath, "Session", ref(sessionsPath+"/DEAD"))
	coll(heldLogged, "LogEntry", "")
	coll(heldSubs, "EventDestination", "")
	subs := tree[heldSubs]
	subs.Header = append(subs.Header, hdr("Date", "one", "date", "another")...)
	tree[heldSubs] = subs
	coll(tasks, "Task", ref(tasks+"/DEAD"))
	tree[heldLog] = allowing("GET", `{"@odata.id":"`+heldLog+`","Entries":`+ref(heldLogged)+`}`)
	tree["/redfish/v1/TaskService"] = allowing("GET", `{"@odata.id":"/redfish/v1/TaskService","Tasks":`+ref(tasks)+`}`)
	tree[heldEvents] = allowing("GET", `{"@odata.id":"`+heldEvents+`","Subscriptions":`+ref(heldSubs)+`}`)

	const typ = `"@odata.type":"#LinkService.v1_0_0.LinkService"`
	service := `{"@odata.id":"` + heldLinks + `",` + typ + `,"Accounts":` + ref(acctsPath) + `}`
	tree[heldLinks] = allowing("GET", service)
	tree[staleLinks] = allowing("GET", `{"@odata.id":"`+staleLinks+`",`+typ+`,"Members":[`+ref(acctsPath+"/DEAD")+`]}`)

	rd := expandReader{reader: reader{bodies: map[string]string{}, asked: map[string]string{}}}
	for p, res := range tree {
		rd.bodies[p] = string(res.Body)
		if p != staleLinks {
			rd.asked[p+"?"+qLevels1] = `{"captured":"DEAD"}`
		}
	}
	whole := inlining(service, acctsPath, inlining(rd.bodies[acctsPath], acctsPath+"/DEAD", rd.bodies[acctsPath+"/DEAD"]))
	rd.expands = []controller.QueryAnswer{{Path: heldLinks, Query: qLevels2, Answer: ok200(whole)}}
	f := families[0]
	w := withReset(writesWith(f.forms, nil))
	u := updated()
	w.Update = &u
	w.Logs = []controller.EventLog{{Name: "log", Service: heldLog, Entries: heldLogged, Model: platform.LogModel{Capacity: 8,
		Full: "wrap", Entries: map[string]platform.LogEntry{"note": {EntryType: "Oem", Severity: "OK", Message: "noted"}}}}}
	w.Events = &controller.Events{Subscriptions: heldSubs, Stream: heldStream, Interval: time.Second,
		EventService: platform.EventService{Subscriptions: 2, Streams: 1, Timeout: time.Second}}
	r := writeRigWith(t, f, wrapped, tree, controller.WithWrites(w),
		controller.WithSessions(sessionsFrom([]byte("held"), configured, f.rules)),
		controller.WithQueries(controller.Reads{From: rd, Queries: q, Bounds: qbound, Bounded: func() {}}))
	r.login(admin)
	r.login(viewer)
	taskOf(t, r.push(pushURI, imgGood))
	for range 2 {
		if err := r.sim.AppendLog("log", "note"); err != nil {
			t.Fatal(err)
		}
	}
	wantStatus(t, r.do("POST", heldSubs, `{"Destination":"https://sink.invalid/","Protocol":"Redfish"}`, basicFor(admin)), 201,
		"a subscription")
	return r
}

// heldCollections are the collections whose members a controller holds itself, by the resource that links each.
var heldCollections = map[string]string{acctsPath: accountService, sessionsPath: "/redfish/v1/SessionService",
	tasks: "/redfish/v1/TaskService", heldLogged: heldLog, heldSubs: heldEvents}

// asViewer is what an account that may write nothing reads at path with query.
func (w *wrig) asViewer(path, query string) qans {
	return flat(getQuery(w.sim, path, query, basicFor(viewer)))
}

// whole is the collection at path as listed, with each of its members as a GET of it reads, and how many it has.
func (w *wrig) whole(path string) (string, int) {
	w.t.Helper()
	var links struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	list := w.asViewer(path, "")
	if err := json.Unmarshal([]byte(list.body), &links); err != nil {
		w.t.Fatal(err)
	}
	out := list.body
	for _, m := range links.Members {
		one := w.asViewer(m.ID, "")
		if one.status != 200 {
			w.t.Fatalf("GET %s = %d %s", m.ID, one.status, one.body)
		}
		out = inlining(out, m.ID, one.body)
	}
	return out, len(links.Members)
}

func TestQueriesOfHeldCollections(t *testing.T) {
	for path, parent := range heldCollections {
		t.Run(path, func(t *testing.T) {
			r := heldRig(t, qServed(2))
			whole, n := r.whole(path)
			if n == 0 || strings.Contains(whole, "DEAD") {
				t.Fatalf("%d members, %s; want those the controller holds and none captured", n, whole)
			}
			list := r.asViewer(path, "").body
			answered(t, r.asViewer(path, qLevels1), whole)
			answered(t, r.asViewer(path, "$expand=*"), whole)
			if got := r.asViewer(parent, qLevels2); got.status != 200 || !strings.Contains(got.body, whole) {
				t.Errorf("%s expanded two levels = %d %s, want it to hold %s", parent, got.status, got.body, whole)
			}
			refusedWith(t, r.asViewer(path, "$expand=.($levels=3)"), qServed(2).Expand[""].V.Refusal)
			refusedWith(t, r.asViewer(path, "$bogus=1"), qServed(2).Unknown.V)
			_, first, _ := strings.Cut(list, `"Members":[{"@odata.id":"`)
			first, _, _ = strings.Cut(first, `"`)
			got := r.asViewer(path, "$top=1&"+qLevels1)
			if one := r.asViewer(first, "").body; !strings.Contains(got.body, `"Members":[`+one+`]`) {
				t.Errorf("the first member expanded = %d %s, want %s alone", got.status, got.body, one)
			}
			if got := r.asViewer(first, "$select=Id"); got.status != 200 || strings.Contains(got.body, `"Name"`) ||
				!strings.Contains(got.body, `"Id"`) {
				t.Errorf("a member with its Id selected = %d %s", got.status, got.body)
			}
			if got := r.asViewer(path+"/none", "$bogus=1"); got.status != 404 {
				t.Errorf("no member, with a query = %d %s, want 404", got.status, got.body)
			}
			if got, want := valueOf(getQuery(r.sim, path, "$bogus=1", basicFor(viewer)), "Date"),
				valueOf(getQuery(r.sim, path, "", basicFor(viewer)), "Date"); got != want {
				t.Errorf("a refused query is dated %q, a plain answer %q", got, want)
			}
			if got := flat(getQuery(r.sim, path, qLevels1)); got.status != 401 {
				t.Errorf("an expand without credentials = %d %s, want 401", got.status, got.body)
			}
		})
	}
}

// A collection whose capture has two dates is answered with one, whether it is as captured, the controller's own or queried.
func TestHeldCollectionHasOneDate(t *testing.T) {
	r := heldRig(t, qServed(2))
	dates := func(when, query string) {
		t.Helper()
		got := wire.Values(getQuery(r.sim, heldSubs, query, basicFor(viewer)).Header, "Date")
		if want := r.sim.Clock().UTC().Format(http.TimeFormat); len(got) != 1 || got[0] != want {
			t.Errorf("%s, GET ?%s is dated %q, want %q alone", when, query, got, want)
		}
	}
	dates("holding one", "")
	dates("holding one", "$top=1")
	wantStatus(t, r.do("DELETE", heldSubs+"/1", "", basicFor(admin)), 200, "its DELETE")
	dates("as captured", "")
}

// The only member of a collection that a controller holds itself is answered as a GET of it is.
func TestOnlyOfHeldCollections(t *testing.T) {
	r := heldRig(t, qServed(2))
	answered(t, r.asViewer(heldSubs, "only"), r.asViewer(heldSubs+"/1", "").body)
	answered(t, r.asViewer(tasks, "only"), r.asViewer(tasks+"/1", "").body)
	answered(t, r.asViewer(staleLinks, "only"), r.asViewer(staleLinks, "").body)
}

// A family that expands only what its captured expands bear out is held to them as captured, and answers with the members
// that the controller holds; a link to one that is gone is refused.
func TestCheckedExpandOfHeldCollections(t *testing.T) {
	q := qServed(2)
	ex := q.Expand[""]
	ex.V.Checked = true
	q.Expand[""] = ex
	r := heldRig(t, q)
	whole, _ := r.whole(acctsPath)
	answered(t, r.asViewer(heldLinks, qLevels2), inlining(r.asViewer(heldLinks, "").body, acctsPath, whole))
	refusedWith(t, r.asViewer(staleLinks, qLevels1), ex.V.Refusal)
}

// A stream takes a query as it did: what it sends is no resource to make anything of.
func TestQueryOfAStream(t *testing.T) {
	r := heldRig(t, qServed(2))
	a := getQuery(r.sim, heldStream, "$bogus=1", basicFor(viewer))
	if a.Status != 200 || a.Feed == nil {
		t.Fatalf("the stream with a query = %d %s, want a stream", a.Status, a.Body)
	}
	a.Done()
}

// A family that pages a collection pages it whoever holds the members, and leaves one that it does not name alone.
func TestPagedHeldCollections(t *testing.T) {
	r := heldRig(t, qPaged(qServed(2), "ManagerAccountCollection", 3))
	page := r.asViewer(acctsPath, "")
	if strings.Count(page.body, acctsPath+"/") != 3 || !strings.Contains(page.body, `"`+acctsPath+`?$skip=3"`) ||
		!strings.Contains(page.body, `"Members@odata.count":7`) {
		t.Errorf("the first page = %s, want three of seven accounts and a link to the next", page.body)
	}
	if got := getQuery(r.sim, acctsPath, "", basicFor(viewer), hdr("If-None-Match", capturedTag)[0]); got.Status != 200 {
		t.Errorf("the page, asked by the tag captured = %d, want 200", got.Status)
	}
	if last := r.asViewer(acctsPath, "$skip=6"); strings.Count(last.body, acctsPath+"/") != 1 ||
		strings.Contains(last.body, "nextLink") {
		t.Errorf("the last page = %s, want the seventh account and no link", last.body)
	}
	if got := r.asViewer(sessionsPath, ""); strings.Count(got.body, sessionsPath+"/") != 2 {
		t.Errorf("the sessions = %s, want both", got.body)
	}
}

// A level that reads no query refuses those of what the controller holds as any other's, and never answers one with what was
// captured of it.
func TestUnreadQueriesOfHeldCollections(t *testing.T) {
	q := qServed(2)
	q.All = manually(qrefusal(503, "QueryNotSupported"))
	r := heldRig(t, q)
	for path := range heldCollections {
		refusedWith(t, r.asViewer(path, qLevels1), q.All.V)
		if got := flat(getQuery(r.sim, path, qLevels1)); got.status != 401 {
			t.Errorf("GET %s with a query and no credentials = %d %s, want 401", path, got.status, got.body)
		}
		if got := r.asViewer(path, ""); got.status != 200 {
			t.Errorf("GET %s = %d %s, want 200", path, got.status, got.body)
		}
	}
}
