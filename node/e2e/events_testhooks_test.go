// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

func TestEventsAcrossLives(t *testing.T) {
	t.Run("an event the destination took as the node moves to another level is not sent again", func(t *testing.T) {
		r := logged(t)
		d := newSink(t, accepting)
		subscribe(t, r, d.URL, "")
		moved := make(chan int, 1)
		var once sync.Once
		t.Cleanup(controller.OnPosted(d.URL, func(ctx context.Context, _ bool) {
			once.Do(func() {
				go func() {
					code, _, _ := nodetest.AdminSent(r.n, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
					moved <- code
				}()
				<-ctx.Done() // the move has ended the push, which has yet to look at what came of it
			})
		}))
		boardOut(t, r)
		if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board removed" {
			t.Fatalf("the destination was sent %+v, want the removal", p)
		}
		if code := nodetest.Within(t, moved); code != 204 {
			t.Fatalf("the move = %d, want 204", code)
		}
		boardIn(t, r)
		if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board reseated" {
			t.Errorf("after the move the destination was sent %+v, want the next event: the one it took was sent again", p)
		}
	})
	t.Run("a restore's install appends nothing to the logs before they take the state it restores", func(t *testing.T) {
		r := logged(t)
		snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		boardOut(t, r)
		sim := r.n.Sim()
		var during []int
		faulting(t, func(_ int, unit string) {
			if unit == "installed" {
				for _, e := range sim.Save().Logs[0].Entries {
					during = append(during, e.ID)
				}
			}
		})
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		if !slices.Equal(during, []int{3}) {
			t.Errorf("between the install and the logs' taking of the state the log appended %v, want the removal alone",
				during)
		}
		wantEntries(t, r, "1", "2")
	})
	t.Run("what the machine does while the controller is held across an act that leaves AC is logged", func(t *testing.T) {
		r := logged(t)
		d := newSink(t, accepting)
		subscribe(t, r, d.URL, "")
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
		faulting(t, func(_ int, unit string) {
			if unit == "hold" {
				r.clk.Advance(10 * time.Minute) // past the button's power-off
			}
		})
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
		// Sent before anything reads the log, which would take the machine's events itself.
		if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Host powered off" {
			t.Errorf("once released the destination was sent %+v, want the host going off", p)
		}
		ids, _ := entriesOf(t, r)
		if e := entryAt(t, r, ids[len(ids)-1]); e.Message != "Host powered off" {
			t.Errorf("the log's last entry is %+v, want the host going off while the controller was held", e)
		}
	})
	t.Run("a restart after a panic ends the subscriptions", func(t *testing.T) {
		cfg := levelRig(t, "uplevels")
		cfg.Index = 98
		r := modelServed(t, cfg)
		at := subscribe(t, r, "http://example.invalid/a", "")
		panicsOnce(t, 98, "admin")
		_, _, _ = nodetest.AdminSent(r.n, "POST", "/admin/v1/machine/remove", `{"component":"board"}`)
		nodetest.ServingAgain(t, r.n.RedfishAddr().String())
		if got := r.Fetch(t, "GET", at); got.Status != 404 {
			t.Errorf("GET of a subscription after the restart = %d, want 404", got.Status)
		}
	})
	t.Run("a relayed controller's crash ends what follows the machine for it, and its revival follows anew", func(t *testing.T) {
		r := relayLogged(t)
		old, revived := newSink(t, accepting), newSink(t, accepting)
		subscribeAt(t, r, boardSubs, old.URL)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"psu2"}`)
		if p := deliveredOf(t, nodetest.Within(t, old.got)); p.Events[0].Message != "PSU out" {
			t.Fatalf("the relayed controller sent %+v, want the removal", p)
		}
		var armed atomic.Bool
		faulting(t, func(_ int, unit string) {
			if unit == "satellite" && armed.CompareAndSwap(true, false) {
				panic("the relayed controller, mid-request")
			}
		})
		armed.Store(true)
		if got := r.Fetch(t, "GET", boardMgr); got.Status != 503 {
			t.Fatalf("the request the relayed controller panicked in = %d, want 503", got.Status)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"psu2"}`)
		adminWant(t, r.n, 409, "POST", "/admin/v1/controller/log", `{"controller":"satellite","log":"sel","entry":"psu-in"}`,
			"not-logged")
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"satellite"}`)
		r.clk.Advance(10 * time.Minute)
		subscribeAt(t, r, boardSubs, revived.URL)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"psu2"}`)
		if p := deliveredOf(t, nodetest.Within(t, revived.got)); p.Events[0].Message != "PSU out" {
			t.Errorf("the revived controller sent %+v, want the second removal", p)
		}
		// The reseat while it was down is no entry of it: the crashed controller took no event after its crash.
		if got := entriesAt(t, r, boardSEL+"/Entries"); !slices.Equal(got, []string{boardSEL + "/Entries/1",
			boardSEL + "/Entries/2"}) {
			t.Errorf("the revived controller's log lists %q, want the two removals alone", got)
		}
	})
}

