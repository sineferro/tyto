// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// stops holds node 1 the first time it enters each unit named, until the test lets it go: at is closed once it is held
// there. Whatever is still held is let go when the test ends.
type stops struct {
	at  map[string]chan struct{}
	let map[string]func()
}

func stopping(t *testing.T, units ...string) stops {
	t.Helper()
	s := stops{at: map[string]chan struct{}{}, let: map[string]func(){}}
	gates, taken := map[string]chan struct{}{}, map[string]*atomic.Bool{}
	for _, u := range units {
		gate := make(chan struct{})
		s.at[u], gates[u], taken[u], s.let[u] = make(chan struct{}), gate, &atomic.Bool{}, sync.OnceFunc(func() { close(gate) })
	}
	faulting(t, func(node int, u string) {
		if gate, ok := gates[u]; ok && node == 1 && taken[u].CompareAndSwap(false, true) {
			close(s.at[u])
			<-gate
		}
	})
	t.Cleanup(s.letAll)
	return s
}

func (s stops) letAll() {
	for _, let := range s.let {
		let()
	}
}

// draining waits for the level s holds to wait for the requests under way, and fails the test where it moved the node
// first.
func (s stops) draining(t *testing.T) {
	t.Helper()
	select {
	case <-s.at["drain"]:
	case <-s.at["left"]:
		t.Error("the act moved the node with a request under way")
	case <-time.After(failsafe):
		t.Fatal("the act neither waited for the requests under way nor moved the node")
	}
}

// later sends method on path with body, on a connection of its own, and gives the status it was answered: 0 for none.
func (r *replay) later(t *testing.T, method, path string, body ...string) <-chan int {
	t.Helper()
	c, req := wireClient(t, r.n.RedfishAddr().String()), r.request(method, path, r.extra, body...)
	req.Once = true
	got := make(chan int, 1)
	go func() {
		resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
			_, err := io.Copy(io.Discard, b)
			return err
		})
		if err != nil {
			got <- 0
			return
		}
		got <- resp.Status
	}()
	return got
}

