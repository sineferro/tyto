// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// patchedAs sets the property at pointer, one at the top, of the resource at path to value.
func patchedAs(t *testing.T, r *replay, path, pointer, value string) {
	t.Helper()
	if got := r.fetch(t, "PATCH", path, `{"`+strings.TrimPrefix(pointer, "/")+`":`+value+`}`); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s to %s = %d %.300q, want it taken", pointer, value, got.Status, got.Body)
	}
}

// A setting its controller stores is the controller's own, so a stale surface shows the one it held.
func TestStaleSettings(t *testing.T) {
	t.Parallel()
	const offset, dimm, size = "/DateTimeLocalOffset", "/redfish/v1/Systems/Board_0/Memory/Dimm_0", "/CapacityMiB"
	t.Run("a stale surface shows the setting and the tag it held, and the controller holds the one written", func(t *testing.T) {
		m := machines.Named(t, "stored")
		r := modelServed(t, staleRig(t, m, staleLife, ""))
		at := m.Manager()
		patchedAs(t, r, at, offset, `"+01:00"`)
		was := r.fetch(t, "GET", at)
		seen, _ := wire.Get(was.Headers, "ETag")
		wantSet(t, r.n, "stale", "10m")
		patchedAs(t, r, at, offset, `"+02:00"`)
		got := r.fetch(t, "GET", at)
		if now, _ := wire.Get(got.Headers, "ETag"); !bytes.Equal(got.Body, was.Body) || seen == "" || now != seen {
			t.Errorf("a stale surface serves %s under %s, want the %s under %s it held", got.Body, now, was.Body, seen)
		}
		under := func(tag string) int {
			req := r.request("PATCH", at, slices.Concat(r.extra, []wire.Header{{Name: "If-Match", Value: tag}}),
				`{"DateTimeLocalOffset":"+03:00"}`)
			return r.send(t, req).Status
		}
		if got := under(seen); got != 412 {
			t.Errorf("a write under the tag a stale surface serves = %d, want 412: the setting has changed", got)
		}
		if snap := snapshotOf(t, r.n); !strings.Contains(snap, "+02:00") || strings.Contains(snap, "+01:00") {
			t.Error("a snapshot taken while stale holds another setting than the controller's")
		}
		r.clk.Advance(10 * time.Minute)
		if got := servedLiteral(t, r, at, offset); got != `"+02:00"` {
			t.Errorf("a surface caught up reads %s, want the one written", got)
		}
	})
	const read = "path: " + dimm + "\n    style: relay\n    allow: GET"
	ms, err := machines.Of(machines.Crafted(t, machines.Replace("machines/relay.yaml", read+"\n", read+", PATCH\n")))
	testkit.Must(t, err)
	relayed := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "relay" })]
	for relay, rule := range map[string]string{"plain": "", "desyncing": staleRule} {
		t.Run("a stale surface shows the setting a "+relay+" relay held", func(t *testing.T) {
			r := modelServed(t, staleRig(t, relayed, staleLife, rule))
			patchedAs(t, r, dimm, size, "2048")
			wantSet(t, r.n, "stale", "")
			patchedAs(t, r, dimm, size, "4096")
			if got := servedLiteral(t, r, dimm, size); got != "2048" {
				t.Errorf("a stale relay reads %s, want the one it held", got)
			}
			wantSet(t, r.n, "up", "")
			if got := servedLiteral(t, r, dimm, size); got != "4096" {
				t.Errorf("the relay of a surface set up reads %s, want the one written", got)
			}
		})
	}
}

func TestStaleLog(t *testing.T) {
	t.Parallel()
	staled := machines.Replace(bmcModel, "capabilities:\n", "capabilities:\n"+staleLife)
	t.Run("a stale surface shows the log it held, whatever the controller logs or clears", func(t *testing.T) {
		r := logged(t, staled)
		boardOut(t, r)
		wantSet(t, r.n, "stale", "10m")
		boardIn(t, r)
		wantEntries(t, r, "1", "2", "3")
		if got := r.fetch(t, "GET", logEntries+"/4"); got.Status != 404 {
			t.Errorf("an entry appended since = %d, want 404", got.Status)
		}
		if got := r.fetch(t, "POST", clearLog, `{}`); got.Status/100 != 2 {
			t.Fatalf("ClearLog = %d, want done", got.Status)
		}
		wantEntries(t, r, "1", "2", "3")
		if e := entryAt(t, r, "3"); e.Message != "Board removed" {
			t.Errorf("a stale surface reads entry 3 as %+v, want the removal it held", e)
		}
		r.clk.Advance(10 * time.Minute)
		wantEntries(t, r)
	})
	t.Run("an expand and an only of a stale surface read the entries it held", func(t *testing.T) {
		r := logged(t, staled, machines.Replace("families/levels.yaml", "defaults:\n",
			"defaults:\n  queries:\n    expand: {LogEntryCollection: {value: {levels: 1}, from: manual}}\n"+
				"    only: {value: {support: served}, from: manual}\n"))
		cleared := func() {
			t.Helper()
			if got := r.fetch(t, "POST", clearLog, `{}`); got.Status/100 != 2 {
				t.Fatalf("ClearLog = %d, want done", got.Status)
			}
		}
		cleared()
		note(t, r)
		wantSet(t, r.n, "stale", "")
		cleared()
		var one entryRow
		var all struct{ Members []entryRow }
		got := r.fetch(t, "GET", logEntries+"?only")
		if err := json.Unmarshal(got.Body, &one); err != nil || one.ID != "3" || one.Message != "Operator note" {
			t.Errorf("only of the log = %d %.300q, want the entry it held", got.Status, got.Body)
		}
		got = r.fetch(t, "GET", logEntries+"?$expand=.")
		if err := json.Unmarshal(got.Body, &all); err != nil || len(all.Members) != 1 ||
			all.Members[0].Message != "Operator note" {
			t.Errorf("the expanded log = %d %.300q, want the entry it held", got.Status, got.Body)
		}
	})
}

