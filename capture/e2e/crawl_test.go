// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// seedPaths are the common seeds after the service root, in the order a run fetches them.
var seedPaths = []string{"/redfish", "/redfish/v1/$metadata", "/redfish/v1/odata", "/redfish/v1/Registries",
	"/redfish/v1/JsonSchemas"}

// serveTree is a BMC with a session service and no tree, answering the rules given.
func serveTree(t *testing.T, rules ...stubbmc.Rule) *bmc {
	t.Helper()
	return serveBare(t, addRules(rules...))
}

// at answers GET path with a JSON body.
func at(path, body string) stubbmc.Rule { return jsonAnswer("GET", path, 0, body) }

// atQuery answers GET path?query with a JSON body.
func atQuery(path, query, body string) stubbmc.Rule {
	r := at(path, body)
	r.Match.Query = query
	return r
}

func quoted(s string) string {
	b, _ := json.Marshal(s) // a string always encodes
	return string(b)
}

// odata is an object holding only an @odata.id.
func odata(id string) string { return `{"@odata.id":` + quoted(id) + `}` }

// listing is a collection body: its own id and a member for each id, in order.
func listing(id string, members ...string) string {
	return `{"@odata.id":` + quoted(id) + `,"Members":[` + strings.Join(odatas(members), ",") + `]}`
}

// rootLinking is a service root body linking each id under a member named by its place.
func rootLinking(ids ...string) string {
	body := `{"@odata.id":"/redfish/v1/"`
	for i, id := range ids {
		body += fmt.Sprintf(`,"L%d":%s`, i, odata(id))
	}
	return body + "}"
}

// sessionRun is the requests of a session run against a tree with no Systems collection: the root, the
// login, the start snapshot, the Systems collection, the common seeds, then crawled, then the end
// snapshot and the logout.
func sessionRun(crawled ...string) []stubbmc.Req {
	reqs := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems")}
	for _, p := range append(slices.Clone(seedPaths), crawled...) {
		reqs = append(reqs, get(p))
	}
	return append(reqs, get(coll), remove(session1))
}

// crawlOf is a whole run, which must end clean, against a tree of the rules given, and its directory.
func crawlOf(t *testing.T, rules ...stubbmc.Rule) (*bmc, *capdir.Dir) {
	t.Helper()
	b := serveTree(t, rules...)
	r, _ := newRun(t, b)
	clean(t, complete(t, r))
	return b, readOut(t, r.Out)
}

// hasLinks holds when links.jsonl holds each of want.
func hasLinks(t *testing.T, d *capdir.Dir, want ...capdir.Link) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(d.Links, w) {
			t.Errorf("links.jsonl has no %+v", w)
		}
	}
}

// linkFrom is a link of a body as links.jsonl records it, its key normalised from raw.
func linkFrom(from, pointer, raw string, action capdir.Action, rule capdir.Rule) capdir.Link {
	return capdir.Link{From: from, Pointer: pointer, Raw: raw, Key: redfish.ParseRef(raw).Key, Action: action, Rule: rule}
}

// linksAre holds when links.jsonl holds want, in order.
func linksAre(t *testing.T, d *capdir.Dir, want ...capdir.Link) {
	t.Helper()
	if !reflect.DeepEqual(d.Links, want) {
		t.Errorf("links.jsonl holds\n%s\nwant\n%s", asJSON(t, d.Links), asJSON(t, want))
	}
}

