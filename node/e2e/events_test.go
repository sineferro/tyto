// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	logService    = "/redfish/v1/Systems/Self/LogServices/Log1"
	logEntries    = logService + "/Entries"
	clearLog      = logService + "/Actions/LogService.ClearLog"
	subscriptions = "/redfish/v1/EventService/Subscriptions"
	eventStream   = "/redfish/v1/EventService/SSE"
	bmcModel      = "platforms/uplevels/controllers/bmc/L1.yaml"
)

// logged is the log of a node of the uplevels machine, at b1, with the changes made to its test roost.
func logged(t *testing.T, changes ...machines.Change) *replay {
	t.Helper()
	return modelServed(t, levelRig(t, "uplevels", changes...))
}

// entryRow is what a test reads of a log entry.
type entryRow struct {
	ID, Created, EntryType, Severity, Message, MessageID, GeneratorID, SensorType, EntryCode string
	MessageArgs                                                                              []string
	SensorNumber                                                                             *int
}

// entriesOf are the ids the log lists, in order, and its count.
func entriesOf(t *testing.T, r *replay) ([]string, int) {
	t.Helper()
	got := r.Fetch(t, "GET", logEntries)
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
		Count int `json:"Members@odata.count"`
	}
	if got.Status != 200 || json.Unmarshal(got.Body, &coll) != nil {
		t.Fatalf("GET %s = %d %.300q, want 200 and a collection", logEntries, got.Status, got.Body)
	}
	var ids []string
	for _, m := range coll.Members {
		ids = append(ids, strings.TrimPrefix(m.ID, logEntries+"/"))
	}
	return ids, coll.Count
}

// entryAt is the log's entry of id.
func entryAt(t *testing.T, r *replay, id string) entryRow {
	t.Helper()
	got := r.Fetch(t, "GET", logEntries+"/"+id)
	var e entryRow
	if got.Status != 200 || json.Unmarshal(got.Body, &e) != nil {
		t.Fatalf("GET entry %s = %d %.300q, want 200 and an entry", id, got.Status, got.Body)
	}
	return e
}

func wantEntries(t *testing.T, r *replay, want ...string) {
	t.Helper()
	ids, count := entriesOf(t, r)
	if !slices.Equal(ids, want) || count != len(want) {
		t.Errorf("the log lists %q, count %d; want %q", ids, count, want)
	}
}

func boardOut(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"board"}`)
}

func boardIn(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"board"}`)
}