// Events go to whoever is subscribed, as the controller has it: only what a read shows is the copy's.
func TestStaleSubscriptions(t *testing.T) {
	t.Parallel()
	const captured = subscriptions + "/7"
	r := logged(t, machines.Replace(bmcModel, "capabilities:\n", "capabilities:\n"+staleLife),
		machines.Replace("machines/uplevels.yaml",
			"    collection: {type: EventDestinationCollection, name: Event Subscriptions}\n",
			"    collection: {type: EventDestinationCollection, name: Event Subscriptions, members: ["+captured+"]}\n"+
				"  - path: "+captured+"\n    style: bmc\n    allow: GET, DELETE\n    build: EventDestination\n"+
				"    version: v1_14_0\n"+
				"    body: {Name: Captured, Destination: \"https://192.0.2.7/events\", Protocol: Redfish}\n"))
	lists := func(what string, want ...string) {
		t.Helper()
		var coll struct {
			Members []struct {
				ID string `json:"@odata.id"`
			}
		}
		testkit.Must(t, json.Unmarshal(r.fetch(t, "GET", subscriptions).Body, &coll))
		var ids []string
		for _, m := range coll.Members {
			ids = append(ids, m.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: the collection lists %q, want %q", what, ids, want)
		}
	}
	reads := func(what, at string, want int) {
		t.Helper()
		if got := r.fetch(t, "GET", at); got.Status != want {
			t.Errorf("%s: GET %s = %d, want %d", what, at, got.Status, want)
		}
	}
	d := newSink(t, accepting)
	first, second := subscribe(t, r, d.URL, "first"), subscribe(t, r, d.URL, "second")
	wantSet(t, r.n, "stale", "")
	for _, at := range []string{first, second, captured} {
		if got := r.fetch(t, "DELETE", at); got.Status/100 != 2 {
			t.Fatalf("DELETE %s = %d, want done", at, got.Status)
		}
		lists("stale, "+at+" deleted", captured, first, second)
	}
	third := subscribe(t, r, d.URL, "third")
	lists("stale", captured, first, second)
	reads("stale", captured, 200)
	reads("stale", first, 200)
	reads("stale", third, 404)
	boardOut(t, r)
	if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Context != "third" {
		t.Errorf("a stale surface's controller sent %+v, want the event of the subscription made since", p)
	}
	wantSet(t, r.n, "up", "")
	lists("up", third)
	reads("up", captured, 404)
}

func TestStaleTasks(t *testing.T) {
	t.Parallel()
	r := modelServed(t, staleRig(t, machines.Named(t, "update"), staleLife, ""))
	pushed := func() string {
		t.Helper()
		got := pushImage(t, r, imageGood)
		at, _ := wire.Get(got.Headers, "Location")
		if got.Status != 202 || at == "" {
			t.Fatalf("a push = %d at %q, want 202 and its Task", got.Status, at)
		}
		return at
	}
	reads := func(what string, want int, ats ...string) {
		t.Helper()
		for _, at := range ats {
			if got := r.fetch(t, "GET", at); got.Status != want {
				t.Errorf("%s: GET %s = %d, want %d", what, at, got.Status, want)
			}
		}
	}
	first := pushed()
	tasks := first[:strings.LastIndexByte(first, '/')]
	wantSet(t, r.n, "stale", "")
	second := pushed()
	reads("stale", 200, first)
	reads("stale", 404, second)
	if got := servedLiteral(t, r, tasks, "/Members@odata.count"); got != "1" {
		t.Errorf("a stale surface counts %s Tasks, want the one it held", got)
	}
	wantSet(t, r.n, "up", "")
	reads("up", 200, first, second)
}