func TestNeverFetched(t *testing.T) {
	t.Run("T-CAP-003", func(t *testing.T) {
		const (
			us    = "/redfish/v1/UpdateService"
			mgr   = "/redfish/v1/Managers/1"
			entry = mgr + "/LogServices/Dump/Entries/1"
			info  = us + "/SimpleUpdateActionInfo"
			image = mgr + "/VirtualMedia/CD/image.iso"
		)
		b, d := crawlOf(t,
			at("/redfish/v1/", rootLinking(us, mgr, image)),
			at(us, `{"@odata.id":"`+us+`","Push":`+odata(us+"/update")+`,"HttpPushUri":"`+us+`/update",`+
				`"MultipartHttpPushUri":"`+us+
				`/upload","Oem":{"HttpPushUri":"/FWUpdate"},"Actions":{"#UpdateService.SimpleUpdate":`+
				`{"target":"`+us+`/Actions/UpdateService.SimpleUpdate","@Redfish.ActionInfo":"`+info+`"},`+
				`"#Oem.Do":{"target":"`+us+`/Oem/Do"}}}`),
			at(info, odata(info)),
			at(mgr, `{"@odata.id":"`+mgr+`","VirtualMedia":{"Image":"`+image+`"},`+
				`"SerialConsole":{"ConsoleURI":"`+mgr+`/console"},"GraphicalConsole":{"ConnectUrl":"`+mgr+`/kvm"},`+
				`"Dump":{"@odata.id":"`+entry+`"},"Again":`+odata(us+"/Oem/Do")+`}`),
			at(entry, `{"@odata.id":"`+entry+`","AdditionalDataURI":"`+entry+`/attachment","Copy":`+odata(image)+`}`),
			at(image, "{}"), at(us+"/update", "{}"), at(us+"/Oem/Do", "{}"))
		onlyRequests(t, b, sessionRun(us, mgr, us+"/update", info, entry)...)
		hasLinks(t, d,
			linkFrom(us, "/HttpPushUri", us+"/update", "skipped", "upload"),
			linkFrom(us, "/MultipartHttpPushUri", us+"/upload", "skipped", "upload"),
			linkFrom(us, "/Oem/HttpPushUri", "/FWUpdate", "skipped", "upload"),
			linkFrom(us, "/Actions/#UpdateService.SimpleUpdate/target", us+"/Actions/UpdateService.SimpleUpdate", "skipped",
				"action"),
			linkFrom(us, "/Actions/#UpdateService.SimpleUpdate/@Redfish.ActionInfo", info, "fetched", ""),
			linkFrom(mgr, "/VirtualMedia/Image", mgr+"/VirtualMedia/CD/image.iso", "skipped", "image"),
			linkFrom(mgr, "/SerialConsole/ConsoleURI", mgr+"/console", "skipped", "uri"),
			linkFrom(mgr, "/GraphicalConsole/ConnectUrl", mgr+"/kvm", "skipped", "uri"),
			linkFrom(entry, "/AdditionalDataURI", entry+"/attachment", "skipped", "attachment"),
			linkFrom(us, "/Push/@odata.id", us+"/update", "fetched", ""),
			linkFrom("/redfish/v1/", "/L2/@odata.id", image, "skipped", "image"),
			linkFrom(entry, "/Copy/@odata.id", image, "skipped", "image"),
			linkFrom(us, "/Actions/#Oem.Do/target", us+"/Oem/Do", "skipped", "action"),
			linkFrom(mgr, "/Again/@odata.id", us+"/Oem/Do", "skipped", "action"))
	})

	t.Run("a seed is requested though tainted, and only the tainting link is skipped", func(t *testing.T) {
		const odata = "/redfish/v1/odata"
		b, d := crawlOf(t, at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","L0":{"@odata.id":"`+odata+`"},"Image":"`+odata+
			`","L1":{"@odata.id":"`+odata+`/"}}`), at(odata, "{}"))
		onlyRequests(t, b, sessionRun()...)
		linksAre(t, d,
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", odata, "fetched", ""),
			linkFrom("/redfish/v1/", "/Image", odata, "skipped", "image"),
			linkFrom("/redfish/v1/", "/L1/@odata.id", odata+"/", "alias", ""))
	})

	t.Run("a late taint leaves the key's fragment, alias and capped links; the first rule wins", func(t *testing.T) {
		const (
			sel = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
			a   = "/redfish/v1/A"
			k   = "/redfish/v1/K"
		)
		b := serveTree(t,
			at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","L0":`+odata(sel)+`,"L1":`+odata(a)+`,"L2":`+odata(k+"/")+
				`,"L3":`+odata(k)+`,"L4":`+odata(k+"#/x")+`,"Console":{"ConsoleURI":"`+k+`"}}`),
			at(sel, listing(sel, sel+"/1", sel+"/2")),
			at(a, `{"Image":"`+k+`","HttpPushUri":"`+k+`","Oem":{"Image":"`+sel+`/2"},"Again":`+odata(k)+`}`),
			at(sel+"/1", "{}"), at(k+"/", "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogEntries = 1
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, a, sel+"/1")...)
		d := readOut(t, r.Out)
		linksAre(t, d,
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", sel, "fetched", ""),
			linkFrom("/redfish/v1/", "/L1/@odata.id", a, "fetched", ""),
			linkFrom("/redfish/v1/", "/L2/@odata.id", k+"/", "skipped", "image"),
			linkFrom("/redfish/v1/", "/L3/@odata.id", k, "alias", ""),
			linkFrom("/redfish/v1/", "/L4/@odata.id", k+"#/x", "fragment", ""),
			linkFrom("/redfish/v1/", "/Console/ConsoleURI", k, "skipped", "uri"),
			linkFrom(sel, "/@odata.id", sel, "fetched", ""),
			linkFrom(sel, "/Members/0/@odata.id", sel+"/1", "fetched", ""),
			linkFrom(sel, "/Members/1/@odata.id", sel+"/2", "capped", ""),
			linkFrom(a, "/Image", k, "skipped", "image"),
			linkFrom(a, "/HttpPushUri", k, "skipped", "upload"),
			linkFrom(a, "/Oem/Image", sel+"/2", "skipped", "image"),
			linkFrom(a, "/Again/@odata.id", k, "skipped", "image"))
	})

	t.Run("T-CAP-214", func(t *testing.T) {
		const (
			p  = "/redfish/v1/P"
			q  = "/redfish/v1/Q"
			rr = "/redfish/v1/R"
			k  = "/redfish/v1/K"
		)
		qBody := `{"Actions":{"#K.Do":{"target":"` + k + `"}},"R":` + odata(rr) + `}`
		rBody := `{"A":` + odata(k) + `,"B":` + odata(k+"#/y") + `,"HttpPushUri":"` + k + `"}`
		t.Run("a taint looks forward: only the links that would have fetched the key turn skipped", func(t *testing.T) {
			b, d := crawlOf(t, at("/redfish/v1/", rootLinking(p, q)),
				at(p, `{"A":`+odata(k)+`,"B":`+odata(k+"/")+`,"C":`+odata(k+"#/x")+`,"D":`+odata(k)+`}`),
				at(q, qBody), at(rr, rBody), at(k, "{}"))
			onlyRequests(t, b, sessionRun(p, q, rr)...)
			linksAre(t, d,
				linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
				linkFrom("/redfish/v1/", "/L0/@odata.id", p, "fetched", ""),
				linkFrom("/redfish/v1/", "/L1/@odata.id", q, "fetched", ""),
				linkFrom(p, "/A/@odata.id", k, "skipped", "action"),
				linkFrom(p, "/B/@odata.id", k+"/", "alias", ""),
				linkFrom(p, "/C/@odata.id", k+"#/x", "fragment", ""),
				linkFrom(p, "/D/@odata.id", k, "skipped", "action"),
				linkFrom(q, "/Actions/#K.Do/target", k, "skipped", "action"),
				linkFrom(q, "/R/@odata.id", rr, "fetched", ""),
				linkFrom(rr, "/A/@odata.id", k, "skipped", "action"),
				linkFrom(rr, "/B/@odata.id", k+"#/y", "skipped", "action"),
				linkFrom(rr, "/HttpPushUri", k, "skipped", "upload"))
		})
		t.Run("a fragment that queued the key keeps its outcome", func(t *testing.T) {
			b, d := crawlOf(t, at("/redfish/v1/", rootLinking(p, q)), at(p, `{"C":`+odata(k+"#/x")+`}`), at(q, qBody),
				at(rr, rBody), at(k, "{}"))
			onlyRequests(t, b, sessionRun(p, q, rr)...)
			hasLinks(t, d, linkFrom(p, "/C/@odata.id", k+"#/x", "fragment", ""))
		})
		t.Run("a key requested before the taint is read stays fetched", func(t *testing.T) {
			b, d := crawlOf(t, at("/redfish/v1/", rootLinking(p, k, q)),
				at(p, `{"A":`+odata(k)+`,"B":`+odata(k+"/")+`,"C":`+odata(k+"#/x")+`}`), at(q, qBody), at(rr, rBody),
				at(k, "{}"))
			onlyRequests(t, b, sessionRun(p, k, q, rr)...)
			linksAre(t, d,
				linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
				linkFrom("/redfish/v1/", "/L0/@odata.id", p, "fetched", ""),
				linkFrom("/redfish/v1/", "/L1/@odata.id", k, "fetched", ""),
				linkFrom("/redfish/v1/", "/L2/@odata.id", q, "fetched", ""),
				linkFrom(p, "/A/@odata.id", k, "fetched", ""),
				linkFrom(p, "/B/@odata.id", k+"/", "alias", ""),
				linkFrom(p, "/C/@odata.id", k+"#/x", "fragment", ""),
				linkFrom(q, "/Actions/#K.Do/target", k, "skipped", "action"),
				linkFrom(q, "/R/@odata.id", rr, "fetched", ""),
				linkFrom(rr, "/A/@odata.id", k, "fetched", ""),
				linkFrom(rr, "/B/@odata.id", k+"#/y", "fragment", ""),
				linkFrom(rr, "/HttpPushUri", k, "skipped", "upload"))
		})
	})

	t.Run("each never-fetched key rule but upload and uri taints its key", func(t *testing.T) {
		const a = "/redfish/v1/A"
		keys := map[string]string{"action": "/redfish/v1/KA", "sse": "/redfish/v1/KS", "upload": "/redfish/v1/KU",
			"multipart": "/redfish/v1/KM", "attachment": "/redfish/v1/KT", "image": "/redfish/v1/KI", "uri": "/redfish/v1/KR"}
		body := `{"Actions":{"#A.B":{"target":"` + keys["action"] + `"}},"E":{"ServerSentEventUri":"` + keys["sse"] +
			`"},"HttpPushUri":"` + keys["upload"] + `","MultipartHttpPushUri":"` + keys["multipart"] +
			`","AdditionalDataURI":"` + keys["attachment"] + `","Image":"` + keys["image"] + `","ConsoleURI":"` +
			keys["uri"] + `"}`
		ids := []string{a}
		for _, k := range []string{"action", "sse", "upload", "multipart", "attachment", "image", "uri"} {
			ids = append(ids, keys[k])
		}
		b, d := crawlOf(t, at("/redfish/v1/", rootLinking(ids...)), at(a, body))
		onlyRequests(t, b, sessionRun(a, keys["upload"], keys["multipart"], keys["uri"])...)
		for i, rule := range []capdir.Rule{"action", "sse", "", "", "attachment", "image", ""} {
			action := capdir.ActionSkipped
			if rule == "" {
				action = capdir.ActionFetched
			}
			hasLinks(t, d, linkFrom("/redfish/v1/", fmt.Sprintf("/L%d/@odata.id", i+1), ids[i+1], action, rule))
		}
	})

	t.Run("a link outside by its length taints nothing, though its key is short", func(t *testing.T) {
		const x = "/redfish/v1/X"
		long := x + "#/" + strings.Repeat("f", 2048)
		b, d := crawlOf(t, at("/redfish/v1/", rootLinking(long, x)), at(x, "{}"))
		onlyRequests(t, b, sessionRun(x)...)
		linksAre(t, d,
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", long, "skipped", "outside"),
			linkFrom("/redfish/v1/", "/L1/@odata.id", x, "fetched", ""))
	})

	t.Run("T-CAP-004", func(t *testing.T) {
		const (
			es     = "/redfish/v1/EventService"
			stream = "/redfish/v1/Stream"
			styled = "/redfish/v1/Styled"
			lookal = "/redfish/v1/Lookalike"
			gone   = "/redfish/v1/Gone"
			after  = "/redfish/v1/After"
		)
		events := answer("GET", stream, 0, 200, []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}},
			"data: {}\n\n")
		events.Respond.Repeat = time.Second
		styledEvents := answer("GET", styled, 0, 200,
			[]wire.Header{{Name: "Content-Type", Value: " Text/Event-Stream ; charset=utf-8"}}, "data: {}\n\n")
		styledEvents.Respond.Repeat = time.Second
		goneEvents := answer("GET", gone, 0, 404, []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}},
			"data: {}\n\n")
		goneEvents.Respond.Repeat = time.Second
		b, d := crawlOf(t,
			at("/redfish/v1/", rootLinking(es, stream, styled, lookal, gone, after)),
			at(es, `{"@odata.id":"`+es+`","ServerSentEventUri":"`+es+`/SSE"}`),
			events, styledEvents,
			answer("GET", lookal, 0, 200, []wire.Header{{Name: "Content-Type", Value: "text/event-streamx"},
				{Name: "Content-Length", Value: "10"}}, "data: {}\n\n"),
			goneEvents,
			at(after, odata(after)))
		onlyRequests(t, b, sessionRun(es, stream, styled, lookal, gone, after)...)
		hasLinks(t, d, linkFrom(es, "/ServerSentEventUri", es+"/SSE", "skipped", "sse"))
		l := lineFor(t, d, "GET", stream)
		body, err := d.Body(l)
		if l.Status != 200 || !reflect.DeepEqual(l.RespHeaders, [][2]string{{"Content-Type", "text/event-stream"}}) ||
			err != nil || len(body) != 0 || l.Error != "event stream" {
			t.Errorf("the stream's line %+v, body %q (%v); want 200, its headers, an empty body file, error event stream",
				l, body, err)
		}
		if l := lineFor(t, d, "GET", styled); l.Error != "event stream" || l.Body == nil || l.Body.Len != 0 {
			t.Errorf("the stream typed with case, spaces and a parameter: %+v; want it closed after its head", l)
		}
		if l := lineFor(t, d, "GET", lookal); l.Error != "" || l.Body == nil || l.Body.Len != 10 {
			t.Errorf("the answer typed text/event-streamx: %+v; want its body read whole", l)
		}
		if l := lineFor(t, d, "GET", gone); l.Status != 404 || l.Error != "event stream" || l.Body == nil || l.Body.Len != 0 {
			t.Errorf("the stream answered 404: %+v; want it closed after its head", l)
		}
		for _, next := range []string{styled, lookal, after} {
			if l := lineFor(t, d, "GET", next); l.Reused {
				t.Errorf("%s, after a stream, reused its connection", next)
			}
		}
		if l := lineFor(t, d, "GET", after); l.Status != 200 {
			t.Errorf("the request after the streams: %+v; want the crawl gone on", l)
		}
		i := slices.IndexFunc(b.Log(), func(e stubbmc.Entry) bool { return e.Target == stream })
		if i < 0 {
			t.Fatal("the stub never saw the stream's request")
		}
		conn := b.Log()[i].ConnID
		if err := b.WaitEvents(func(events []stubbmc.ConnEvent) bool {
			return slices.ContainsFunc(events, func(e stubbmc.ConnEvent) bool {
				return e.ConnID == conn && e.Kind == stubbmc.EventClose && e.By == stubbmc.SideClient
			})
		}, wallLimit(t)); err != nil {
			t.Errorf("the run did not close the stream's connection: %v", err)
		}
	})

	t.Run("T-CAP-006", func(t *testing.T) {
		// The run's target is 127.0.0.1:4443, which its dial takes to the stub, so links can name it.
		const target = "127.0.0.1:4443"
		elsewhere := []struct {
			raw    string
			action capdir.Action
			rule   capdir.Rule
		}{
			{"https://other-host.example/redfish/v1/Chassis", "external", ""},
			{"http://" + target + "/redfish/v1/Chassis", "external", ""},
			{"https://" + target + "/redfish/v1/Chassis", "external", ""},
			{"//" + target + "/redfish/v1/Chassis", "external", ""},
			{"/notredfish/x", "skipped", "outside"},
			{"/redfishx/y", "skipped", "outside"},
			{"redfish/v1/Chassis", "skipped", "outside"},
			{"/redfish/v1/Chassis", "fetched", ""},
		}
		var ids []string
		for _, e := range elsewhere {
			ids = append(ids, e.raw)
		}
		b := serveTree(t, at("/redfish/v1/", rootLinking(ids...)))
		r, _ := newRun(t, b)
		r.Target.Host = target
		var mu sync.Mutex
		var dialled []string
		r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialled = append(dialled, addr)
			mu.Unlock()
			if addr != target {
				return nil, fmt.Errorf("dial %s: not the target", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, b.Addr())
		}
		r.Family = []string{"/notredfish/seed"}
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun("/notredfish/seed", "/redfish/v1/Chassis")...)
		mu.Lock()
		defer mu.Unlock()
		if slices.ContainsFunc(dialled, func(a string) bool { return a != target }) {
			t.Errorf("dialled %v, want the target %s alone", dialled, target)
		}
		out := readOut(t, r.Out)
		for i, e := range elsewhere {
			hasLinks(t, out, linkFrom("/redfish/v1/", fmt.Sprintf("/L%d/@odata.id", i), e.raw, e.action, e.rule))
		}
	})

	t.Run("the session rule holds under Basic auth", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(coll+"/7", coll+"/7/Oem")))
		r, _ := newRun(t, b)
		r.Auth.Basic = true
		clean(t, complete(t, r))
		onlyRequests(t, b, get("/redfish/v1/"), get(coll), get("/redfish/v1/Systems"), get("/redfish"),
			get("/redfish/v1/$metadata"), get("/redfish/v1/odata"), get("/redfish/v1/Registries"), get("/redfish/v1/JsonSchemas"),
			get(coll+"/7/Oem"), get(coll))
		hasLinks(t, readOut(t, r.Out), linkFrom("/redfish/v1/", "/L0/@odata.id", coll+"/7", "skipped", "session"))
	})

	const logins = "/redfish/v1/AccountService/Logins"
	for _, tc := range []struct {
		name, named, l0, l1 string
		fetched, never      string
		want                []capdir.Link
	}{
		{"the session rule holds for a collection named with a trailing slash", logins + "/", logins + "/2",
			logins + "/2/Oem", logins + "/2/Oem", logins + "/[0-9]", []capdir.Link{
				linkFrom("/redfish/v1/", "/L0/@odata.id", logins+"/2", "skipped", "session"),
				linkFrom(logins+"/", "/Members/0/@odata.id", logins+"/1", "skipped", "session")}},
		{"the session rule follows the collection the service root names", logins, session1, logins + "/1", session1,
			logins + "/*", []capdir.Link{linkFrom("/redfish/v1/", "/L0/@odata.id", session1, "fetched", ""),
				linkFrom("/redfish/v1/", "/L1/@odata.id", logins+"/1", "skipped", "session"),
				linkFrom(logins, "/Members/1/@odata.id", logins+"/2", "skipped", "session")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := serve(t, func(sc *stubbmc.Script) {
				sc.Auth, sc.Sessions = nil, nil
				sc.Rules = append(sc.Rules,
					jsonAnswer("GET", "/redfish/v1/", 0, `{"@odata.id":"/redfish/v1/","Links":{"Sessions":`+odata(tc.named)+
						`},"L0":`+odata(tc.l0)+`,"L1":`+odata(tc.l1)+`}`),
					loggedIn(tc.named, logins+"/1"),
					jsonAnswer("GET", tc.named, 0, listing(logins, logins+"/1", logins+"/2")),
					answer("DELETE", logins+"/1", 0, 204, nil, ""))
			})
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			if !sent("GET", tc.fetched)(b.Log()) {
				t.Errorf("%s, outside the session collection, was not fetched", tc.fetched)
			}
			if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "GET", Path: tc.never}); err != nil {
				t.Error(err)
			}
			hasLinks(t, readOut(t, r.Out), tc.want...)
		})
	}

	t.Run("the path rules hold for every link key, in every body", func(t *testing.T) {
		const x = "/redfish/v1/X"
		b, d := crawlOf(t,
			at("/redfish/v1/", rootLinking(x)),
			at(x, `{"@odata.id":"`+x+`","Members@odata.nextLink":"`+x+
				`/Actions/Next","Deep":{"@odata.nextLink":"/notredfish/p"},`+
				`"Actions":{"#X.Do":{"@Redfish.ActionInfo":"`+x+`/Actions/Info"}},"Member":`+odata(x+"/Actions/Oem/Y")+
				`,"Up":`+odata(x+"/../Y")+`,"Next":{"@odata.nextLink":"`+x+`/%2e%2e/Z"}}`))
		onlyRequests(t, b, sessionRun(x)...)
		linksAre(t, d,
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", x, "fetched", ""),
			linkFrom(x, "/@odata.id", x, "fetched", ""),
			linkFrom(x, "/Members@odata.nextLink", x+"/Actions/Next", "skipped", "action"),
			linkFrom(x, "/Deep/@odata.nextLink", "/notredfish/p", "skipped", "outside"),
			linkFrom(x, "/Actions/#X.Do/@Redfish.ActionInfo", x+"/Actions/Info", "skipped", "action"),
			linkFrom(x, "/Member/@odata.id", x+"/Actions/Oem/Y", "skipped", "action"),
			linkFrom(x, "/Up/@odata.id", x+"/../Y", "skipped", "outside"),
			linkFrom(x, "/Next/@odata.nextLink", x+"/%2e%2e/Z", "skipped", "outside"))
	})

}

