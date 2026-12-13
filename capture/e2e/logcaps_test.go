// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// capsAre holds when capture.json's caps are want.
func capsAre(t *testing.T, d *capdir.Dir, want ...capdir.Cap) {
	t.Helper()
	if want == nil {
		want = []capdir.Cap{}
	}
	if got := d.Capture.Caps; !reflect.DeepEqual(got, want) {
		t.Errorf("capture.json caps %s, want %s", asJSON(t, got), asJSON(t, want))
	}
}

func TestLogCaps(t *testing.T) {
	const sel = "/redfish/v1/Systems/1/LogServices/SEL/Entries"
	e := func(n string) string { return sel + "/" + n }

	t.Run("two logs: caps in the order reached, each with its own counts", func(t *testing.T) {
		const (
			z = "/redfish/v1/Managers/M/LogServices/Z/Entries"
			a = "/redfish/v1/Managers/M/LogServices/A/Entries"
		)
		page := func(id string, count int, next bool, members ...string) string {
			body := `{"@odata.id":"` + id + `","Members@odata.count":` + strconv.Itoa(count) + `,"Members":[`
			for i, m := range members {
				if i > 0 {
					body += ","
				}
				body += odata(id + "/" + m)
			}
			if next {
				return body + `],"Members@odata.nextLink":"` + id + `?$skip=2"}`
			}
			return body + "]}"
		}
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(z, a)),
			atQuery(z, "$skip=2", page(z, 9, false, "3")), atQuery(a, "$skip=2", page(a, 9, false, "3")),
			at(z, page(z, 5, true, "1", "2")), at(a, page(a, 7, true, "1", "2")))
		r, _ := newRun(t, b)
		r.Limits.LogPages, r.Limits.LogEntries = 1, 1
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(z, a, z+"/1", z+"?$skip=2", a+"/1", a+"?$skip=2")...)
		five, seven := 5, 7
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: z, Pages: 2, Entries: 1, Count: &five},
			capdir.Cap{Collection: a, Pages: 2, Entries: 1, Count: &seven})
	})

	t.Run("a fragment of a page past the page cap is capped", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(sel+"/1")+`],"Members@odata.nextLink":"`+sel+`?$skip=1#/x"}`))
		r, _ := newRun(t, b)
		r.Limits.LogPages, r.Limits.LogEntries = 0, 0
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel)...)
		hasLinks(t, readOut(t, r.Out), linkFrom(sel, "/Members@odata.nextLink", sel+"?$skip=1#/x", "capped", ""))
	})

	t.Run("a top-level @odata.nextLink is a page; a nested one is not", func(t *testing.T) {
		const oem = "/redfish/v1/Oem/Next"
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[],"Oem":{"@odata.nextLink":"`+oem+`"},`+
				`"@odata.nextLink":"`+sel+`?$skiptoken=2"}`))
		r, _ := newRun(t, b)
		r.Limits.LogPages = 0
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, oem)...)
		d := readOut(t, r.Out)
		hasLinks(t, d, linkFrom(sel, "/@odata.nextLink", sel+"?$skiptoken=2", "capped", ""),
			linkFrom(sel, "/Oem/@odata.nextLink", oem, "fetched", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1})
	})

	t.Run("an @odata.id nested deeper under Members is not an entry", func(t *testing.T) {
		const nested = "/redfish/v1/Oem/Entry"
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[{"@odata.id":"`+sel+`/1","Oem":{"Members":[`+odata(nested)+`]}}]}`))
		r, _ := newRun(t, b)
		r.Limits.LogEntries = 0
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, nested)...)
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: sel, Pages: 1})
	})

	t.Run("a log type nested inside a body does not make it a log", func(t *testing.T) {
		const things = "/redfish/v1/Managers/M/Things"
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(things)),
			atQuery(things, "$skip=1", listing(things, things+"/2")),
			at(things, `{"@odata.id":"`+things+`","Oem":{"@odata.type":"#LogEntryCollection.LogEntryCollection"},`+
				`"Members":[`+odata(things+"/1")+`],"Members@odata.nextLink":"`+things+`?$skip=1"}`))
		r, _ := newRun(t, b)
		r.Limits.LogPages, r.Limits.LogEntries = 0, 0
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(things, things+"/1", things+"?$skip=1", things+"/2")...)
		capsAre(t, readOut(t, r.Out))
	})

	t.Run("a log reached by its key with a trailing slash or a query", func(t *testing.T) {
		for url, key := range map[string]string{sel + "/": sel, sel + "?$top=5": sel + "?$top=5"} {
			t.Run(url, func(t *testing.T) {
				b := serveTree(t,
					at("/redfish/v1/", rootLinking(url)),
					at(sel+"/", `{"Members":[`+odata(sel+"/1")+`]}`), at(sel, `{"Members":[`+odata(sel+"/1")+`]}`))
				r, _ := newRun(t, b)
				r.Limits.LogEntries = 0
				clean(t, complete(t, r))
				onlyRequests(t, b, sessionRun(url)...)
				capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: key, Pages: 1})
			})
		}
	})

	t.Run("count is kept only as a non-negative integer", func(t *testing.T) {
		intp := func(n int) *int { return &n }
		for count, want := range map[string]*int{`"12"`: nil, `2.5`: nil, `-1`: nil, `0`: intp(0), `-0`: intp(0),
			`12`: intp(12)} {
			t.Run(count, func(t *testing.T) {
				b := serveTree(t, at("/redfish/v1/", rootLinking(sel)),
					at(sel, `{"@odata.id":"`+sel+`","Members@odata.count":`+count+`,"Members":[]}`))
				r, _ := newRun(t, b)
				clean(t, complete(t, r))
				capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: sel, Pages: 1, Count: want})
			})
		}
	})

	t.Run("a log whose first page fails is listed", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(sel)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel)...)
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: sel, Pages: 1})
	})

	t.Run("an alias, a fragment or a repeat of an entry does not count again", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, listing(sel, e("1"), e("1")+"/", e("1")+"#/Message", e("1"), e("2"), e("3"))),
			at(e("1"), "{}"), at(e("2"), "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogEntries = 2
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("1"), e("2"))...)
		d := readOut(t, r.Out)
		linksAre(t, d,
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", sel, "fetched", ""),
			linkFrom(sel, "/@odata.id", sel, "fetched", ""),
			linkFrom(sel, "/Members/0/@odata.id", e("1"), "fetched", ""),
			linkFrom(sel, "/Members/1/@odata.id", e("1")+"/", "alias", ""),
			linkFrom(sel, "/Members/2/@odata.id", e("1")+"#/Message", "fragment", ""),
			linkFrom(sel, "/Members/3/@odata.id", e("1"), "fetched", ""),
			linkFrom(sel, "/Members/4/@odata.id", e("2"), "fetched", ""),
			linkFrom(sel, "/Members/5/@odata.id", e("3"), "capped", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1, Entries: 2})
	})

	t.Run("a log whose first page the run stopped before is not listed", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(sel)))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 4 + len(seedPaths)
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		capsAre(t, readOut(t, r.Out))
	})

	t.Run("pages and entries count the requests sent, not those queued, on a stop", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(e("1"))+","+odata(e("2"))+`],"Members@odata.nextLink":"`+
				sel+`?$skip=2"}`))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 4 + len(seedPaths) + 2
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		if !sent("GET", e("1"))(b.Log()) || sent("GET", e("2"))(b.Log()) {
			t.Fatalf("want the run stopped after %s: %+v", e("1"), b.Log())
		}
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: sel, Pages: 1, Entries: 1})
	})

	t.Run("an entry or a page tainted before its request is sent is not counted", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(e("1"))+","+odata(e("2"))+`],"Members@odata.nextLink":"`+
				sel+`?$skip=2","Oem":{"Image":"`+e("1")+`","HttpPushUri":"`+sel+`?$skip=2"}}`),
			at(e("2"), "{}"))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("2"))...)
		d := readOut(t, r.Out)
		hasLinks(t, d, linkFrom(sel, "/Members/0/@odata.id", e("1"), "skipped", "image"),
			linkFrom(sel, "/Members@odata.nextLink", sel+"?$skip=2", "skipped", "upload"))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1, Entries: 1})
	})

	t.Run("an entry tainted before it is read takes no place under the cap", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","Log":`+odata(sel)+`,"Image":"`+e("1")+`"}`),
			at(sel, listing(sel, e("1"), e("2"))), at(e("2"), "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogEntries = 1
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("2"))...)
		d := readOut(t, r.Out)
		hasLinks(t, d, linkFrom(sel, "/Members/0/@odata.id", e("1"), "skipped", "image"),
			linkFrom(sel, "/Members/1/@odata.id", e("2"), "fetched", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1, Entries: 1})
	})

	t.Run("a fragment of a new entry of a log whose entry cap is full is capped", func(t *testing.T) {
		for limit, want := range map[int]struct {
			action capdir.Action
			sent   bool
		}{1: {"capped", false}, 2: {"fragment", true}} {
			t.Run(strconv.Itoa(limit), func(t *testing.T) {
				b := serveTree(t, at("/redfish/v1/", rootLinking(sel)),
					at(sel, listing(sel, e("1"), e("2")+"#/Message", e("2"))), at(e("1"), "{}"), at(e("2"), "{}"))
				r, _ := newRun(t, b)
				r.Limits.LogEntries = limit
				clean(t, complete(t, r))
				if sent("GET", e("2"))(b.Log()) != want.sent {
					t.Errorf("%s requested: %v, want %v", e("2"), !want.sent, want.sent)
				}
				d := readOut(t, r.Out)
				last := capdir.ActionCapped
				if want.sent {
					last = capdir.ActionFetched
				}
				hasLinks(t, d, linkFrom(sel, "/Members/1/@odata.id", e("2")+"#/Message", want.action, ""),
					linkFrom(sel, "/Members/2/@odata.id", e("2"), last, ""))
				capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1, Entries: min(limit, 2)})
			})
		}
	})

	t.Run("a nextLink on a page whose top-level Members is an empty array is capped, in a log or out of one", func(t *testing.T) {
		const coll = "/redfish/v1/Things"
		pages := map[string]string{
			"Empty":       `"Members":[],"Members@odata.nextLink":"%[1]s?$skip=1"`,
			"EmptyOData":  `"@odata.nextLink":"%[1]s?$skip=1","Members":[]`,
			"Full":        `"Members":[{"Name":"x"}],"Members@odata.nextLink":"%[1]s?$skip=1"`,
			"Missing":     `"Members@odata.nextLink":"%[1]s?$skip=1"`,
			"Object":      `"Members":{},"Members@odata.nextLink":"%[1]s?$skip=1"`,
			"Text":        `"Members":"[]","Members@odata.nextLink":"%[1]s?$skip=1"`,
			"Nested":      `"Oem":{"Members":[]},"Members@odata.nextLink":"%[1]s?$skip=1"`,
			"NestedNext":  `"Members":[],"Oem":{"@odata.nextLink":"%[1]s?$skip=1"}`,
			"Queued":      `"Members":[],"Members@odata.nextLink":"%[1]s"`,
			"QueuedAlias": `"Members":[],"Members@odata.nextLink":"%[1]s/"`,
			"Fragment":    `"Members":[],"Members@odata.nextLink":"%[1]s?$skip=1#/x"`,
		}
		want := map[string]capdir.Action{"Empty": "capped", "EmptyOData": "capped", "Full": "fetched", "Missing": "fetched",
			"Object": "fetched", "Text": "fetched", "Nested": "fetched", "NestedNext": "fetched", "Queued": "fetched",
			"QueuedAlias": "alias", "Fragment": "capped"}
		rules := []stubbmc.Rule{at(sel, `{"@odata.id":"`+sel+`","Members":[],"@odata.nextLink":"`+sel+`?$skip=1"}`)}
		var ids, later []string
		for _, name := range slices.Sorted(maps.Keys(pages)) {
			id := coll + "/" + name
			ids = append(ids, id)
			rules = append(rules, at(id, `{"@odata.id":"`+id+`",`+fmt.Sprintf(pages[name], id)+`}`))
			if want[name] == "fetched" && !strings.HasPrefix(name, "Queued") {
				later = append(later, id+"?$skip=1")
			}
		}
		b := serveTree(t, append(rules, at("/redfish/v1/", rootLinking(append(ids, sel)...)))...)
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(slices.Concat(ids, []string{sel}, later)...)...)
		d := readOut(t, r.Out)
		for name, action := range want {
			id := coll + "/" + name
			if !slices.ContainsFunc(d.Links, func(l capdir.Link) bool {
				return l.From == id && strings.HasSuffix(l.Pointer, "nextLink") && l.Action == action
			}) {
				t.Errorf("the nextLink of %s is not %s: %+v", name, action, d.Links)
			}
		}
		hasLinks(t, d, linkFrom(sel, "/@odata.nextLink", sel+"?$skip=1", "capped", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1})
	})

	t.Run("a page tainted while queued and unsent keeps its slot", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			atQuery(sel, "$skiptoken=2", `{"Members":[`+odata(e("3"))+`]}`),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(e("1"))+`],"Members@odata.nextLink":"`+sel+
				`?$skip=1","Oem":{"HttpPushUri":"`+sel+`?$skip=1"},"@odata.nextLink":"`+sel+`?$skiptoken=2"}`),
			at(e("1"), "{}"), at(e("3"), "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogPages = 1
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("1"))...)
		d := readOut(t, r.Out)
		hasLinks(t, d, linkFrom(sel, "/Members@odata.nextLink", sel+"?$skip=1", "skipped", "upload"),
			linkFrom(sel, "/@odata.nextLink", sel+"?$skiptoken=2", "capped", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 1, Entries: 1})
	})

	t.Run("T-CAP-215", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			atQuery(sel, "$skip=3", `{"Members":[`+odata(e("4"))+`]}`),
			at(sel, `{"@odata.id":"`+sel+`","Members":[`+odata(e("1"))+","+odata(e("2"))+","+odata(e("3"))+
				`],"Members@odata.nextLink":"`+sel+`?$skip=3","Actions":{"#Log.Do":{"target":"`+e("1")+`"}},"Image":"`+
				e("3")+`"}`),
			at(e("1"), "{}"), at(e("2"), "{}"), at(e("3"), "{}"), at(e("4"), "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogPages, r.Limits.LogEntries = 1, 2
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("2"), sel+"?$skip=3")...)
		d := readOut(t, r.Out)
		hasLinks(t, d, linkFrom(sel, "/Members/0/@odata.id", e("1"), "skipped", "action"),
			linkFrom(sel, "/Members/2/@odata.id", e("3"), "capped", ""),
			linkFrom(sel, "/Actions/#Log.Do/target", e("1"), "skipped", "action"),
			linkFrom(sel, "/Image", e("3"), "skipped", "image"),
			linkFrom(sel+"?$skip=3", "/Members/0/@odata.id", e("4"), "capped", ""))
		capsAre(t, d, capdir.Cap{Collection: sel, Pages: 2, Entries: 1})
	})

	t.Run("a link tainted after its request was sent gives back nothing", func(t *testing.T) {
		b := serveTree(t,
			at("/redfish/v1/", rootLinking(sel)),
			at(sel, listing(sel, e("1"), e("2"), e("3"))), at(e("1"), `{"Image":"`+e("1")+`"}`), at(e("2"), "{}"))
		r, _ := newRun(t, b)
		r.Limits.LogEntries = 2
		clean(t, complete(t, r))
		onlyRequests(t, b, sessionRun(sel, e("1"), e("2"))...)
		capsAre(t, readOut(t, r.Out), capdir.Cap{Collection: sel, Pages: 1, Entries: 2})
	})
}