func TestLevelHooks(t *testing.T) {
	t.Run("T-MODEL-321", func(t *testing.T) {
		t.Run("a restart after a level is at that level, and the level itself is no failure", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			addr := r.n.RedfishAddr().String()
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if f := r.n.Validity().Failures; len(f) != 0 {
				t.Fatalf("the level listed failures %+v", f)
			}
			panicsOnce(t, 1, "redfish")
			tried(t, addr, systemsAt)
			servingAgain(t, addr)
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("after a restart the image is %s, want the level the node was moved to", got)
			}
			if f := r.n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindPanic {
				t.Errorf("the failures are %+v, want the one panic", f)
			}
		})
		t.Run("the failures and the unmodelled writes made before a level stay listed", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			panicsOnce(t, 1, "redfish")
			tried(t, r.n.RedfishAddr().String(), systemsAt)
			servingAgain(t, r.n.RedfishAddr().String())
			if got := r.fetch(t, "POST", levelsHost, `{}`); got.Status/100 == 2 {
				t.Fatalf("an unmodelled POST = %d, want refused", got.Status)
			}
			row := controller.Unmodelled{Method: "POST", Path: levelsHost, Count: 1}
			if rows, _ := unmodelledOf(t, r.n); !slices.Equal(rows, []controller.Unmodelled{row}) {
				t.Fatalf("the unmodelled writes before the level are %+v, want %+v", rows, row)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if f := r.n.Validity().Failures; len(f) != 1 {
				t.Errorf("the failures after the level are %+v, want the one before it", f)
			}
			if rows, _ := unmodelledOf(t, r.n); !slices.Equal(rows, []controller.Unmodelled{row}) {
				t.Errorf("the unmodelled writes after the level are %+v, want %+v", rows, row)
			}
		})
		t.Run("each life after a level, and after a restart past it, hands out sessions of its own", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			addr := r.n.RedfishAddr().String()
			tokens := []string{loginAt(t, addr, replayAccount)}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			tokens = append(tokens, loginAt(t, addr, replayAccount))
			panicsOnce(t, 1, "redfish")
			tried(t, addr, systemsAt)
			servingAgain(t, addr)
			tokens = append(tokens, loginAt(t, addr, replayAccount))
			if distinct := slices.Compact(slices.Sorted(slices.Values(tokens))); len(distinct) != len(tokens) {
				t.Errorf("the first sessions of the three lives share a token: %d distinct of %d", len(distinct), len(tokens))
			}
		})
		t.Run("a snapshot that cannot be taken fails the level, and the node is as it was", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			failSnapshots(true)
			t.Cleanup(func() { failSnapshots(false) })
			adminWant(t, r.n, 500, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			failSnapshots(false)
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L1.bin" {
				t.Errorf("after the failed act the image is %s, want L1", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		})
		t.Run("a failed level leaves no machine running behind it", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			failSnapshots(true)
			t.Cleanup(func() { failSnapshots(false) })
			adminWant(t, r.n, 500, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			before := runtime.NumGoroutine()
			for range 40 {
				adminWant(t, r.n, 500, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			}
			if after := runtime.NumGoroutine(); after-before > 10 {
				t.Errorf("%d goroutines after 40 failed levels, %d before: a machine was left running", after, before)
			}
		})
		t.Run("a node shut down before a level under way takes its state leaves no machine running, and moves no more",
			func(t *testing.T) {
				cfg := levelsRig(t)
				to := cfg.Level
				entered, resolve := make(chan struct{}), make(chan struct{})
				enter := sync.OnceFunc(func() { close(entered) })
				cfg.Level = func(bundle string) (*admission.Resolved, error) {
					enter()
					<-resolve
					return to(bundle)
				}
				n, err := cfg.New(t, clock.NewDriven(epoch))
				testkit.Must(t, err)
				ctx, cancel := context.WithCancel(context.Background())
				served := make(chan error, 1)
				go func() { served <- n.Serve(ctx) }()
				moved := make(chan error, 1)
				go func() { moved <- n.level("b2") }()
				nodetest.Within(t, entered)
				s := stopping(t, "shutdown")
				cancel()
				nodetest.Within(t, s.at["shutdown"])
				close(resolve)
				s.letAll()
				testkit.Must(t, nodetest.Within(t, served))
				if err := nodetest.Within(t, moved); !errors.Is(err, operator.ErrUnavailable) {
					t.Errorf("the level under way = %v, want it refused as the node's failure", err)
				}
				if _, more, _ := n.modelNow().m.Events(0); more != nil {
					t.Error("the node's machine runs after the node was shut down")
				}
				if err := n.level("b2"); err == nil {
					t.Error("a node shut down was moved to another level")
				}
			})
		t.Run("a node shut down while a level takes its state stops once the level has moved it", func(t *testing.T) {
			n, err := levelsRig(t).New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			s := stopping(t, "sockets-made", "saved")
			served := make(chan error, 1)
			go func() { served <- n.Serve(ctx) }()
			// A move that took the state before the node served would hold off its start, not its stop.
			nodetest.Within(t, s.at["sockets-made"])
			s.let["sockets-made"]()
			moved := make(chan error, 1)
			go func() { moved <- n.level("b2") }()
			nodetest.Within(t, s.at["saved"])
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				cancel()
				if err := <-served; err != nil {
					t.Errorf("the node served = %v", err)
				}
			}()
			if !parked(t, stopped, "node.(*Node).stop") {
				t.Error("the node shut down while the level held its state")
			}
			s.letAll()
			nodetest.Within(t, stopped)
			testkit.Must(t, nodetest.Within(t, moved))
			if _, more, _ := n.modelNow().m.Events(0); more != nil {
				t.Error("the node's machine runs after the node was shut down")
			}
		})
	})
}

// A panic while a move takes the state over is the node's crash: the node restarts, serves and answers its operator.
func TestLevelPanic(t *testing.T) {
	r := modelServed(t, levelsRig(t))
	panicsOnce(t, 1, "swapping")
	if got := nodetest.Within(t, levelLater(r.n, "b2")); got == 204 {
		t.Error("the move that panicked was answered as made")
	}
	servingAgain(t, r.n.RedfishAddr().String())
	operable(t, r.n)
}