func TestCrawl(t *testing.T) {
	t.Run("T-CAP-041", func(t *testing.T) {
		b := serveMockup(t, nil)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		d := readOut(t, r.Out)
		var want []capdir.Link
		requested := map[string]bool{}
		for _, l := range d.Requests {
			if l.Seq != 1 && l.Phase != "crawl" {
				continue
			}
			requested[redfish.ParseRef(l.URL).Key] = true
			if l.Status < 200 || l.Status > 299 || l.Error != "" || l.Body == nil || !strings.HasSuffix(l.Body.File, ".json") {
				continue
			}
			body, err := d.Body(l)
			if err != nil {
				t.Fatal(err)
			}
			found, err := redfish.Links(body)
			if err != nil {
				continue
			}
			for _, k := range found {
				want = append(want, capdir.Link{From: l.URL, Pointer: k.Pointer, Raw: k.Raw, Key: redfish.ParseRef(k.Raw).Key})
			}
		}
		var got []capdir.Link
		for _, l := range d.Links {
			following := slices.ContainsFunc(d.Links, func(k capdir.Link) bool {
				return k.Key == l.Key && slices.Contains([]capdir.Action{"fetched", "alias", "fragment"}, k.Action)
			})
			switch {
			case slices.Contains([]capdir.Action{"fetched", "alias", "fragment"}, l.Action) && !requested[l.Key]:
				t.Errorf("link %+v: its key was never requested", l)
			case slices.Contains([]capdir.Action{"skipped", "external", "capped"}, l.Action) && requested[l.Key] && !following &&
				!slices.Contains(slices.Concat(seedPaths, []string{"/redfish/v1"}), l.Key):
				t.Errorf("link %+v: its key was requested, and no other link fetched it", l)
			}
			l.Action, l.Rule = "", ""
			got = append(got, l)
		}
		for i := range max(len(got), len(want)) {
			if i >= len(got) || i >= len(want) || got[i] != want[i] {
				var g, w any = "nothing", "nothing"
				if i < len(got) {
					g = got[i]
				}
				if i < len(want) {
					w = want[i]
				}
				t.Fatalf("links.jsonl line %d is %+v, want %+v: each link of each body once, bodies in the order read "+
					"and links in document order", i+1, g, w)
			}
		}
		for _, l := range d.Requests {
			if l.Phase != "crawl" || slices.Contains(seedPaths, l.URL) {
				continue
			}
			key := redfish.ParseRef(l.URL).Key
			if !slices.ContainsFunc(d.Links, func(k capdir.Link) bool {
				return k.Key == key && (k.Action == "fetched" || k.Action == "fragment")
			}) {
				t.Errorf("%s was fetched with no link to it, and is not a seed", l.URL)
			}
		}
	})

	t.Run("T-CAP-042", func(t *testing.T) {
		const chassis = "/redfish/v1/Chassis"
		members := []struct {
			raw    string
			action capdir.Action
		}{
			{chassis + "/A#/Fans/0", "fragment"},
			{chassis + "/A", "fetched"},
			{chassis + "/A#/Fans/1", "fragment"},
			{chassis + "/B/", "fetched"},
			{chassis + "/B", "alias"},
			{chassis + "/B//", "alias"},
			{chassis + "/B/", "fetched"},
			{chassis + "/B#/x", "fragment"},
			{chassis + "/C/#/Fans/0", "fragment"},
		}
		var ids []string
		for _, m := range members {
			ids = append(ids, m.raw)
		}
		b, d := crawlOf(t,
			at("/redfish/v1/", rootLinking(chassis)),
			at(chassis, listing(chassis, ids...)),
			at(chassis+"/A", "{}"), at(chassis+"/B/", `{"Next":`+odata(chassis+"/D")+`}`), at(chassis+"/C/", "{}"),
			at(chassis+"/D", "{}"))
		onlyRequests(t, b, sessionRun(chassis, chassis+"/A", chassis+"/B/", chassis+"/C/", chassis+"/D")...)
		for url, from := range map[string]string{chassis + "/A": chassis, chassis + "/B/": chassis, chassis + "/C/": chassis,
			chassis + "/D": chassis + "/B/"} {
			if got := lineFor(t, d, "GET", url).From; got != from {
				t.Errorf("%s has from %q, want %s, as sent, whose body linked it first", url, got, from)
			}
		}
		want := []capdir.Link{linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", chassis, "fetched", ""),
			linkFrom(chassis, "/@odata.id", chassis, "fetched", "")}
		for i, m := range members {
			want = append(want, linkFrom(chassis, fmt.Sprintf("/Members/%d/@odata.id", i), m.raw, m.action, ""))
		}
		want = append(want, linkFrom(chassis+"/B/", "/Next/@odata.id", chassis+"/D", "fetched", ""))
		linksAre(t, d, want...)
	})

	t.Run("T-CAP-043", func(t *testing.T) {
		const chassis = "/redfish/v1/Chassis"
		page2 := `{"@odata.id":"` + chassis + `","Members":[{"@odata.id":"` + chassis + `/%7Ex"}]}`
		b, d := crawlOf(t,
			at("/redfish/v1/", rootLinking(chassis)),
			atQuery(chassis, "$skip=1", page2),
			at(chassis, `{"@odata.id":"`+chassis+`","Members":[{"@odata.id":"`+chassis+`/A%20B"}],`+
				`"Members@odata.nextLink":"`+chassis+`?$skip=1"}`),
			at(chassis+"/A%20B", "{}"), at(chassis+"/%7Ex", "{}"))
		onlyRequests(t, b, sessionRun(chassis, chassis+"/A%20B", chassis+"?$skip=1", chassis+"/%7Ex")...)
		for url, from := range map[string]string{chassis + "?$skip=1": chassis, chassis + "/A%20B": chassis,
			chassis + "/%7Ex": chassis + "?$skip=1"} {
			if l := lineFor(t, d, "GET", url); l.From != from || l.Status != 200 {
				t.Errorf("%s: from %q, status %d; want from %s, 200", url, l.From, l.Status, from)
			}
		}
		hasLinks(t, d, linkFrom(chassis, "/Members@odata.nextLink", chassis+"?$skip=1", "fetched", ""))
	})

	t.Run("T-CAP-044", func(t *testing.T) {
		b, d := crawlOf(t,
			at("/redfish/v1/", odata("/redfish/v1/")),
			at("/redfish", `{"v1":"/redfish/v1/"}`),
			answer("GET", "/redfish/v1/$metadata", 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/xml"},
				{Name: "Content-Length", Value: "7"}}, "<Edmx/>"),
			at("/redfish/v1/odata", `{"value":[]}`),
			at("/redfish/v1/Registries", listing("/redfish/v1/Registries", "/redfish/v1/Registries/Base")))
		onlyRequests(t, b, sessionRun("/redfish/v1/Registries/Base")...)
		if l := lineFor(t, d, "GET", "/redfish/v1/Registries/Base"); l.From != "/redfish/v1/Registries" {
			t.Errorf("the seed's member has from %q, want the seed", l.From)
		}
		hasLinks(t, d, linkFrom("/redfish/v1/Registries", "/Members/0/@odata.id", "/redfish/v1/Registries/Base", "fetched", ""))
		for _, seed := range seedPaths {
			want := 200
			if seed == "/redfish/v1/JsonSchemas" {
				want = 404
			}
			if l := lineFor(t, d, "GET", seed); l.Status != want || l.Phase != "crawl" || l.From != "" || l.Body == nil {
				t.Errorf("seed %s: %+v; want status %d, phase crawl, no from, a body file", seed, l, want)
			}
		}
	})

	t.Run("T-CAP-045", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking("/redfish/v1/Chassis")))
		r, _ := newRun(t, b)
		r.Family = []string{"/redfish/v1/Oem/One", "/redfish/v1/Registries/", coll + "/1", "/redfish/v1/Oem/Two",
			"/redfish/v1/Oem/One"}
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun("/redfish/v1/Oem/One", "/redfish/v1/Oem/Two", "/redfish/v1/Chassis")...)
		if l := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Oem/Two"); l.Phase != "crawl" || l.From != "" {
			t.Errorf("a family seed's line %+v; want phase crawl and no from", l)
		}
	})

	t.Run("T-CAP-046", func(t *testing.T) {
		type line struct {
			method, url string
			phase       capdir.Phase
			from        string
		}
		var runs [2][]line
		var logs [2][]stubbmc.Req
		var links [2][]capdir.Link
		for i := range runs {
			b := serveMockup(t, nil)
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			if !slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool {
				return e.Target == "/redfish/v1/Systems/437XR1138R2/Bios/Settings"
			}) {
				t.Fatalf("run %d never reached the settings object, so did not crawl the tree", i+1)
			}
			d := readOut(t, r.Out)
			for _, l := range d.Requests {
				runs[i] = append(runs[i], line{l.Method, l.URL, l.Phase, l.From})
			}
			links[i] = d.Links
			for _, e := range b.Log() {
				logs[i] = append(logs[i], stubbmc.Req{Method: e.Method, Target: e.Target})
			}
		}
		if !reflect.DeepEqual(logs[0], logs[1]) {
			t.Errorf("the stub saw different sequences:\n%v\n%v", logs[0], logs[1])
		}
		if !reflect.DeepEqual(runs[0], runs[1]) {
			t.Errorf("the two runs sent different sequences:\n%v\n%v", runs[0], runs[1])
		}
		if !reflect.DeepEqual(links[0], links[1]) {
			t.Error("the two runs wrote different links")
		}
	})

	t.Run("T-CAP-047", func(t *testing.T) {
		const (
			mgrs    = "/redfish/v1/Managers"
			regs    = "/redfish/v1/Registries"
			chassis = "/redfish/v1/Chassis"
			systems = "/redfish/v1/Systems"
			sys1    = systems + "/1"
		)
		b, d := crawlOf(t,
			at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","Managers":`+odata(mgrs)+`,"Registries":`+odata(regs)+
				`,"Chassis":`+odata(chassis)+`,"Systems":`+odata(systems)+`}`),
			at(regs, listing(regs, regs+"/Base")), at(regs+"/Base", odata(regs+"/Base")),
			at(mgrs, listing(mgrs, mgrs+"/M")), at(mgrs+"/M", odata(mgrs+"/M")),
			at(chassis, listing(chassis, chassis+"/B", chassis+"/A")), at(chassis+"/B", odata(chassis+"/B")),
			at(chassis+"/A", `{"@odata.id":"`+chassis+`/A","Links":{"ComputerSystems":[`+odata(sys1)+`]},`+
				`"Sensors":`+odata(chassis+"/A/Sensors")+`}`),
			at(chassis+"/A/Sensors", odata(chassis+"/A/Sensors")),
			at(systems, listing(systems, sys1)),
			at(sys1, `{"@odata.id":"`+sys1+`","PowerState":"On","Processors":`+odata(sys1+"/Processors")+
				`,"Links":{"Chassis":[`+odata(chassis+"/A")+`]}}`),
			at(sys1+"/Processors", listing(sys1+"/Processors")))
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), get(systems), get(sys1), get("/redfish"),
			get("/redfish/v1/$metadata"), get("/redfish/v1/odata"), get(regs), get("/redfish/v1/JsonSchemas"), get(mgrs),
			get(chassis), get(systems), get(regs+"/Base"), get(mgrs+"/M"), get(chassis+"/B"), get(chassis+"/A"), get(sys1),
			get(chassis+"/A/Sensors"), get(sys1+"/Processors"), get(sys1), get(coll), remove(session1))
		type line struct {
			method, url string
			phase       capdir.Phase
			from        string
		}
		want := []line{
			{"GET", "/redfish/v1/", "session", ""}, {"POST", coll, "session", ""}, {"GET", coll, "session", ""},
			{"GET", systems, "host", ""}, {"GET", sys1, "host", systems},
			{"GET", "/redfish", "crawl", ""}, {"GET", "/redfish/v1/$metadata", "crawl", ""},
			{"GET", "/redfish/v1/odata", "crawl", ""}, {"GET", regs, "crawl", ""},
			{"GET", "/redfish/v1/JsonSchemas", "crawl", ""},
			{"GET", mgrs, "crawl", "/redfish/v1/"}, {"GET", chassis, "crawl", "/redfish/v1/"},
			{"GET", systems, "crawl", "/redfish/v1/"},
			{"GET", regs + "/Base", "crawl", regs}, {"GET", mgrs + "/M", "crawl", mgrs},
			{"GET", chassis + "/B", "crawl", chassis}, {"GET", chassis + "/A", "crawl", chassis},
			{"GET", sys1, "crawl", systems},
			{"GET", chassis + "/A/Sensors", "crawl", chassis + "/A"}, {"GET", sys1 + "/Processors", "crawl", sys1},
			{"GET", sys1, "host", systems}, {"GET", coll, "session", ""}, {"DELETE", session1, "session", ""},
		}
		var got []line
		for _, l := range d.Requests {
			got = append(got, line{l.Method, l.URL, l.Phase, l.From})
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("requests.jsonl holds\n%v\nwant\n%v", got, want)
		}
		wantLinks := []capdir.Link{
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/Managers/@odata.id", mgrs, "fetched", ""),
			linkFrom("/redfish/v1/", "/Registries/@odata.id", regs, "fetched", ""),
			linkFrom("/redfish/v1/", "/Chassis/@odata.id", chassis, "fetched", ""),
			linkFrom("/redfish/v1/", "/Systems/@odata.id", systems, "fetched", ""),
			linkFrom(regs, "/@odata.id", regs, "fetched", ""),
			linkFrom(regs, "/Members/0/@odata.id", regs+"/Base", "fetched", ""),
			linkFrom(mgrs, "/@odata.id", mgrs, "fetched", ""),
			linkFrom(mgrs, "/Members/0/@odata.id", mgrs+"/M", "fetched", ""),
			linkFrom(chassis, "/@odata.id", chassis, "fetched", ""),
			linkFrom(chassis, "/Members/0/@odata.id", chassis+"/B", "fetched", ""),
			linkFrom(chassis, "/Members/1/@odata.id", chassis+"/A", "fetched", ""),
			linkFrom(systems, "/@odata.id", systems, "fetched", ""),
			linkFrom(systems, "/Members/0/@odata.id", sys1, "fetched", ""),
			linkFrom(regs+"/Base", "/@odata.id", regs+"/Base", "fetched", ""),
			linkFrom(mgrs+"/M", "/@odata.id", mgrs+"/M", "fetched", ""),
			linkFrom(chassis+"/B", "/@odata.id", chassis+"/B", "fetched", ""),
			linkFrom(chassis+"/A", "/@odata.id", chassis+"/A", "fetched", ""),
			linkFrom(chassis+"/A", "/Links/ComputerSystems/0/@odata.id", sys1, "fetched", ""),
			linkFrom(chassis+"/A", "/Sensors/@odata.id", chassis+"/A/Sensors", "fetched", ""),
			linkFrom(sys1, "/@odata.id", sys1, "fetched", ""),
			linkFrom(sys1, "/Processors/@odata.id", sys1+"/Processors", "fetched", ""),
			linkFrom(sys1, "/Links/Chassis/0/@odata.id", chassis+"/A", "fetched", ""),
			linkFrom(chassis+"/A/Sensors", "/@odata.id", chassis+"/A/Sensors", "fetched", ""),
			linkFrom(sys1+"/Processors", "/@odata.id", sys1+"/Processors", "fetched", ""),
		}
		linksAre(t, d, wantLinks...)
	})

	t.Run("T-CAP-048", func(t *testing.T) {
		const chassis = "/redfish/v1/Chassis"
		page := func(member, next string) string {
			body := `{"@odata.id":"` + chassis + `","Members":[` + odata(chassis+"/"+member) + `]`
			if next != "" {
				body += `,"Members@odata.nextLink":"` + chassis + "?" + next + `"`
			}
			return body + "}"
		}
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(chassis)),
			atQuery(chassis, "$skip=1", page("B", "$skip=2")), atQuery(chassis, "$skip=2", page("C", "$skip=3")),
			atQuery(chassis, "$skip=3", page("D", "")), at(chassis, page("A", "$skip=1")))
		r, _ := newRun(t, b)
		r.Limits.LogPages, r.Limits.LogEntries = 0, 0
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(chassis, chassis+"/A", chassis+"?$skip=1", chassis+"/B", chassis+"?$skip=2",
			chassis+"/C", chassis+"?$skip=3", chassis+"/D")...)
		d := readOut(t, r.Out)
		if slices.ContainsFunc(d.Links, func(l capdir.Link) bool { return l.Action == "capped" }) || len(d.Capture.Caps) != 0 {
			t.Errorf("links %+v and caps %+v; want nothing capped outside a log", d.Links, d.Capture.Caps)
		}
	})

	t.Run("T-CAP-049", func(t *testing.T) {
		t.Run("recognised by its type, members not inlined, the count reported", func(t *testing.T) {
			const entries = "/redfish/v1/Managers/M/LogServices/Log/Entries"
			entry := func(n int) string { return entries + "/" + strconv.Itoa(n) }
			skip := func(n int) string { return "$skip=" + strconv.Itoa(n) }
			rules := []stubbmc.Rule{at("/redfish/v1/", rootLinking(entries))}
			for k := 10; k >= 1; k-- {
				body := `{"@odata.type":"#LogEntryCollection.LogEntryCollection","@odata.id":"` + entries +
					`","Members@odata.count":20,"Members":[` + odata(entry(2*k-1)) + "," + odata(entry(2*k)) + "]"
				if k < 10 {
					body += `,"Members@odata.nextLink":"` + entries + "?" + skip(2*k) + `"`
				}
				body += "}"
				if k == 1 {
					rules = append(rules, at(entries, body))
				} else {
					rules = append(rules, atQuery(entries, skip(2*(k-1)), body))
				}
			}
			for n := 1; n <= 3; n++ {
				rules = append(rules, at(entry(n), odata(entry(n))))
			}
			b := serveTree(t, rules...)
			r, _ := newRun(t, b)
			r.Limits.LogPages, r.Limits.LogEntries = 2, 3
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(entries, entry(1), entry(2), entries+"?"+skip(2), entry(3), entries+"?"+skip(4))...)
			d := readOut(t, r.Out)
			hasLinks(t, d,
				linkFrom(entries, "/Members/0/@odata.id", entry(1), "fetched", ""),
				linkFrom(entries, "/Members@odata.nextLink", entries+"?"+skip(2), "fetched", ""),
				linkFrom(entries+"?"+skip(2), "/Members/0/@odata.id", entry(3), "fetched", ""),
				linkFrom(entries+"?"+skip(2), "/Members/1/@odata.id", entry(4), "capped", ""),
				linkFrom(entries+"?"+skip(2), "/Members@odata.nextLink", entries+"?"+skip(4), "fetched", ""),
				linkFrom(entries+"?"+skip(4), "/Members/0/@odata.id", entry(5), "capped", ""),
				linkFrom(entries+"?"+skip(4), "/Members/1/@odata.id", entry(6), "capped", ""),
				linkFrom(entries+"?"+skip(4), "/Members@odata.nextLink", entries+"?"+skip(6), "capped", ""))
			twenty := 20
			want := []capdir.Cap{{Collection: entries, Pages: 3, Entries: 3, Count: &twenty}}
			if got := d.Capture.Caps; !reflect.DeepEqual(got, want) {
				t.Errorf("capture.json caps %s, want %s", asJSON(t, got), asJSON(t, want))
			}
			if l := d.Capture.Limits; l.LogPages != 2 || l.LogEntries != 3 {
				t.Errorf("capture.json limits %+v, want logPages 2 and logEntries 3", l)
			}
		})

		t.Run("recognised by its path, members inlined, no count", func(t *testing.T) {
			const (
				sel    = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
				origin = "/redfish/v1/Chassis/1"
			)
			b := serveTree(t,
				at("/redfish/v1/", rootLinking(sel)),
				at(sel, `{"@odata.id":"`+sel+`","Members":[{"@odata.id":"`+sel+`/1","Message":"one"},`+
					`{"@odata.id":"`+sel+`/2","Links":{"OriginOfCondition":`+odata(origin)+`}}],`+
					`"Members@odata.nextLink":"`+sel+`?$skip=2"}`),
				at(sel+"/1", odata(sel+"/1")), at(origin, odata(origin)))
			r, _ := newRun(t, b)
			r.Limits.LogPages, r.Limits.LogEntries = 0, 1
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(sel, sel+"/1", origin)...)
			d := readOut(t, r.Out)
			hasLinks(t, d,
				linkFrom(sel, "/Members/0/@odata.id", sel+"/1", "fetched", ""),
				linkFrom(sel, "/Members/1/@odata.id", sel+"/2", "capped", ""),
				linkFrom(sel, "/Members/1/Links/OriginOfCondition/@odata.id", origin, "fetched", ""),
				linkFrom(sel, "/Members@odata.nextLink", sel+"?$skip=2", "capped", ""))
			want := []capdir.Cap{{Collection: sel, Pages: 1, Entries: 1}}
			if got := d.Capture.Caps; !reflect.DeepEqual(got, want) {
				t.Errorf("capture.json caps %s, want %s", asJSON(t, got), asJSON(t, want))
			}
		})

		t.Run("recognised by its type alone, at a path that is not a log's", func(t *testing.T) {
			const journal = "/redfish/v1/Managers/M/Journal"
			b := serveTree(t,
				at("/redfish/v1/", rootLinking(journal)),
				at(journal, `{"@odata.type":"#LogEntryCollection.v1_0_0.LogEntryCollection","@odata.id":"`+journal+
					`","Members@odata.count":0,"Members":[`+odata(journal+"/1")+`],"Members@odata.nextLink":"`+journal+
					`?$skip=1"}`))
			r, _ := newRun(t, b)
			r.Limits.LogPages, r.Limits.LogEntries = 0, 0
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(journal)...)
			zero := 0
			want := []capdir.Cap{{Collection: journal, Pages: 1, Entries: 0, Count: &zero}}
			if got := readOut(t, r.Out).Capture.Caps; !reflect.DeepEqual(got, want) {
				t.Errorf("capture.json caps %s, want %s", asJSON(t, got), asJSON(t, want))
			}
		})

		t.Run("neither by type nor by path: paged in full", func(t *testing.T) {
			const (
				archive = "/redfish/v1/Managers/M/LogServices/Log/Entries/Archive"
				deep    = "/redfish/v1/Managers/M/LogServices/A/B/Entries"
				alike   = "/redfish/v1/Managers/M/Alike"
			)
			body := func(id, kind, member, next string) string {
				b := `{"@odata.id":"` + id + `"`
				if kind != "" {
					b += `,"@odata.type":"` + kind + `"`
				}
				b += `,"Members":[` + odata(id+"/"+member) + `]`
				if next != "" {
					b += `,"Members@odata.nextLink":"` + id + "?" + next + `"`
				}
				return b + "}"
			}
			var rules []stubbmc.Rule
			var want []string
			for _, c := range []struct{ id, kind string }{
				{archive, "#ArchiveCollection.ArchiveCollection"},
				{deep, ""},
				{alike, "#LogEntryCollectionV2.LogEntryCollection"},
			} {
				rules = append(rules, atQuery(c.id, "$skip=1", body(c.id, c.kind, "2", "")),
					at(c.id, body(c.id, c.kind, "1", "$skip=1")))
				want = append(want, c.id)
			}
			for _, c := range []string{archive, deep, alike} {
				want = append(want, c+"/1", c+"?$skip=1")
			}
			for _, c := range []string{archive, deep, alike} {
				want = append(want, c+"/2")
			}
			b := serveTree(t, append([]stubbmc.Rule{at("/redfish/v1/", rootLinking(archive, deep, alike))}, rules...)...)
			r, _ := newRun(t, b)
			r.Limits.LogPages, r.Limits.LogEntries = 0, 0
			clean(t, complete(t, r))
			onlyRequests(t, b, sessionRun(want...)...)
			if caps := readOut(t, r.Out).Capture.Caps; len(caps) != 0 {
				t.Errorf("capture.json caps %+v, want none", caps)
			}
		})
	})

	t.Run("links are read only from a 2xx body read whole, of a JSON type or of JSON sent as text", func(t *testing.T) {
		const limit = 4096
		linking := func(from string) string { return `{"Next":` + odata("/redfish/v1/From"+from) + `}` }
		typed := func(path string, status int, contentType, body string) stubbmc.Rule {
			headers := []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(body))}}
			if contentType != "" {
				headers = append([]wire.Header{{Name: "Content-Type", Value: contentType}}, headers...)
			}
			return answer("GET", path, 0, status, headers, body)
		}
		paths := []string{"/redfish/v1/NotFound", "/redfish/v1/Html", "/redfish/v1/NoType", "/redfish/v1/Cut",
			"/redfish/v1/Broken", "/redfish/v1/Moved", "/redfish/v1/TwoTypes", "/redfish/v1/Vendor", "/redfish/v1/Partial",
			"/redfish/v1/JSONFirst", "/redfish/v1/Created", "/redfish/v1/JSONP", "/redfish/v1/TextJSON"}
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(paths...)),
			typed("/redfish/v1/NotFound", 404, "application/json", linking("NotFound")),
			typed("/redfish/v1/Html", 200, "text/html", linking("Html")),
			typed("/redfish/v1/NoType", 200, "", linking("NoType")),
			// What the cap keeps of this body is a whole JSON value, so only reading it whole tells.
			typed("/redfish/v1/Cut", 200, "application/json", linking("Cut")+strings.Repeat(" ", 2*limit)),
			typed("/redfish/v1/Broken", 200, "application/json", strings.TrimSuffix(linking("Broken"), "}")),
			typed("/redfish/v1/Vendor", 200, "Application/Vnd.Example+JSON; charset=utf-8", linking("Vendor")),
			typed("/redfish/v1/Partial", 203, "application/json", linking("Partial")),
			answer("GET", "/redfish/v1/Moved", 0, 302, []wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Location", Value: "/redfish/v1/Elsewhere"},
				{Name: "Content-Length", Value: strconv.Itoa(len(linking("Moved")))}}, linking("Moved")),
			answer("GET", "/redfish/v1/TwoTypes", 0, 200, []wire.Header{{Name: "Content-Type", Value: "text/plain"},
				{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Length", Value: strconv.Itoa(len(linking("TwoTypes")))}}, linking("TwoTypes")),
			typed("/redfish/v1/Created", 201, "application/json", linking("Created")),
			typed("/redfish/v1/JSONP", 200, "application/jsonp", linking("JSONP")),
			typed("/redfish/v1/TextJSON", 200, "text/json", linking("TextJSON")),
			answer("GET", "/redfish/v1/JSONFirst", 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Type", Value: "text/plain"},
				{Name: "Content-Length", Value: strconv.Itoa(len(linking("JSONFirst")))}}, linking("JSONFirst")))
		r, _ := newRun(t, b)
		r.Limits.MaxBody = limit
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(append(paths, "/redfish/v1/FromNoType", "/redfish/v1/FromTwoTypes",
			"/redfish/v1/FromVendor", "/redfish/v1/FromPartial", "/redfish/v1/FromJSONFirst", "/redfish/v1/FromCreated")...)...)
		d := readOut(t, r.Out)
		for _, p := range slices.Concat(paths[:2], paths[3:6], paths[11:]) {
			if slices.ContainsFunc(d.Links, func(l capdir.Link) bool { return l.From == p }) {
				t.Errorf("links.jsonl holds a link from %s", p)
			}
		}
		hasLinks(t, d, linkFrom("/redfish/v1/NoType", "/Next/@odata.id", "/redfish/v1/FromNoType", "fetched", ""),
			linkFrom("/redfish/v1/TwoTypes", "/Next/@odata.id", "/redfish/v1/FromTwoTypes", "fetched", ""),
			linkFrom("/redfish/v1/Vendor", "/Next/@odata.id", "/redfish/v1/FromVendor", "fetched", ""),
			linkFrom("/redfish/v1/Partial", "/Next/@odata.id", "/redfish/v1/FromPartial", "fetched", ""),
			linkFrom("/redfish/v1/JSONFirst", "/Next/@odata.id", "/redfish/v1/FromJSONFirst", "fetched", ""),
			linkFrom("/redfish/v1/Created", "/Next/@odata.id", "/redfish/v1/FromCreated", "fetched", ""))
	})

	t.Run("a body cut mid-stream gives no links", func(t *testing.T) {
		const cut = "/redfish/v1/Cut"
		// What arrives holds a whole JSON value, so only reading the body whole tells.
		body := `{"Next":` + odata("/redfish/v1/FromCut") + `}` + strings.Repeat(" ", 256)
		reset := answer("GET", cut, 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))}}, body)
		reset.Fault = stubbmc.FaultResetMidBody
		closed := answer("GET", cut, 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body) + 100)}, {Name: "Connection", Value: "close"}}, body)
		for name, rule := range map[string]stubbmc.Rule{"by a reset": reset, "by a close": closed} {
			t.Run(name, func(t *testing.T) {
				b := serveTree(t, at("/redfish/v1/", rootLinking(cut)), rule)
				r, _ := newRun(t, b)
				r.Limits.Retries = 0
				finish(t, launch(t.Context(), r))
				if l := lineFor(t, readOut(t, r.Out), "GET", cut); l.Error == "" {
					t.Fatalf("the cut body's line %+v carries no error", l)
				}
				if sent("GET", "/redfish/v1/FromCut")(b.Log()) {
					t.Error("the run followed a link from a body cut short")
				}
				if slices.ContainsFunc(readOut(t, r.Out).Links, func(l capdir.Link) bool { return l.From == cut }) {
					t.Error("links.jsonl holds a link from a body cut short")
				}
			})
		}
	})

	t.Run("the answer to a request sent again after a re-login gives links", func(t *testing.T) {
		const a = "/redfish/v1/A"
		b, d := crawlOf(t, at("/redfish/v1/", rootLinking(a)),
			answer("GET", a, 1, 401, []wire.Header{{Name: "Content-Length", Value: "0"}}, ""),
			at(a, `{"Next":`+odata("/redfish/v1/FromA")+`}`))
		if count(b.Log(), "POST", coll) != 2 || !sent("GET", "/redfish/v1/FromA")(b.Log()) {
			t.Fatalf("want a re-login and the retried answer's link followed: %+v", b.Log())
		}
		hasLinks(t, d, linkFrom(a, "/Next/@odata.id", "/redfish/v1/FromA", "fetched", ""))
	})

	t.Run("a stopped run writes the links it had not fetched as unfetched", func(t *testing.T) {
		const a, bb, c, dd, e = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C", "/redfish/v1/D", "/redfish/v1/E"
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb, c, c+"/", e+"#/x")),
			at(a, `{"@odata.id":"`+a+`","Next":`+odata(dd)+`}`))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 4 + len(seedPaths) + 1
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		lastIs(t, b, "DELETE", session1)
		if n := count(b.Log(), "GET", a); n != 1 || sent("GET", bb)(b.Log()) {
			t.Fatalf("want the run stopped after %s: %+v", a, b.Log())
		}
		linksAre(t, readOut(t, r.Out),
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""),
			linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "unfetched", ""),
			linkFrom("/redfish/v1/", "/L2/@odata.id", c, "unfetched", ""),
			linkFrom("/redfish/v1/", "/L3/@odata.id", c+"/", "alias", ""),
			linkFrom("/redfish/v1/", "/L4/@odata.id", e+"#/x", "fragment", ""),
			linkFrom(a, "/@odata.id", a, "fetched", ""),
			linkFrom(a, "/Next/@odata.id", dd, "unfetched", ""))
	})

	t.Run("a run stopped by a signal writes its links, the ones it had not fetched as unfetched", func(t *testing.T) {
		const a, bb, c = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb, c)), fault("GET", a, 0, stubbmc.FaultHang))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		until(t, b, done, "the hung request", sent("GET", a))
		cancel()
		ended(t, finish(t, done), r.Out.Path, 10, "signal")
		d := readOut(t, r.Out)
		want := []capdir.Link{linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""),
			linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "unfetched", ""),
			linkFrom("/redfish/v1/", "/L2/@odata.id", c, "unfetched", "")}
		linksAre(t, d, want...)
	})
}