const (
	boardMgr    = "/redfish/v1/Managers/Board_0"
	boardSEL    = boardMgr + "/LogServices/SEL"
	boardEvents = boardMgr + "/EventService"
	boardSubs   = boardEvents + "/Subscriptions"
)

// relayLogged serves the relay machine, its relayed controller with an event log and an event service.
func relayLogged(t *testing.T) *replay {
	t.Helper()
	return modelServed(t, levelRig(t, "relay", machines.Replace("machines/relay.yaml",
		"    body: {Name: Board_0, ManagerType: BMC, FirmwareVersion: SAT-L1}\n",
		"    body: {Name: Board_0, ManagerType: BMC, FirmwareVersion: SAT-L1, Oem: {Synthetic: {Log: {\"@odata.id\": "+
			boardSEL+"}, Events: {\"@odata.id\": "+boardEvents+"}}}}\n"+
			relayed(boardSEL, "LogService", "{Name: SEL, Entries: {\"@odata.id\": "+boardSEL+"/Entries}}")+
			"  - when: [\"!early\"]\n    path: "+boardSEL+"/Entries\n    style: relay\n    allow: GET\n"+
			"    collection: {type: LogEntryCollection, name: Entries}\n"+
			relayed(boardEvents, "EventService", "{Name: Events, DeliveryRetryAttempts: 0, DeliveryRetryIntervalSeconds: 30, "+
				"Subscriptions: {\"@odata.id\": "+boardSubs+"}}")+
			"  - when: [\"!early\"]\n    path: "+boardSubs+"\n    style: relay\n    allow: GET, POST\n"+
			"    collection: {type: EventDestinationCollection, name: Subscriptions}\n"),
		machines.Replace("platforms/relay/hardware.yaml", "statechart:\n", "alarms:\n"+
			"  psu-out: {when: {key: \"f:psu2.absent\"}, log: [{in: sel, entry: psu-out, clear: psu-in}]}\nstatechart:\n"),
		machines.Replace("platforms/relay/controllers/satellite/L1.yaml", "capabilities:\n", "capabilities:\n"+
			"  event-log:\n    logs:\n      sel:\n        service: "+boardSEL+"\n        capacity: 8\n        full: wrap\n"+
			"        entries:\n"+
			"          psu-out: {entryType: Event, severity: Warning, "+
			"message: PSU out}\n"+
			"          psu-in: {entryType: Event, severity: OK, "+
			"message: PSU in}\n"+
			"  event-service: {service: "+boardEvents+", subscriptions: 2, streams: 1, timeout: 5s}\n")))
}

// relayed is a resource of the relayed controller of the relay machine at path, of type build, with body.
func relayed(path, build, body string) string {
	return fmt.Sprintf("  - when: [\"!early\"]\n    path: %s\n    style: relay\n    allow: GET\n    build: %s\n"+
		"    version: v1_9_0\n    body: %s\n", path, build, body)
}

// subscribeAt subscribes dest at the subscriptions at path.
func subscribeAt(t *testing.T, r *replay, path, dest string) {
	t.Helper()
	if got := r.Fetch(t, "POST", path, fmt.Sprintf(`{"Destination":%q}`, dest)); got.Status != 201 {
		t.Fatalf("the subscription at %s = %d %.300q, want 201", path, got.Status, got.Body)
	}
}

// entriesAt are the members the log entries at path list.
func entriesAt(t *testing.T, r *replay, path string) []string {
	t.Helper()
	got := r.Fetch(t, "GET", path)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d %.300q, want 200", path, got.Status, got.Body)
	}
	var ids []string
	for _, part := range strings.Split(string(got.Body), `"@odata.id":"`)[1:] {
		if id := part[:strings.IndexByte(part, '"')]; strings.HasPrefix(id, path+"/") {
			ids = append(ids, id)
		}
	}
	return ids
}