func TestLevelRestart(t *testing.T) {
	t.Run("T-MODEL-335", func(t *testing.T) {
		t.Run("a move asked between a crash and the restart is refused at once, never waiting on the crashed requests",
			func(t *testing.T) {
				r := modelServed(t, levelsRig(t))
				restarting, let, drained := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var panicked, held, drains atomic.Bool
				faulting(t, func(node int, unit string) {
					switch {
					case node != 1:
					case unit == "redfish" && panicked.CompareAndSwap(false, true):
						panic("a bug in the redfish")
					case unit == "restart" && held.CompareAndSwap(false, true):
						close(restarting)
						<-let
					case unit == "drain" && drains.CompareAndSwap(false, true):
						close(drained)
						<-let
					}
				})
				defer close(let)
				if got := nodetest.Within(t, r.later(t, "GET", "/redfish/v1")); got != 0 {
					t.Errorf("the read whose answer panicked = %d, want none", got)
				}
				nodetest.Within(t, restarting)
				acted := levelLater(r.n, "b2")
				select {
				case got := <-acted:
					if got != 500 {
						t.Errorf("the act = %d, want 500", got)
					}
				case <-drained:
					t.Error("the act waited for the requests of a life that crashed")
				case <-time.After(failsafe):
					t.Error("the act never answered: the node hangs")
				}
			})
		t.Run("a restart while a move waits for the requests under way refuses the move, the node serving", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			held, let, draining := make(chan struct{}), make(chan struct{}), make(chan struct{})
			ended, letEnded := make(chan struct{}), make(chan struct{})
			var once, drained, crashed atomic.Bool
			faulting(t, func(node int, unit string) {
				switch {
				case node != 1:
				case unit == "redfish" && once.CompareAndSwap(false, true):
					close(held)
					<-let
					panic("a bug in the redfish")
				case unit == "drain" && drained.CompareAndSwap(false, true):
					close(draining)
				case unit == "ended" && crashed.CompareAndSwap(false, true):
					close(ended)
					<-letEnded
				}
			})
			free, freeEnded := sync.OnceFunc(func() { close(let) }), sync.OnceFunc(func() { close(letEnded) })
			defer freeEnded()
			defer free()
			under := r.later(t, "GET", "/redfish/v1")
			nodetest.Within(t, held)
			r.n.mu.Lock()
			life := r.n.life
			r.n.mu.Unlock()
			done := make(chan struct{})
			var got int
			go func() {
				defer close(done)
				got = <-levelLater(r.n, "b2")
			}()
			nodetest.Within(t, draining)
			free()
			nodetest.Within(t, ended)
			if life.ctx.Err() == nil || !waiting(t, done, "[chan receive", "node.(*barrier).close") {
				t.Error("the act went on before the life that crashed stopped taking connections")
			}
			freeEnded()
			if got := nodetest.Within(t, under); got != 0 {
				t.Errorf("the read whose answer panicked = %d, want none", got)
			}
			if nodetest.Within(t, done); got != 500 {
				t.Errorf("the act a restart overtook = %d, want 500", got)
			}
			if got := r.fetch(t, "GET", levelsImage); got.Status != 200 || !strings.Contains(string(got.Body), "L1") {
				t.Errorf("after the refused act the image reads %d %.100s, want the old level's", got.Status, got.Body)
			}
		})
	})
}

// nearLogged is the pair machine at levels, its near controller growing a log of its own that takes an entry when the
// chassis is removed.
func nearLogged(t *testing.T) rig {
	t.Helper()
	const svcs = "/redfish/v1/Managers/Near_0/LogServices"
	const svc = svcs + "/Log"
	return levelRig(t, "pair",
		machines.Replace("platforms/pair/controllers/near/L1.yaml", "capabilities:\n",
			"capabilities:\n  event-log:\n    logs:\n      log:\n        service: "+svc+"\n"+
				"        capacity: 6\n        full: stop\n"+
				"        entries:\n          gone: {on: [{key: \"f:chassis.absent\"}], entryType: Oem, severity: OK,"+
				" message: Chassis removed}\n"),
		machines.Replace("machines/pair.yaml", "body: {Name: Near_0, ManagerType: BMC, FirmwareVersion: NEAR-L1}\n",
			"body: {Name: Near_0, ManagerType: BMC, FirmwareVersion: NEAR-L1, LogServices: {\"@odata.id\": "+svcs+"}}\n"),
		machines.Replace("machines/pair.yaml", "  - path: /redfish/v1/UpdateService/FirmwareInventory/Near_0\n",
			"  - path: "+svcs+"\n    style: near\n    allow: GET\n"+
				"    collection: {type: LogServiceCollection, name: Log Services, members: ["+svc+"]}\n"+
				"  - path: "+svc+"\n    style: near\n    allow: GET\n    build: LogService\n    version: v1_9_0\n"+
				"    body: {Name: Log, Entries: {\"@odata.id\": "+svc+"/Entries}}\n"+
				"  - path: "+svc+"/Entries\n    style: near\n    allow: GET\n"+
				"    collection: {type: LogEntryCollection, name: Entries, members: []}\n"+
				"  - path: /redfish/v1/UpdateService/FirmwareInventory/Near_0\n"))
}

// A relayed controller down after a panic follows nothing at the level the node moves to: a machine event it logs
// while it is down there lands in no log of it. One that did not panic logs it.
func TestRelayedDownMovedFollowsNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		panics bool
		want   int
	}{{"up", false, 1}, {"down", true, 0}} {
		t.Run(c.name, func(t *testing.T) {
			r := modelServed(t, nearLogged(t))
			if c.panics {
				panicsOnce(t, 1, "near")
				if got := r.fetch(t, "GET", "/redfish/v1/Managers/Near_0").Status; got != 503 {
					t.Fatalf("the near controller's panic answered %d, want 503", got)
				}
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			operated(t, r.n, "remove", `{"component":"chassis"}`)
			r.n.mu.Lock()
			near := r.n.life.relays["near"].Owner()
			r.n.mu.Unlock()
			got := 0
			for _, l := range near.Save().Logs {
				got += len(l.Entries)
			}
			if got != c.want {
				t.Errorf("the near controller's logs hold %d entries after the chassis went, want %d", got, c.want)
			}
		})
	}
}