func note(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`)
}

// bmcBoot is how long the uplevels bmc boots once bootStated has it state so. A test that brings the controller up
// advances the node clock by it and no further while the push of its reset is in flight: that push times out on node
// time, and a clock run on past it would have it sent again.
const bmcBoot = 2 * time.Minute

var bootStated = machines.Replace("platforms/uplevels/hardware.yaml", "  bmc: {power: host, flash: [bios, bmc]}\n",
	"  bmc: {power: host, flash: [bios, bmc], boot: 2m}\n")

// stated is the bmc's log model of the uplevels test roost with the line holding from edited to to.
func stated(from, to string) machines.Change { return machines.Replace(bmcModel, from, to) }

func TestEventLog(t *testing.T) {
	t.Run("T-EVENT-001", func(t *testing.T) {
		t.Run("machine events append entries in order, each dated by the node clock in the family's form", func(t *testing.T) {
			r := logged(t)
			wantEntries(t, r, "1", "2")
			r.clk.Advance(90 * time.Second)
			boardOut(t, r)
			r.clk.Advance(time.Hour)
			boardIn(t, r)
			wantEntries(t, r, "1", "2", "3", "4")
			out, in := entryAt(t, r, "3"), entryAt(t, r, "4")
			n := 7
			want := entryRow{ID: "3", Created: epoch.Add(90 * time.Second).In(time.FixedZone("", 7200)).
				Format("2006-01-02T15:04:05-07:00"), EntryType: "SEL", Severity: "Critical", Message: "Board removed",
				MessageID: "Synth.1.0.PartRemoved", MessageArgs: []string{"board"}, GeneratorID: "0x0020",
				SensorType: "Add-in Card", SensorNumber: &n, EntryCode: "Assert"}
			if out.SensorNumber == nil || *out.SensorNumber != n {
				t.Errorf("the removal's entry has sensor number %v, want %d", out.SensorNumber, n)
			}
			out.SensorNumber, want.SensorNumber = nil, nil
			if !reflect.DeepEqual(out, want) {
				t.Errorf("the removal's entry is %+v, want %+v", out, want)
			}
			if in.Message != "Board reseated" || in.EntryCode != "Deassert" || in.Severity != "OK" ||
				in.Created != epoch.Add(90*time.Second+time.Hour).In(time.FixedZone("", 7200)).
					Format("2006-01-02T15:04:05-07:00") {
				t.Errorf("the reseat's entry is %+v, want the reseated entry an hour later", in)
			}
		})
		t.Run("an entry stated for a value is appended for that value alone", func(t *testing.T) {
			r := logged(t)
			reset := levelsHost + "/Actions/ComputerSystem.Reset"
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"ForceOff"}`); got.Status/100 != 2 {
				t.Fatalf("ForceOff = %d %.200q, want done", got.Status, got.Body)
			}
			r.clk.Advance(time.Minute)
			wantEntries(t, r, "1", "2", "3")
			if e := entryAt(t, r, "3"); e.Message != "Host powered off" {
				t.Errorf("the power-off's entry is %+v, want the power-off alone", e)
			}
		})
		t.Run("a reading that the machine starts at appends none, and one it comes to later does", func(t *testing.T) {
			r := logged(t, machines.Replace("platforms/uplevels/hardware.yaml", "wiring:\n",
				"signals:\n  board.temp0: {from: \"95\", input: true}\n"+
					"limits:\n  hot: {of: board.temp0, from: invented, upper-critical: 95}\nwiring:\n"),
				machines.Replace("platforms/uplevels/hardware.yaml", "alarms:\n", "alarms:\n"+
					"  hot: {when: {past: board.temp0.upper-critical}, log: [{in: sel, entry: hot}]}\n"),
				stated("          note: {", "          hot: {"+
					"entryType: Event, severity: Critical, message: Board hot}\n          note: {"))
			reads := func(value string) {
				t.Helper()
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/input", `{"signal":"board.temp0","value":"`+value+`"}`)
				r.clk.Advance(time.Second)
			}
			r.clk.Advance(time.Second)
			reads("90")
			wantEntries(t, r, "1", "2")
			reads("95")
			wantEntries(t, r, "1", "2", "3")
		})
		t.Run("an event the model names no entry for appends none", func(t *testing.T) {
			r := logged(t)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/condition", `{"component":"board","health":"critical"}`)
			wantEntries(t, r, "1", "2")
		})
		t.Run("an operator's act appends the entry it names, and one the model does not state is refused", func(t *testing.T) {
			r := logged(t)
			note(t, r)
			for _, body := range []string{`{"controller":"bmc","log":"sel","entry":"nonesuch"}`,
				`{"controller":"bmc","log":"other","entry":"note"}`, `{"controller":"nobmc","log":"sel","entry":"note"}`} {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/log", body); code/100 != 4 {
					t.Errorf("POST controller/log %s = %d, want a refusal", body, code)
				}
			}
			wantEntries(t, r, "1", "2", "3")
			if e := entryAt(t, r, "3"); e.Message != "Operator note" || e.EntryType != "Oem" {
				t.Errorf("the act's entry is %+v, want the note", e)
			}
		})
		t.Run("an entry's message is written as its model states it, no character escaped", func(t *testing.T) {
			r := logged(t, stated("message: Operator note", `message: "Operator <note> & co"`))
			d := newSink(t, accepting)
			subscribe(t, r, d.URL, "")
			note(t, r)
			const lit = `"Message":"Operator <note> & co"`
			if got := r.Fetch(t, "GET", logEntries+"/3"); !strings.Contains(string(got.Body), lit) {
				t.Errorf("the entry = %d %.300q, want %s", got.Status, got.Body, lit)
			}
			if body := nodetest.Within(t, d.got); !strings.Contains(body, lit) {
				t.Errorf("the destination was sent %.300q, want %s", body, lit)
			}
		})
		t.Run("the first entry appended takes the id after the highest numeric one captured", func(t *testing.T) {
			r := logged(t, machines.Replace("machines/uplevels.yaml",
				"      members: [/redfish/v1/Systems/Self/LogServices/Log1/Entries/1, "+
					"/redfish/v1/Systems/Self/LogServices/Log1/Entries/2]\n",
				"      members: [/redfish/v1/Systems/Self/LogServices/Log1/Entries/1, "+
					"/redfish/v1/Systems/Self/LogServices/Log1/Entries/2, /redfish/v1/Systems/Self/LogServices/Log1/Entries/X]\n"+
					"  - path: /redfish/v1/Systems/Self/LogServices/Log1/Entries/X\n    style: bmc\n    allow: GET\n"+
					"    build: LogEntry\n    version: v1_15_0\n"+
					"    body: {Name: Log Entry X, EntryType: Event, Severity: OK, Message: Captured entry X}\n"),
				stated("capacity: 4", "capacity: 8"))
			note(t, r)
			wantEntries(t, r, "1", "2", "X", "3")
		})
		t.Run("an entry's id is never one the log held before", func(t *testing.T) {
			r := logged(t, stated("capacity: 4", "capacity: 3"))
			note(t, r)
			note(t, r)
			wantEntries(t, r, "2", "3", "4")
			if got := r.Fetch(t, "GET", logEntries+"/1"); got.Status != 404 {
				t.Errorf("GET of the dropped entry 1 = %d, want 404", got.Status)
			}
		})
		t.Run("the log is paged as the family pages its type", func(t *testing.T) {
			r := logged(t, machines.Replace("families/levels.yaml", "defaults:\n",
				"defaults:\n  queries:\n    perPage: {LogEntryCollection: {value: 3, from: manual}}\n"+
					"    topSkip: {value: {support: served}, from: manual}\n"))
			note(t, r)
			note(t, r)
			got := r.Fetch(t, "GET", logEntries)
			var page struct {
				Members []json.RawMessage
				Next    string `json:"Members@odata.nextLink"`
			}
			testkit.Must(t, json.Unmarshal(got.Body, &page))
			if len(page.Members) != 3 || page.Next != logEntries+"?$skip=3" {
				t.Fatalf("the first page holds %d members and links %q, want 3 and the page at 3", len(page.Members),
					page.Next)
			}
			second := r.Fetch(t, "GET", page.Next)
			var last struct {
				Members []json.RawMessage
				Next    string `json:"Members@odata.nextLink"`
			}
			if err := json.Unmarshal(second.Body, &last); err != nil || len(last.Members) != 1 || last.Next != "" ||
				!strings.Contains(string(last.Members[0]), logEntries+"/4") {
				t.Errorf("the second page = %d %.300q, want entry 4 alone and no link", second.Status, second.Body)
			}
		})
		t.Run("an expand and an only read the entries the log appended", func(t *testing.T) {
			r := logged(t, machines.Replace("families/levels.yaml", "defaults:\n",
				"defaults:\n  queries:\n    expand: {LogEntryCollection: {value: {levels: 1}, from: manual}}\n"+
					"    only: {value: {support: served}, from: manual}\n"))
			note(t, r)
			var expanded struct{ Members []entryRow }
			got := r.Fetch(t, "GET", logEntries+"?$expand=.")
			if err := json.Unmarshal(got.Body, &expanded); err != nil || len(expanded.Members) != 3 ||
				expanded.Members[2].Message != "Operator note" || expanded.Members[0].Message != "Captured entry one" {
				t.Errorf("the expanded log = %d %.400q, want both captured entries and the note", got.Status, got.Body)
			}
			if got := r.Fetch(t, "POST", clearLog, `{}`); got.Status/100 != 2 {
				t.Fatalf("ClearLog = %d, want done", got.Status)
			}
			note(t, r)
			var one entryRow
			got = r.Fetch(t, "GET", logEntries+"?only")
			if err := json.Unmarshal(got.Body, &one); err != nil || one.ID != "4" || one.Message != "Operator note" {
				t.Errorf("only of the log of one entry = %d %.300q, want entry 4", got.Status, got.Body)
			}
		})
		t.Run("a platform that states no log model appends nothing", func(t *testing.T) {
			r := logged(t, machines.Cut(bmcModel, "  event-log:\n", "stated:"))
			boardOut(t, r)
			wantEntries(t, r, "1", "2")
			adminWant(t, r.n, 400, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`,
				"no-log")
		})
	})
	t.Run("T-EVENT-002", func(t *testing.T) {
		t.Run("ClearLog by an allowed account empties the log and the next entry takes the next id", func(t *testing.T) {
			r := logged(t)
			note(t, r)
			if got := r.Fetch(t, "POST", clearLog, `{}`); got.Status/100 != 2 {
				t.Fatalf("ClearLog = %d %.300q, want done", got.Status, got.Body)
			}
			wantEntries(t, r)
			note(t, r)
			wantEntries(t, r, "4")
			if got := r.Fetch(t, "GET", logEntries+"/1"); got.Status != 404 {
				t.Errorf("GET of a cleared captured entry = %d, want 404", got.Status)
			}
		})
		t.Run("ClearLog by a read-only account is refused in the family's form and leaves the log", func(t *testing.T) {
			cfg := levelRig(t, "uplevels")
			reader := controller.Account{UserName: "log-reader", Password: "pw-reader-0123", RoleID: "ReadOnly"}
			cfg.Accounts = append(cfg.Accounts, reader)
			r := modelServed(t, cfg)
			r.Account = reader
			// The family's refusal of a reader's write, as it refuses one of another action.
			want := r.Fetch(t, "POST", levelsHost+"/Actions/ComputerSystem.Reset", `{"ResetType":"On"}`)
			if got := r.Fetch(t, "POST", clearLog, `{}`); got.Status != 403 || want.Status != 403 ||
				string(got.Body) != string(want.Body) {
				t.Errorf("ClearLog by a reader = %d %.300q, want 403 %.300q", got.Status, got.Body, want.Body)
			}
			r.Account = replayAccount
			wantEntries(t, r, "1", "2")
		})
		t.Run("a ClearLog body that sets anything is malformed and clears nothing", func(t *testing.T) {
			r := logged(t)
			if got := r.Fetch(t, "POST", clearLog, `{"Everything":true}`); got.Status != 400 {
				t.Errorf("ClearLog with a body = %d %.300q, want 400", got.Status, got.Body)
			}
			wantEntries(t, r, "1", "2")
		})
	})
	t.Run("T-EVENT-003", func(t *testing.T) {
		t.Run("past its capacity a ring drops its oldest", func(t *testing.T) {
			r := logged(t)
			for range 3 {
				note(t, r)
			}
			wantEntries(t, r, "2", "3", "4", "5")
		})
		t.Run("a log that stops when full appends nothing past its capacity", func(t *testing.T) {
			r := logged(t, stated("full: wrap", "full: stop"))
			note(t, r)
			note(t, r)
			adminWant(t, r.n, 409, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`,
				"not-logged")
			adminWant(t, r.n, 400, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"none"}`,
				"no-log-entry")
			adminWant(t, r.n, 400, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"none","entry":"note"}`,
				"no-log")
			wantEntries(t, r, "1", "2", "3", "4")
		})
	})
	t.Run("a restore gives back the log the snapshot held, and one whose log is not well formed is refused", func(t *testing.T) {
		r := logged(t)
		note(t, r)
		snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		note(t, r)
		bad := strings.Replace(snap, `"next":4`, `"next":3`, 1)
		if bad == snap {
			t.Fatal("the snapshot holds no log whose next id is 4")
		}
		if code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", bad); code/100 == 2 {
			t.Errorf("a restore of a log holding an id past its next = %d, want refused", code)
		}
		wantEntries(t, r, "1", "2", "3", "4")
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		wantEntries(t, r, "1", "2", "3")
		note(t, r)
		wantEntries(t, r, "1", "2", "3", "4")
		more := strings.Replace(snap, `"captured":2`, `"captured":9`, 1)
		if more == snap {
			t.Fatal("the snapshot holds no log that keeps its 2 captured entries")
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", more)
		wantEntries(t, r, "1", "2", "3") // no more captured entries than were captured
	})
	t.Run("a restore appends above every id the log holds, and a log the snapshot does not name holds what was captured",
		func(t *testing.T) {
			r := logged(t)
			snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
			low := strings.Replace(snap, `"next":3`, `"next":1`, 1)
			if low == snap {
				t.Fatal("the snapshot holds no log whose next id is 3")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", low)
			note(t, r)
			wantEntries(t, r, "1", "2", "3")
			other := strings.Replace(adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", ""), `"name":"sel"`,
				`"name":"other"`, 1)
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", other)
			wantEntries(t, r, "1", "2")
			note(t, r)
			wantEntries(t, r, "1", "2", "3")
		})
	t.Run("T-EVENT-004", func(t *testing.T) {
		// The model's firmwareClears is read from the level the controller restarts at.
		uplevel := func(t *testing.T, r *replay) {
			t.Helper()
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
				fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"pending","version":%q}`, "IMG-ALPHA-STD-L2.bin"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			r.clk.Advance(10 * time.Minute)
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Fatalf("the image is %s after it was realised, want L2's", got)
			}
		}
		t.Run("where the model says so the log is empty after the restart on new firmware", func(t *testing.T) {
			r := logged(t)
			note(t, r)
			cursor, _ := entriesOf(t, r)
			uplevel(t, r)
			if ids, _ := entriesOf(t, r); len(ids) != 1 || entryAt(t, r, "1").Message != "Controller reset" {
				t.Errorf("the log lists %q after the change, want the reset alone, none of cursor %q", ids, cursor)
			}
			if got := r.Fetch(t, "GET", logEntries+"/3"); got.Status != 404 {
				t.Errorf("GET of entry 3, held before the change, = %d, want 404", got.Status)
			}
			note(t, r)
			wantEntries(t, r, "1", "2")
		})
		t.Run("with nothing stated the log keeps what it held, appended entries too", func(t *testing.T) {
			r := logged(t, machines.Replace("platforms/uplevels/controllers/bmc/L2.yaml", "        firmwareClears: true\n", ""))
			note(t, r)
			uplevel(t, r)
			wantEntries(t, r, "1", "2", "3", "4")
			if e := entryAt(t, r, "3"); e.Message != "Operator note" {
				t.Errorf("entry 3 after the change is %+v, want the note kept", e)
			}
		})
		t.Run("a level whose model takes fewer entries keeps the newest of them", func(t *testing.T) {
			r := logged(t, machines.Replace("platforms/uplevels/controllers/bmc/L2.yaml", "        capacity: 4\n"+
				"        full: wrap\n        firmwareClears: true\n", "        capacity: 1\n        full: wrap\n"))
			note(t, r)
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			wantEntries(t, r, "4")
		})
		t.Run("a level whose model does not state an entry drops it", func(t *testing.T) {
			r := logged(t, machines.Replace("platforms/uplevels/controllers/bmc/L2.yaml",
				"          note: {entryType: Oem, severity: OK, message: Operator note}\n", ""),
				machines.Replace("platforms/uplevels/controllers/bmc/L2.yaml", "        firmwareClears: true\n", ""))
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			wantEntries(t, r, "1", "2")
		})
		t.Run("a level that grows no log serves it as captured, and takes the move", func(t *testing.T) {
			r := logged(t)
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
			wantEntries(t, r, "1", "2")
		})
		t.Run("a move that leaves the controller's own level keeps the log", func(t *testing.T) {
			r := logged(t, machines.Replace("platforms/uplevels/bundles/b2.yaml", "{bmc: L2}", "{bmc: L1}"))
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			wantEntries(t, r, "1", "2", "3")
		})
		t.Run("a reset on the same firmware keeps the log", func(t *testing.T) {
			r := logged(t)
			note(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			r.clk.Advance(10 * time.Minute)
			wantEntries(t, r, "1", "2", "3", "4")
			if e := entryAt(t, r, "4"); e.Message != "Controller reset" {
				t.Errorf("the reset's entry is %+v, want the controller's reset", e)
			}
		})
	})
	t.Run("a hold across an act that leaves AC takes nothing down: the stream and what waits for a destination go on",
		func(t *testing.T) {
			r := logged(t)
			d := newSink(t, func(n int) int {
				if n == 1 {
					return 503
				}
				return 204
			})
			subscribe(t, r, d.URL, "")
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			boardOut(t, r)
			nodetest.Within(t, d.got) // refused, its retry waiting on the node clock
			boardIn(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
			r.clk.Advance(30 * time.Second)
			for _, want := range []string{"Board removed", "Board reseated"} {
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != want {
					t.Errorf("after the hold the destination was sent %+v, want %q", p, want)
				}
			}
			note(t, r)
			for _, want := range []string{"Board removed", "Board reseated", "Operator note"} {
				if ev := nodetest.Within(t, s.events); !strings.Contains(ev, want) {
					t.Errorf("the stream sent %.300q, want %q", ev, want)
				}
			}
		})
	t.Run("a controller down logs and sends nothing of what happens meanwhile, and its reset once it is up", func(t *testing.T) {
		t.Run("while it boots", func(t *testing.T) {
			r := logged(t, bootStated)
			d := newSink(t, accepting)
			subscribe(t, r, d.URL, "")
			at := epoch.In(time.FixedZone("", 7200)).Format("2006-01-02T15:04:05-07:00")
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			boardOut(t, r)
			r.clk.Advance(bmcBoot)
			boardIn(t, r)
			wantEntries(t, r, "1", "2", "3", "4")
			if e := entryAt(t, r, "3"); e.Message != "Controller reset" || e.Created == at {
				t.Errorf("entry 3 is %+v, want the reset dated as its boot ended, not at %s", e, at)
			}
			for _, want := range []string{"Controller reset", "Board reseated"} {
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != want {
					t.Errorf("the destination was sent %+v, want the event of %q", p, want)
				}
			}
		})
		t.Run("what waits for a destination is dropped as it goes down", func(t *testing.T) {
			r := logged(t, bootStated)
			d := newSink(t, func(n int) int {
				if n == 1 {
					return 0
				}
				return 204
			})
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			nodetest.Within(t, d.got)
			boardIn(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			nodetest.Within(t, d.gone)
			r.clk.Advance(bmcBoot)
			if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Controller reset" {
				t.Errorf("once up the destination was sent %+v, want the reset, what waited dropped", p)
			}
		})
		t.Run("across an AC cycle", func(t *testing.T) {
			r := logged(t, bootStated)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
			d := newSink(t, func(n int) int {
				if n == 1 {
					return 503
				}
				return 204
			})
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			nodetest.Within(t, d.got)
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
			nodetest.Within(t, s.ended)
			r.clk.Advance(bmcBoot)
			if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Controller reset" {
				t.Errorf("after the cycle the destination was sent %+v, want the reset, the refused removal dropped", p)
			}
			ids, _ := entriesOf(t, r)
			var got []string
			for _, id := range ids {
				got = append(got, entryAt(t, r, id).Message)
			}
			if got = got[slices.Index(got, "Board removed")+1:]; !slices.Equal(got, []string{"Controller reset"}) {
				t.Errorf("the log appended %q across the cycle, want only the reset as it booted again", got)
			}
		})
		t.Run("without AC", func(t *testing.T) {
			r := logged(t, bootStated)
			d := newSink(t, accepting)
			subscribe(t, r, d.URL, "")
			// An act that could change AC but leaves it holds the controller only while it lasts.
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
			boardOut(t, r)
			if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board removed" {
				t.Errorf("after an act that left AC the destination was sent %+v, want the removal", p)
			}
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
			nodetest.Within(t, s.ended)
			r.clk.Advance(10 * time.Minute) // long past a boot, which it has no power for
			boardIn(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
			r.clk.Advance(bmcBoot)
			ids, _ := entriesOf(t, r)
			var got []string
			for _, id := range ids {
				got = append(got, entryAt(t, r, id).Message)
			}
			if got = got[slices.Index(got, "Board removed")+1:]; !slices.Equal(got, []string{"Controller reset"}) {
				t.Errorf("the log appended %q across the loss of AC, want the one reset as it booted again", got)
			}
		})
	})
}

// sink is a destination that takes events: each it is sent is put on got, and answered with the status answer gives
// for its count, from 1; a status of 0 holds the request until the test ends or its client goes.
type sink struct {
	*httptest.Server
	got    chan string
	gone   chan struct{} // a held request's client went
	mu     sync.Mutex
	n      int
	last   http.Header // the head of the request it was sent last
	answer func(n int) int
}

// head is the header name of the request the sink was sent last.
func (s *sink) head(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last.Get(name)
}

func newSink(t *testing.T, answer func(n int) int) *sink {
	t.Helper()
	return startedSink(t, answer, (*httptest.Server).Start)
}

// startedSink is a sink that start starts, over TLS or not.
func startedSink(t *testing.T, answer func(n int) int, start func(*httptest.Server)) *sink {
	t.Helper()
	s := &sink{got: make(chan string, 64), gone: make(chan struct{}, 64), answer: answer}
	release := make(chan struct{})
	s.Server = testkit.Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		s.mu.Lock()
		s.n++
		s.last = req.Header.Clone()
		status := s.answer(s.n)
		s.mu.Unlock()
		s.got <- string(b)
		if status == 0 {
			select {
			case <-req.Context().Done():
				s.gone <- struct{}{}
			case <-release:
			}
			return
		}
		w.WriteHeader(status)
	}))
	start(s.Server)
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(release) })
	return s
}

func accepting(int) int { return 204 }

// subscribe subscribes dest with ctx, and gives where the subscription is.
func subscribe(t *testing.T, r *replay, dest, ctx string) string {
	t.Helper()
	got := r.Fetch(t, "POST", subscriptions, fmt.Sprintf(`{"Destination":%q,"Protocol":"Redfish","Context":%q}`, dest, ctx))
	at, _ := wire.Get(got.Headers, "Location")
	if got.Status != 201 || !strings.HasPrefix(at, subscriptions+"/") {
		t.Fatalf("the subscription = %d %.300q at %q, want 201 and its place", got.Status, got.Body, at)
	}
	return at
}

// delivered is the event a destination is sent: its context, and of its one event the message and its entry.
type delivered struct {
	Type    string `json:"@odata.type"`
	ID      string `json:"Id"`
	Context string
	Events  []struct {
		EventID                   string `json:"EventId"`
		MessageID                 string `json:"MessageId"`
		EventType, EventTimestamp string
		Message, Severity         string
		MessageArgs               []string
		Origin                    struct {
			ID string `json:"@odata.id"`
		} `json:"OriginOfCondition"`
	}
}

func deliveredOf(t *testing.T, body string) delivered {
	t.Helper()
	var p delivered
	if err := json.Unmarshal([]byte(body), &p); err != nil || len(p.Events) != 1 {
		t.Fatalf("the destination was sent %.300q, want one event", body)
	}
	return p
}

func TestEventService(t *testing.T) {
	t.Run("T-EVENT-006", func(t *testing.T) {
		t.Run("a subscribed destination is sent each event in the family's form, and none once unsubscribed", func(t *testing.T) {
			r := logged(t)
			d := newSink(t, accepting)
			gone := subscribe(t, r, d.URL, "ctx-gone")
			subscribe(t, r, d.URL, "ctx-kept")
			boardOut(t, r)
			for range 2 {
				p := deliveredOf(t, nodetest.Within(t, d.got))
				if p.Type != "#Event.v1_7_0.Event" || p.Events[0].Message != "Board removed" ||
					p.Events[0].Severity != "Critical" || p.Events[0].Origin.ID != logEntries+"/3" {
					t.Errorf("the destination was sent %+v, want the removal's event", p)
				}
				if e := p.Events[0]; e.EventType != "Alert" || p.ID == "" || e.EventID != p.ID ||
					e.EventTimestamp != entryAt(t, r, "3").Created || e.MessageID != "Synth.1.0.PartRemoved" ||
					!slices.Equal(e.MessageArgs, []string{"board"}) {
					t.Errorf("the destination was sent %+v, want an alert of the event's id, the entry's date and its message", p)
				}
			}
			if ua, ct := d.head("User-Agent"), d.head("Content-Type"); ua != "Redfish-Event-Service" ||
				ct != "application/json" {
				t.Errorf("the push named User-Agent %q and Content-Type %q, want the service's own and JSON", ua, ct)
			}
			if got := r.Fetch(t, "DELETE", gone); got.Status/100 != 2 {
				t.Fatalf("DELETE %s = %d, want done", gone, got.Status)
			}
			if got := r.Fetch(t, "GET", gone); got.Status != 404 {
				t.Errorf("GET of the subscription deleted = %d, want 404", got.Status)
			}
			boardIn(t, r)
			boardOut(t, r)
			// The one kept is sent both events in order; the one deleted would have been sent the first with it.
			for _, want := range []string{"Board reseated", "Board removed"} {
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Context != "ctx-kept" || p.Events[0].Message != want {
					t.Errorf("the destination was sent %+v, want %q in the context kept", p, want)
				}
			}
		})
		t.Run("an https destination is sent events, its certificate not checked", func(t *testing.T) {
			r := logged(t)
			d := startedSink(t, accepting, (*httptest.Server).StartTLS)
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board removed" {
				t.Errorf("the destination was sent %+v, want the removal", p)
			}
		})
		t.Run("a refusing destination is tried again as the service states, and no more", func(t *testing.T) {
			r := logged(t)
			d := newSink(t, func(n int) int {
				if n <= 3 {
					return 500
				}
				return 204
			})
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			for try := 1; try <= 3; try++ {
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board removed" {
					t.Fatalf("try %d sent %+v, want the removal", try, p)
				}
				if try < 3 {
					r.clk.Advance(30 * time.Second) // the next try was due when this one started
				}
			}
			boardIn(t, r)
			if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board reseated" {
				t.Errorf("after the last try the destination was sent %+v, want the next event, the removal given up", p)
			}
		})
		t.Run("an unsubscribe ends a delivery its destination holds", func(t *testing.T) {
			r := logged(t)
			d := newSink(t, func(int) int { return 0 })
			at := subscribe(t, r, d.URL, "")
			boardOut(t, r)
			nodetest.Within(t, d.got)
			if got := r.Fetch(t, "DELETE", at); got.Status/100 != 2 {
				t.Fatalf("DELETE %s = %d, want done", at, got.Status)
			}
			nodetest.Within(t, d.gone)
		})
		t.Run("a silent destination holds up neither the controller nor another destination, and times out", func(t *testing.T) {
			r := logged(t)
			silent, other := newSink(t, func(n int) int {
				if n == 1 {
					return 0
				}
				return 204
			}), newSink(t, accepting)
			subscribe(t, r, silent.URL, "")
			subscribe(t, r, other.URL, "")
			boardOut(t, r)
			nodetest.Within(t, silent.got)
			nodetest.Within(t, other.got)
			if got := r.Fetch(t, "GET", levelsHost); got.Status != 200 {
				t.Errorf("GET %s while a destination is silent = %d, want 200", levelsHost, got.Status)
			}
			wantEntries(t, r, "1", "2", "3")
			r.clk.Advance(5 * time.Second)
			nodetest.Within(t, silent.gone)
			r.clk.Advance(25 * time.Second)
			if p := deliveredOf(t, nodetest.Within(t, silent.got)); p.Events[0].Message != "Board removed" {
				t.Errorf("the retry sent %+v, want the removal again", p)
			}
		})
		t.Run("a node that stops ends a delivery its destination holds", func(t *testing.T) {
			cfg := levelRig(t, "uplevels")
			n, err := cfg.New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			stop := nodetest.Serving(t, n)
			r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n}
			d := newSink(t, func(int) int { return 0 })
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			nodetest.Within(t, d.got)
			stop()
			nodetest.Within(t, d.gone)
		})
		t.Run("a subscription the service cannot take is refused in the family's form, and none is made", func(t *testing.T) {
			cfg := levelRig(t, "uplevels")
			reader := controller.Account{UserName: "event-reader", Password: "pw-reader-0123", RoleID: "ReadOnly"}
			cfg.Accounts = append(cfg.Accounts, reader)
			r := modelServed(t, cfg)
			for _, c := range []struct{ body, id string }{
				{`{"Protocol":"Redfish"}`, "PropertyMissing"},
				{`{"Destination":"ftp://example.invalid/x"}`, "PropertyValueFormatError"},
				{`{"Destination":"http://example.invalid/x","Protocol":"SNMPv2c"}`, "PropertyValueNotInList"},
				{`{"Destination":"http://example.invalid/x","Context":"` + strings.Repeat("c", 257) + `"}`,
					"PropertyValueFormatError"},
				{`{"Destination":7}`, "PropertyValueTypeError"},
				{`[]`, "MalformedJSON"},
			} {
				if got := r.Fetch(t, "POST", subscriptions, c.body); got.Status != 400 || messageID(got.Body) != c.id {
					t.Errorf("POST %.80s = %d %.300q, want 400 and %s", c.body, got.Status, got.Body, c.id)
				}
			}
			at := subscribe(t, r, "http://example.invalid/a", "")
			subscribe(t, r, "http://example.invalid/b", "")
			if got := r.Fetch(t, "POST", subscriptions, `{"Destination":"http://example.invalid/c"}`); got.Status/100 == 2 ||
				messageID(got.Body) == "" {
				t.Errorf("a subscription past the bound = %d %.300q, want the family's refusal", got.Status, got.Body)
			}
			r.Account = reader
			for _, c := range []struct{ method, path, body string }{
				{"POST", subscriptions, `{"Destination":"http://example.invalid/r"}`}, {"DELETE", at, ""},
			} {
				if got := r.Fetch(t, c.method, c.path, c.body); got.Status != 403 {
					t.Errorf("%s %s by a reader = %d, want 403", c.method, c.path, got.Status)
				}
			}
			r.Account = replayAccount
			var coll struct{ Members []json.RawMessage }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", subscriptions).Body, &coll))
			if len(coll.Members) != 2 {
				t.Errorf("the service lists %d subscriptions, want the 2 it took", len(coll.Members))
			}
		})
		t.Run("a subscription captured is listed, read and deleted as one, and no new one takes its id", func(t *testing.T) {
			const captured = subscriptions + "/7"
			r := logged(t, machines.Replace("machines/uplevels.yaml",
				"    collection: {type: EventDestinationCollection, name: Event Subscriptions}\n",
				"    collection: {type: EventDestinationCollection, name: Event Subscriptions, members: ["+captured+"]}\n"+
					"  - path: "+captured+"\n    style: bmc\n    allow: GET, DELETE\n    build: EventDestination\n"+
					"    version: v1_14_0\n"+
					"    body: {Name: Captured, Destination: http://192.0.2.1/events, Protocol: Redfish}\n"))
			listed := func(want ...string) {
				t.Helper()
				var coll struct {
					Members []struct {
						ID string `json:"@odata.id"`
					}
				}
				testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", subscriptions).Body, &coll))
				var ids []string
				for _, m := range coll.Members {
					ids = append(ids, m.ID)
				}
				if !slices.Equal(ids, want) {
					t.Errorf("the service lists %q, want %q", ids, want)
				}
			}
			listed(captured)
			if got := r.Fetch(t, "GET", captured); got.Status != 200 || !strings.Contains(string(got.Body), "Captured") {
				t.Errorf("GET of the subscription captured = %d %.200q, want it as captured", got.Status, got.Body)
			}
			made := subscribe(t, r, "http://example.invalid/a", "")
			if made != subscriptions+"/8" {
				t.Errorf("the subscription made is at %s, want the id after the captured one", made)
			}
			listed(captured, made)
			if got := r.Fetch(t, "DELETE", captured); got.Status/100 != 2 {
				t.Errorf("DELETE of the subscription captured = %d, want done", got.Status)
			}
			if got := r.Fetch(t, "GET", captured); got.Status != 404 {
				t.Errorf("GET of the subscription captured once deleted = %d, want 404", got.Status)
			}
			listed(made)
		})
		t.Run("a BMC put in place of the captured one has none of the captured subscriptions, also as the baseline's",
			func(t *testing.T) {
				const captured = subscriptions + "/7"
				served := func() *replay {
					return logged(t, machines.Replace("machines/uplevels.yaml",
						"    collection: {type: EventDestinationCollection, name: Event Subscriptions}\n",
						"    collection: {type: EventDestinationCollection, name: Event Subscriptions, "+
							"members: ["+captured+"]}\n"+
							"  - path: "+captured+"\n    style: bmc\n    allow: GET, DELETE\n    build: EventDestination\n"+
							"    version: v1_14_0\n"+
							"    body: {Name: Captured, Destination: http://192.0.2.1/events, Protocol: Redfish}\n"))
				}
				r := served()
				does := func(r *replay, call, body string) {
					t.Helper()
					adminWant(t, r.n, 204, "POST", "/admin/v1/"+call, body)
					r.clk.Advance(time.Hour)
				}
				is := func(what string, r *replay, status int) {
					t.Helper()
					if got := r.Fetch(t, "GET", captured); got.Status != status {
						t.Errorf("%s: GET of the captured subscription = %d, want %d", what, got.Status, status)
					}
				}
				first := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
				does(r, "machine/baseline", `{}`)
				does(r, "controller/reset", `{"controller":"bmc"}`)
				is("the captured one, as the baseline's", r, 200)
				does(r, "machine/replace", `{"component":"bmc","serial":"SYN-BMC-0002"}`)
				is("another", r, 404)
				does(r, "machine/baseline", `{"again":true}`)
				does(r, "controller/reset", `{"controller":"bmc"}`)
				is("another, reset as the baseline's", r, 404)
				snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
				again := served()
				for what, x := range map[string]*replay{"in this run": r, "in another": again} {
					does(x, "restore", first)
					is("the captured one, restored "+what, x, 200)
					does(x, "restore", snap)
					is("another, restored "+what, x, 404)
					does(x, "machine/reseat", `{"component":"bmc"}`)
					is("another, reseated after it "+what, x, 404)
					does(x, "level", `{"bundle":"b2"}`)
					is("another, at another level "+what, x, 404)
				}
				does(r, "machine/replace", `{"component":"bmc","serial":"SYN-BMC-0003"}`)
				does(r, "machine/replace", `{"component":"bmc","serial":"SYN-BMC-0002"}`)
				is("the baseline's, back again", r, 404)
			})
		t.Run("a restore ends the subscriptions and the streams", func(t *testing.T) {
			r := logged(t)
			snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
			at := subscribe(t, r, "http://example.invalid/a", "")
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			nodetest.Within(t, s.ended)
			if got := r.Fetch(t, "GET", at); got.Status != 404 {
				t.Errorf("GET of a subscription after the restore = %d, want 404", got.Status)
			}
		})
		t.Run("subscriptions are kept across a move to another level, the ids they and their events take going on",
			func(t *testing.T) {
				d := newSink(t, accepting)
				took := takes(t, d)
				r := logged(t)
				subscribe(t, r, d.URL, "kept")
				boardOut(t, r)
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.ID != "1" {
					t.Errorf("the first event is %+v, want id 1", p)
				}
				nodetest.Within(t, took)
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				boardIn(t, r)
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Context != "kept" || p.ID != "2" {
					t.Errorf("after the move the destination was sent %+v, want its context and the next id", p)
				}
				if at := subscribe(t, r, "http://example.invalid/b", ""); at != subscriptions+"/2" {
					t.Errorf("the subscription made after the move is at %s, want the next id", at)
				}
			})
		t.Run("events waiting for a destination are carried across a move to another level", func(t *testing.T) {
			r := logged(t)
			d := newSink(t, func(n int) int {
				if n == 1 {
					return 0
				}
				return 204
			})
			subscribe(t, r, d.URL, "")
			boardOut(t, r)
			nodetest.Within(t, d.got)
			boardIn(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			for _, want := range []string{"Board removed", "Board reseated"} {
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != want {
					t.Errorf("after the move the destination was sent %+v, want %q", p, want)
				}
			}
		})
		t.Run("each level lists the subscriptions of its own capture, less those deleted and those a client's took the id of",
			func(t *testing.T) {
				coll := func(when string, ids ...string) string {
					var at, out []string
					for _, id := range ids {
						at = append(at, subscriptions+"/"+id)
						out = append(out, "  - path: "+subscriptions+"/"+id+"\n    when: ["+when+"]\n    style: bmc\n"+
							"    allow: GET, DELETE\n    build: EventDestination\n    version: v1_14_0\n"+
							"    body: {Name: Captured, Destination: http://192.0.2.1/events, Protocol: Redfish}\n")
					}
					return "  - path: " + subscriptions + "\n    when: [" + when + "]\n    style: bmc\n    allow: GET, POST\n" +
						"    collection: {type: EventDestinationCollection, name: Event Subscriptions, members: [" +
						strings.Join(at, ", ") + "]}\n" + strings.Join(out, "")
				}
				r := logged(t, machines.Replace("machines/uplevels.yaml",
					"  - path: "+subscriptions+"\n    style: bmc\n    allow: GET, POST\n"+
						"    collection: {type: EventDestinationCollection, name: Event Subscriptions}\n",
					coll(`"!l2"`, "7")+coll("l2", "8", "9")))
				holds := func(when string, want ...string) {
					t.Helper()
					var got struct {
						Members []struct {
							ID string `json:"@odata.id"`
						}
					}
					testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", subscriptions).Body, &got))
					var ids []string
					for _, m := range got.Members {
						ids = append(ids, strings.TrimPrefix(m.ID, subscriptions+"/"))
					}
					if !slices.Equal(ids, want) {
						t.Errorf("%s the service lists %q, want %q", when, ids, want)
					}
					for _, id := range []string{"7", "8", "9"} {
						status := 404
						if slices.Contains(want, id) {
							status = 200
						}
						if got := r.Fetch(t, "GET", subscriptions+"/"+id); got.Status != status {
							t.Errorf("%s GET of subscription %s = %d, want %d", when, id, got.Status, status)
						}
					}
				}
				move := func(bundle string) {
					t.Helper()
					adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
				}
				holds("at first", "7")
				made := subscribe(t, r, "http://example.invalid/a", "")
				holds("once subscribed", "7", "8")
				move("b2")
				holds("at b2", "9", "8")
				if got := r.Fetch(t, "GET", made); !strings.Contains(string(got.Body), "http://example.invalid/a") {
					t.Errorf("GET %s = %.300q, want the client's subscription, not the captured one", made, got.Body)
				}
				if at := subscribe(t, r, "http://example.invalid/b", ""); at != subscriptions+"/10" {
					t.Errorf("the subscription made at b2 is at %s, want an id past its captured ones", at)
				}
				for _, id := range []string{"10", "9", "8"} {
					if got := r.Fetch(t, "DELETE", subscriptions+"/"+id); got.Status/100 != 2 {
						t.Errorf("DELETE of subscription %s = %d, want done", id, got.Status)
					}
				}
				holds("once all are deleted")
				move("b1")
				holds("back at b1", "7")
				move("b2")
				holds("back at b2")
			})
	})
	t.Run("T-EVENT-007", func(t *testing.T) {
		t.Run("each event arrives on the stream", func(t *testing.T) {
			r := logged(t)
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			boardOut(t, r)
			boardIn(t, r)
			if s.kind != "text/event-stream" {
				t.Errorf("the stream is of %q, want text/event-stream", s.kind)
			}
			for i, want := range []string{"Board removed", "Board reseated"} {
				if ev := nodetest.Within(t, s.events); !strings.Contains(ev, `"Message":"`+want+`"`) ||
					!strings.HasPrefix(ev, fmt.Sprintf("id: %d\ndata: {", i+1)) {
					t.Errorf("the stream sent %.300q, want event %d, of %q", ev, i+1, want)
				}
			}
		})
		t.Run("the stream is at its path in either slash form, and refused to a client of no account", func(t *testing.T) {
			r := logged(t)
			nodetest.Within(t, streamAt(t, r, eventStream+"/").open)
			r.Account = controller.Account{}
			if got := r.Fetch(t, "GET", eventStream); got.Status != 401 {
				t.Errorf("the stream with no credentials = %d, want 401", got.Status)
			}
		})
		t.Run("a client that sent bytes once its stream opened and then went frees its place", func(t *testing.T) {
			r := logged(t)
			conn, br := raw(t, r.n)
			testkit.Must(t, wire.WriteRequestHead(conn, r.Request("GET", eventStream, nil)))
			if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, " 200 ") {
				t.Fatalf("the stream answered %q, %v; want 200", line, err)
			}
			_, err := conn.Write([]byte("more"))
			testkit.Must(t, err)
			testkit.Must(t, conn.Close())
			freed(t, r)
		})
		t.Run("a dropped client ends its stream, which frees its place", func(t *testing.T) {
			r := logged(t)
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			if got := r.Fetch(t, "GET", eventStream); got.Status != 503 {
				t.Fatalf("a stream past the bound = %d, want 503", got.Status)
			}
			s.drop()
			nodetest.Within(t, s.ended)
			freed(t, r)
		})
		t.Run("a move to another level ends every stream", func(t *testing.T) {
			r := logged(t)
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			nodetest.Within(t, s.ended)
			again := streamAt(t, r, eventStream)
			select {
			case <-again.open:
			case <-again.ended:
				t.Fatal("the place of a stream the move ended was not freed")
			}
		})
		t.Run("a node that stops ends every stream", func(t *testing.T) {
			cfg := levelRig(t, "uplevels")
			n, err := cfg.New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			stop := nodetest.Serving(t, n)
			s := streamAt(t, &replay{Replay: nodetest.Replay{Account: replayAccount}, n: n}, eventStream)
			nodetest.Within(t, s.open)
			stop()
			nodetest.Within(t, s.ended)
		})
		t.Run("a controller reset ends every stream", func(t *testing.T) {
			r := logged(t)
			s := streamAt(t, r, eventStream)
			nodetest.Within(t, s.open)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			nodetest.Within(t, s.ended)
			if s.err != nil {
				t.Errorf("the stream ended as %v, want a clean end", s.err)
			}
		})
	})
}

// freed waits for the only stream's place to be free again, which happens once the view sees its client went: no event
// says so, so it asks until a stream opens, within the failsafe.
func freed(t *testing.T, r *replay) {
	t.Helper()
	for deadline := time.Now().Add(failsafe); ; {
		again := streamAt(t, r, eventStream)
		select {
		case <-again.open:
			return
		case <-again.ended:
		}
		if time.Now().After(deadline) {
			t.Fatal("no stream was taken once the client of the only one went")
		}
	}
}

// messageID is the MessageId of the first message of a Redfish error body, "" for none.
func messageID(body []byte) string {
	var e struct {
		Error struct {
			Info []struct {
				MessageID string `json:"MessageId"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Error.Info) == 0 {
		return ""
	}
	id := e.Error.Info[0].MessageID
	return id[strings.LastIndexByte(id, '.')+1:]
}

// stream is a client of the event stream: open once its head is read, each event as it comes, and ended once its body
// ends.
type stream struct {
	open   chan struct{}
	events chan string
	ended  chan struct{}
	drop   context.CancelFunc
	kind   string // the Content-Type of its head, once open
	err    error  // how the client's read ended, once ended
}

func streamAt(t *testing.T, r *replay, path string) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{open: make(chan struct{}), events: make(chan string, 16), ended: make(chan struct{}), drop: cancel}
	c := wireClient(t, r.n.RedfishAddr().String())
	t.Cleanup(func() {
		cancel()
		nodetest.Within(t, s.ended) // before the client closes, which its stream still uses
	})
	go func() {
		defer close(s.ended)
		_, _, s.err = c.Do(ctx, r.Request("GET", path, nil), func(resp *wire.Response, b io.Reader) error {
			if resp.Status != 200 {
				return nil
			}
			s.kind, _ = wire.Get(resp.Headers, "Content-Type")
			close(s.open)
			sc := bufio.NewScanner(b)
			var ev strings.Builder
			for sc.Scan() {
				if sc.Text() == "" {
					s.events <- ev.String()
					ev.Reset()
					continue
				}
				ev.WriteString(sc.Text() + "\n")
			}
			return sc.Err()
		})
	}()
	return s
}

func TestFactoryDefaultEvents(t *testing.T) {
	r := logged(t)
	at := subscribe(t, r, "http://example.invalid/a", "")
	note(t, r)
	before, _ := entriesOf(t, r)
	bmcReset(t, r.n)
	bmcBooted(t, r)
	if got := r.Fetch(t, "GET", at); got.Status != 200 {
		t.Errorf("a subscription after a reset = %d, want 200", got.Status)
	}
	bmcDefaulted(t, r.n)
	bmcBooted(t, r)
	if got := r.Fetch(t, "GET", at); got.Status != 404 {
		t.Errorf("a subscription after a factory default = %d, want 404", got.Status)
	}
	if after, _ := entriesOf(t, r); !slices.Contains(after, before[len(before)-1]) {
		t.Errorf("the log lists %v after a factory default, want the last of %v still there", after, before)
	}
	d := newSink(t, accepting)
	if again := subscribe(t, r, d.URL, "again"); again == at {
		t.Errorf("a new subscription has the place %s of the one dropped", again)
	}
	note(t, r)
	if got := deliveredOf(t, nodetest.Within(t, d.got)); got.Context != "again" {
		t.Errorf("the new subscription is sent %+v, want its own context", got)
	}
}