func TestBodiesKept(t *testing.T) {
	t.Run("T-CAP-073", func(t *testing.T) {
		binary := make([]byte, 256)
		for i := range binary {
			binary[i] = byte(i)
		}
		bodies := []struct {
			path, contentType, body, ext string
		}{
			{"/redfish/v1/Odd", "application/json",
				"{ \"Reading\":1152921504606846976 ,\"MetricValueStale\" :  true,\"F\": 1.0, \"G\":[ 1.0e0 ]}\n\t ", ".json"},
			{"/redfish/v1/Latin1", "application/json; charset=utf-8", "{\"Name\":\"caf\xe9\"}", ".json"},
			{"/redfish/v1/Vendor", "Application/Vnd.Example+JSON", "{}", ".json"},
			{"/redfish/v1/Schema", "application/xml", "<Edmx Version=\"4.0\"/>", ".xml"},
			{"/redfish/v1/Page", "text/html", "<html>x</html>", ".html"},
			{"/redfish/v1/Text", " text/plain ; charset=utf-8", "Not Found", ".txt"},
			{"/redfish/v1/Blob", "application/octet-stream", string(binary), ".bin"},
			{"/redfish/v1/Image", "image/png", "\x89PNG\r\n\x1a\n", ".bin"},
			{"/redfish/v1/Untyped", "", "{}", ".bin"},
		}
		var paths []string
		rules := []stubbmc.Rule{}
		for _, c := range bodies {
			paths = append(paths, c.path)
			headers := []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(c.body))}}
			if c.contentType != "" {
				headers = append([]wire.Header{{Name: "Content-Type", Value: c.contentType}}, headers...)
			}
			rules = append(rules, answer("GET", c.path, 0, 200, headers, c.body))
		}
		_, d := crawlOf(t, append([]stubbmc.Rule{at("/redfish/v1/", rootLinking(paths...))}, rules...)...)
		for _, c := range bodies {
			l := lineFor(t, d, "GET", c.path)
			body, err := d.Body(l)
			if err != nil || string(body) != c.body || l.Body.File != "bodies/"+strconv.Itoa(l.Seq)+c.ext {
				t.Errorf("%s: body %q in %+v (%v); want the stub's bytes in bodies/%d%s", c.path, body, l.Body, err, l.Seq, c.ext)
			}
		}
	})
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
