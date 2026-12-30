// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// The ladders the load cases climb: every value a threshold, which the cases never assert, only the order it gives.
const (
	// stepped is every step, each reached by requests but the last, which the connections a silent surface takes reach.
	stepped = "{slow: {when: {requests: 2, within: 1h}, delay: 5s}, refusing: {when: {requests: 4, within: 1h}}, " +
		"silent: {when: {requests: 6, within: 1h}}, last: {when: {connections: 1}, recovers: 0}}"
	// falling has each step counted over a window of its own, the higher the shorter.
	falling = "{slow: {when: {requests: 2, within: 10m}, delay: 1s}, refusing: {when: {requests: 4, within: 1m}}}"
	// timed has each step end after a time of its own, its load still holding.
	timed = "{slow: {when: {requests: 1, within: 1h}, delay: 1s, for: 1m}, refusing: {when: {requests: 3, within: 1h}, " +
		"for: 2m}, silent: {when: {requests: 4, within: 1h}, for: 3m}}"
	slowDelay = 5 * time.Second
)

// withField is ladder, a flow mapping, with field added.
func withField(ladder, field string) string {
	return strings.TrimSuffix(ladder, "}") + ", " + field + "}"
}

// ladderOf is stepped, its last state drawn by recovers, in scope and ended by the acts of clears where each is not
// empty.
func ladderOf(recovers, scope, clears string) string {
	l := strings.Replace(stepped, "recovers: 0", "recovers: "+recovers, 1)
	if scope != "" {
		l = withField(l, "scope: "+scope)
	}
	if clears != "" {
		l = withField(l, "clears: ["+clears+"]")
	}
	return l
}

// laddered is the relay machine with the load ladder of each controller set ladders names, as a flow mapping.
func laddered(t *testing.T, ladders map[string]string) (*machines.M, rig) {
	t.Helper()
	m := machines.Named(t, "relay")
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Roost = m.EditedRoost(t, func(tree string) {
		for controller, ladder := range ladders {
			at := filepath.Join(tree, "controllers", controller, "L1.yaml")
			b, err := os.ReadFile(at)
			testkit.Must(t, err)
			edited := strings.Replace(string(b), "capabilities:\n", "capabilities:\n  load: "+ladder+"\n", 1)
			if edited == string(b) {
				t.Fatal("the edit did not apply")
			}
			testkit.Must(t, os.WriteFile(at, []byte(edited), 0o600))
		}
	})
	return m, cfg
}

// bmcLadder is a node of the relay machine whose BMC climbs ladder.
func bmcLadder(t *testing.T, ladder string) *replay {
	t.Helper()
	_, cfg := laddered(t, map[string]string{"bmc": ladder})
	return modelServed(t, cfg)
}

// loadRow is the row status lists for controller's surface: its state and what began it.
func loadRow(t *testing.T, r *replay, controller string) operator.Surface {
	t.Helper()
	for _, row := range nodetest.SurfaceRows(t, r.n) {
		if row.Controller == controller {
			return row
		}
	}
	t.Fatalf("status lists no surface of %s", controller)
	return operator.Surface{}
}

// wantLoad fails unless controller's surface is in state, begun by load where it is not up.
func wantLoad(t *testing.T, r *replay, controller, state, when string) {
	t.Helper()
	row := loadRow(t, r, controller)
	if row.State != state || state != "up" && row.By != "load" {
		t.Errorf("%s: the %s surface is %s by %q, want %s by load", when, controller, row.State, row.By, state)
	}
}

const root = "/redfish/v1"

// answeredAtOnce sends GET path and fails unless it is answered with want before the node clock moves.
func answeredAtOnce(t *testing.T, r *replay, path string, want int) *wire.Response {
	t.Helper()
	got := r.Fetch(t, "GET", path)
	if got.Status != want {
		t.Fatalf("GET %s = %d %s, want %d", path, got.Status, got.Body, want)
	}
	return got
}

// slowly sends method on path, which must wait for the node clock to run on by delay before it is answered, and gives
// the answer.
func slowly(t *testing.T, r *replay, method, path string, delay time.Duration, body ...string) *wire.Response {
	t.Helper()
	waiting := r.clk.Waiters()
	got := make(chan *wire.Response, 1)
	req := r.Request(method, path, r.Extra, body...)
	go func() {
		var b []byte
		resp, _, err := r.Client.Do(context.Background(), req, func(_ *wire.Response, in io.Reader) error {
			var err error
			b, err = io.ReadAll(in)
			return err
		})
		if err != nil {
			resp = nil
		} else {
			resp.Body = b
		}
		got <- resp
	}()
	if err := r.clk.BlockUntil(waiting+1, surfaceWait); err != nil {
		t.Fatalf("%s %s never waited on the node clock: %v", method, path, err)
	}
	select {
	case <-got:
		t.Fatalf("%s %s was answered before the node clock ran on", method, path)
	default:
	}
	r.clk.Advance(delay)
	resp := nodetest.Within(t, got)
	if resp == nil {
		t.Fatalf("%s %s was never answered", method, path)
	}
	return resp
}

// refused fails unless GET path is answered at once with the refusal want, in the BMC's own error form.
func refused(t *testing.T, r *replay, path string, want int) *wire.Response {
	t.Helper()
	got := answeredAtOnce(t, r, path, want)
	var doc struct {
		Error *struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(got.Body, &doc); err != nil || doc.Error == nil || doc.Error.Code == "" {
		t.Errorf("the refusal of %s carries %q, want the family's error", path, got.Body)
	}
	return got
}

// toSilent climbs stepped to its silent step on the BMC of r, checking each step on the way.
func toSilent(t *testing.T, r *replay) {
	t.Helper()
	answeredAtOnce(t, r, root, 200)
	answeredAtOnce(t, r, root, 200)
	wantLoad(t, r, "bmc", "up", "two requests, at the first step's threshold")
	answeredAtOnce(t, r, root, 200)
	wantLoad(t, r, "bmc", "slow", "three requests, past the first step's threshold")
	slowly(t, r, "GET", root, slowDelay)
	wantLoad(t, r, "bmc", "slow", "four requests, at the second step's threshold")
	slowly(t, r, "GET", root, slowDelay)
	wantLoad(t, r, "bmc", "refusing", "five requests, past the second step's threshold")
	refused(t, r, root, 503)
	wantLoad(t, r, "bmc", "refusing", "six requests, at the third step's threshold")
	refused(t, r, root, 503)
	wantLoad(t, r, "bmc", "silent", "seven requests, past the third step's threshold")
}

// recoveries gets a value each time a node restarts a controller that recovered from its load by itself.
func recoveries(t *testing.T) <-chan struct{} {
	t.Helper()
	return drew(t, "")
}

// drew is recoveries, which also panics the first time node 1 enters panicAt where it is not empty, after giving its
// value where panicAt is "recovered".
func drew(t *testing.T, panicAt string) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 64)
	var panicked atomic.Bool
	faulting(t, func(node int, unit string) {
		if unit == "recovered" {
			ch <- struct{}{}
		}
		if node == 1 && unit == panicAt && panicked.CompareAndSwap(false, true) {
			panic("a bug in the " + unit)
		}
	})
	return ch
}

// landed waits for the BMC of r, which a load has driven to its last state, to land there, and says whether it
// recovered by itself rather than stuck.
func landed(t *testing.T, r *replay, recovered <-chan struct{}) bool {
	t.Helper()
	s := r.n.Surface()
	for {
		changed := s.Changed()
		if st := s.Status(); st.State == surf.Stuck {
			if st.Cause.By != "load" {
				t.Fatalf("the surface is stuck by %+v, want by its load", st.Cause)
			}
			return false
		}
		select {
		case <-recovered:
			return true
		case <-changed:
		case <-time.After(surfaceWait):
			t.Fatalf("the surface is %s past the last step's threshold, never stuck nor recovered", s.Status().State)
		}
	}
}

// toLast climbs stepped on the BMC of r to its last state, and says whether it recovered by itself rather than stuck.
func toLast(t *testing.T, r *replay, recovered <-chan struct{}) bool {
	t.Helper()
	toSilent(t, r)
	startedTLS(t, r.n)
	return landed(t, r, recovered)
}

func TestLoadLadder(t *testing.T) {
	t.Run("T-LOAD-001", func(t *testing.T) {
		recovered := recoveries(t)
		r := bmcLadder(t, stepped)
		toSilent(t, r)
		hs := startedTLS(t, r.n)
		if landed(t, r, recovered) {
			t.Fatal("a ladder that never recovers recovered")
		}
		wantLoad(t, r, "bmc", "stuck", "a connection past the last step's threshold")
		controllerReset(t, r)
		if err := <-hs; err != nil {
			t.Errorf("the connection a silent surface took was not handshaken once the surface was up: %v", err)
		}
		r.clk.Advance(bootOf(t, machines.Named(t, "relay"), "bmc"))
		answeredAtOnce(t, r, root, 200)
		t.Run("a request still waiting out its delay as the surface goes silent is held there, unanswered", func(t *testing.T) {
			r := bmcLadder(t, "{slow: {when: {requests: 1, within: 1h}, delay: 5s}, silent: {when: {connections: 2}}}")
			held := heldOn(t, https.OnHeld, r.n.RedfishAddr())
			answeredAtOnce(t, r, root, 200)
			answeredAtOnce(t, r, root, 200)
			waiting := r.clk.Waiters()
			got := rawGet(t, r, root)
			testkit.Must(t, r.clk.BlockUntil(waiting+1, surfaceWait))
			dialled(t, r, 1)
			awaitSurface(t, r.n, surf.Silent)
			received(t, held, "the connection that made the surface silent was never held")
			r.clk.Advance(slowDelay)
			received(t, held, "the request waiting out its delay was never held once the surface was silent")
			select {
			case status := <-got:
				t.Fatalf("a request whose delay ended while the surface was silent was answered %d", status)
			default:
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"up"}`)
			if status := nodetest.Within(t, got); status != 200 {
				t.Errorf("the held request = %d once the surface was up, want 200", status)
			}
		})
	})
}

func controllerReset(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
}

func acCycle(t *testing.T, r *replay) {
	t.Helper()
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
}

const managerResetAt = "/redfish/v1/Managers/1/Actions/Manager.Reset"

func managerReset(t *testing.T, r *replay) {
	t.Helper()
	if got := slowly(t, r, "POST", managerResetAt, slowDelay, `{"ResetType":"GracefulRestart"}`); got.Status/100 != 2 {
		t.Fatalf("the manager reset = %d %s, want it taken", got.Status, got.Body)
	}
}

func reachSlow(t *testing.T, r *replay) {
	t.Helper()
	for range 3 {
		answeredAtOnce(t, r, root, 200)
	}
	wantLoad(t, r, "bmc", "slow", "past the first threshold")
}

func reachRefusing(t *testing.T, r *replay) {
	t.Helper()
	reachSlow(t, r)
	slowly(t, r, "GET", root, slowDelay)
	slowly(t, r, "GET", root, slowDelay)
	wantLoad(t, r, "bmc", "refusing", "past the second threshold")
}

// clearsBut is every clearing act but act.
func clearsBut(act string) string {
	var out []string
	for _, a := range []string{"manager-reset", "controller-reset", "ac-cycle"} {
		if a != act {
			out = append(out, a)
		}
	}
	return strings.Join(out, ", ")
}

func TestLoadStepsDown(t *testing.T) {
	t.Run("T-LOAD-002", func(t *testing.T) {
		t.Run("each state steps down as its load falls below its threshold, and answers as before", func(t *testing.T) {
			r := bmcLadder(t, falling)
			for range 3 {
				answeredAtOnce(t, r, root, 200)
			}
			wantLoad(t, r, "bmc", "slow", "past the first threshold")
			slowly(t, r, "GET", root, time.Second)
			slowly(t, r, "GET", root, time.Second)
			wantLoad(t, r, "bmc", "refusing", "past the second threshold")
			advancedBy(t, r.n, "57s")
			wantLoad(t, r, "bmc", "refusing", "the requests still within the refusing step's window")
			advancedBy(t, r.n, "1s")
			wantLoad(t, r, "bmc", "slow", "the requests past the refusing step's window, within the slow step's")
			advancedBy(t, r.n, "9m")
			wantLoad(t, r, "bmc", "up", "the requests past every step's window")
			answeredAtOnce(t, r, root, 200)
		})
		t.Run("a state holds while its own load holds, and steps down past every step whose load no longer does",
			func(t *testing.T) {
				r := bmcLadder(t, "{slow: {when: {requests: 2, within: 1m}, delay: 1s}, "+
					"refusing: {when: {requests: 4, within: 10m}, for: 1h}}")
				reachSlow(t, r)
				slowly(t, r, "GET", root, time.Second)
				slowly(t, r, "GET", root, time.Second)
				wantLoad(t, r, "bmc", "refusing", "past the second threshold")
				advancedBy(t, r.n, "9m57s")
				wantLoad(t, r, "bmc", "refusing", "the refusing step's load holding, the slow step's long past its window")
				advancedBy(t, r.n, "1s")
				wantLoad(t, r, "bmc", "up", "the refusing step's load past its window, and the slow step's too")
			})
		t.Run("a state its connections reached steps down as they close", func(t *testing.T) {
			r := bmcLadder(t, "{slow: {when: {connections: 1}, delay: 1s}}")
			answeredAtOnce(t, r, root, 200)
			wantLoad(t, r, "bmc", "up", "one connection open")
			c, _ := raw(t, r.n)
			awaitSurface(t, r.n, surf.Slow)
			c.Close()
			awaitSurface(t, r.n, surf.Up)
		})
		t.Run("each state steps down as its time ends, to the highest step whose load still holds", func(t *testing.T) {
			r := bmcLadder(t, timed)
			answeredAtOnce(t, r, root, 200)
			answeredAtOnce(t, r, root, 200)
			wantLoad(t, r, "bmc", "slow", "past the first threshold")
			advancedBy(t, r.n, "1m")
			wantLoad(t, r, "bmc", "up", "the slow step's time ended")
			answeredAtOnce(t, r, root, 200)
			wantLoad(t, r, "bmc", "slow", "a request with the load still holding")
			slowly(t, r, "GET", root, time.Second)
			wantLoad(t, r, "bmc", "refusing", "past the second threshold")
			advancedBy(t, r.n, "2m")
			wantLoad(t, r, "bmc", "slow", "the refusing step's time ended, the slow step's load holding")
			advancedBy(t, r.n, "1m")
			wantLoad(t, r, "bmc", "up", "the slow step's own time ended in turn")
		})
		t.Run("a silent state holds a connection it took until its time ends", func(t *testing.T) {
			r := bmcLadder(t, timed)
			answeredAtOnce(t, r, root, 200)
			answeredAtOnce(t, r, root, 200)
			slowly(t, r, "GET", root, time.Second)
			slowly(t, r, "GET", root, time.Second)
			wantLoad(t, r, "bmc", "refusing", "past the second threshold")
			refused(t, r, root, 503)
			wantLoad(t, r, "bmc", "silent", "past the third threshold")
			held := heldOn(t, https.OnHeld, r.n.RedfishAddr())
			hs := startedTLS(t, r.n)
			received(t, held, "a connection to a silent surface was never held")
			select {
			case err := <-hs:
				t.Fatalf("a connection to a silent surface ended its handshake with %v, want it held", err)
			default:
			}
			advancedBy(t, r.n, "3m")
			wantLoad(t, r, "bmc", "refusing", "the silent step's time ended, the refusing step's load holding")
			if err := <-hs; err != nil {
				t.Errorf("a connection a silent surface held ended its handshake with %v once it stepped down", err)
			}
		})
		for _, c := range []struct {
			name, state, act string
			reach, do        func(t *testing.T, r *replay)
		}{
			{"a manager reset through the service ends a slow state", "slow", "manager-reset", reachSlow, managerReset},
			{"a controller reset ends a refusing state", "refusing", "controller-reset", reachRefusing, controllerReset},
			{"an AC cycle ends a silent state", "silent", "ac-cycle", toSilent, acCycle},
		} {
			t.Run(c.name, func(t *testing.T) {
				for _, stated := range []bool{true, false} {
					clears, want := c.act, "up"
					if !stated {
						clears, want = clearsBut(c.act), c.state
					}
					r := bmcLadder(t, ladderOf("0", "", clears))
					c.reach(t, r)
					c.do(t, r)
					wantLoad(t, r, "bmc", want, "the act, stated among the clearing acts: "+strconv.FormatBool(stated))
				}
			})
		}
		t.Run("a silent state its connections reached steps down as their clients leave", func(t *testing.T) {
			if runtime.GOOS != "linux" {
				t.Skip("only Linux tells a client that left from one that waits")
			}
			r := bmcLadder(t, "{silent: {when: {connections: 1}}}")
			held := heldOn(t, https.OnHeld, r.n.RedfishAddr())
			cs := dialled(t, r, 3)
			awaitSurface(t, r.n, surf.Silent)
			received(t, held, "no connection was held")
			for _, c := range cs {
				c.Close()
			}
			awaitSurface(t, r.n, surf.Up)
		})
		t.Run("a refusing state a reboot leaves answers nothing for the booting controller", func(t *testing.T) {
			r := bmcLadder(t, ladderOf("0", "", clearsBut("controller-reset")))
			reachRefusing(t, r)
			controllerReset(t, r)
			wantLoad(t, r, "bmc", "refusing", "a reset its ladder does not name")
			r.wantDropped(t, "GET", root)
			r.clk.Advance(bootOf(t, machines.Named(t, "relay"), "bmc"))
			refused(t, r, root, 503)
		})
		t.Run("an operator's set replaces the state the load reached, and the load counts afresh", func(t *testing.T) {
			r := bmcLadder(t, stepped)
			reachSlow(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set",
				`{"controller":"bmc","surface":"redfish","state":"stuck"}`)
			if row := loadRow(t, r, "bmc"); row.State != "stuck" || row.By != "act" {
				t.Fatalf("the set surface is %s by %q, want stuck by act", row.State, row.By)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set",
				`{"controller":"bmc","surface":"redfish","state":"up"}`)
			answeredAtOnce(t, r, root, 200)
			answeredAtOnce(t, r, root, 200)
			wantLoad(t, r, "bmc", "up", "two requests, the count begun afresh")
		})
		t.Run("a connection that fires a trigger meets the trigger's state, and no last state", func(t *testing.T) {
			r := bmcLadder(t, "{last: {when: {connections: 2}, recovers: 0}}\n  surface-life: {redfish: {restart: 1s, "+
				"triggers: [{when: {connections: 2}, state: crashed, for: 1m}]}}")
			dialled(t, r, 3)
			st := awaitSurface(t, r.n, surf.Crashed)
			if st.Cause.By != surf.ByTrigger {
				t.Errorf("the surface is crashed by %+v, want by its trigger", st.Cause)
			}
		})
		t.Run("clients requesting together while the clock moves meet only the ladder's answers", func(t *testing.T) {
			r := bmcLadder(t, "{slow: {when: {requests: 4, within: 1m}, delay: 1s}, refusing: {when: {requests: 8, within: 1m}}}")
			addr := r.n.RedfishAddr().String()
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					for range 20 {
						if got := tried(t, addr, root); got != 200 && got != 503 {
							t.Errorf("a request under load = %d, want 200 or 503", got)
						}
					}
				})
			}
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			for {
				select {
				case <-done:
					r.clk.Advance(2 * time.Minute)
					wantLoad(t, r, "bmc", "up", "the clients gone and their requests past every window")
					answeredAtOnce(t, r, root, 200)
					return
				default:
					r.clk.Advance(time.Second)
				}
			}
		})
	})
}

func TestLoadUnserved(t *testing.T) {
	t.Parallel()
	t.Run("T-LOAD-003", func(t *testing.T) {
		const ladder = "{slow: {when: {requests: 3, within: 1h}, delay: 1s}}"
		for _, servedOnly := range []bool{false, true} {
			t.Run("served only "+strconv.FormatBool(servedOnly), func(t *testing.T) {
				l := ladder
				if servedOnly {
					l = withField(l, "servedOnly: true")
				}
				r := bmcLadder(t, l)
				answeredAtOnce(t, r, root, 200)
				answeredAtOnce(t, r, root, 200)
				answeredAtOnce(t, r, root+"/Nowhere", 404)
				answeredAtOnce(t, r, root+"/Nowhere", 404)
				if !servedOnly {
					wantLoad(t, r, "bmc", "slow", "two served and two unserved requests, each counted")
					return
				}
				wantLoad(t, r, "bmc", "up", "two served and two unserved requests, the unserved not counted")
				answeredAtOnce(t, r, root, 200)
				answeredAtOnce(t, r, root, 200)
				wantLoad(t, r, "bmc", "slow", "four served requests")
			})
		}
		t.Run("a request refused for its credentials is served, and counts where only served requests do", func(t *testing.T) {
			_, cfg := laddered(t, map[string]string{"bmc": withField(ladder, "servedOnly: true")})
			reader := controller.Account{UserName: "load-reader", Password: "pw-reader-0123", RoleID: "ReadOnly"}
			cfg.Accounts = append(cfg.Accounts, reader)
			r := modelServed(t, cfg)
			r.Account = reader
			for range 2 {
				if got := tried(t, r.n.RedfishAddr().String(), "/redfish/v1/Systems"); got != 401 {
					t.Fatalf("GET Systems with no credentials = %d, want 401", got)
				}
				if got := r.Fetch(t, "POST", managerResetAt, `{"ResetType":"GracefulRestart"}`); got.Status != 403 {
					t.Fatalf("a manager reset by a reader = %d, want 403", got.Status)
				}
			}
			wantLoad(t, r, "bmc", "slow", "two 401s and two 403s, each served")
		})
	})
}

// A restore leaves no load on a relayed controller, as on the BMC: neither its last state nor a recovery drawn before it.
func TestLoadRelayedRestored(t *testing.T) {
	for name, recovers := range map[string]string{"a last state that stays ends": "0",
		"a recovery not yet made is dropped": "1"} {
		t.Run(name, func(t *testing.T) {
			m, cfg := laddered(t, map[string]string{
				"satellite": "{last: {when: {requests: 1, within: 1h}, recovers: " + recovers + "}}"})
			relayed := m.Relayed(0)
			recovering, let, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(let) })
			t.Cleanup(release)
			var recovered atomic.Bool
			faulting(t, func(_ int, unit string) {
				switch unit {
				case "recovering":
					close(recovering)
					<-let
				case "recovered":
					recovered.Store(true)
				case "recovery over":
					close(over)
				}
			})
			r := modelServed(t, cfg)
			snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
			answeredAtOnce(t, r, relayed, 200)
			r.Fetch(t, "GET", relayed)
			state := "stuck"
			if recovers == "1" {
				nodetest.Within(t, recovering)
				state = "restarting"
			}
			wantLoad(t, r, "satellite", state, "before the restore")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			wantLoad(t, r, "satellite", "up", "after the restore")
			if recovers == "1" {
				release()
				nodetest.Within(t, over)
			}
			if recovered.Load() {
				t.Error("the recovery drawn before the restore rebooted the controller restored")
			}
			answeredAtOnce(t, r, relayed, 200)
		})
	}
}

func TestLoadRelayed(t *testing.T) {
	t.Run("T-LOAD-004", func(t *testing.T) {
		const (
			bmc   = "{slow: {when: {requests: 5, within: 1h}, delay: 1s}}"
			owner = "{refusing: {when: {requests: 2, within: 1h}}, silent: {when: {requests: 4, within: 1h}}}"
		)
		m, cfg := laddered(t, map[string]string{"bmc": bmc, "satellite": owner})
		relayed := m.Relayed(0)
		t.Run("both controllers count a relayed request, each by its own ladder", func(t *testing.T) {
			r := modelServed(t, cfg)
			for range 3 {
				answeredAtOnce(t, r, relayed, 200)
			}
			wantLoad(t, r, "satellite", "refusing", "three relayed requests")
			wantLoad(t, r, "bmc", "up", "three requests")
			got := answeredAtOnce(t, r, relayed, 503)
			if !bytes.Equal(got.Body, m.NotReady(t)) {
				t.Errorf("a relayed request to a refusing owner carries %q, want the relay's not-ready form", got.Body)
			}
			answeredAtOnce(t, r, relayed, 503)
			answeredAtOnce(t, r, relayed, 503)
			wantLoad(t, r, "bmc", "slow", "six requests, every one relayed")
			wantLoad(t, r, "satellite", "silent", "six relayed requests, those refused counted")
		})
		t.Run("an owner that counts only what it serves leaves out what it does not find", func(t *testing.T) {
			_, cfg := laddered(t, map[string]string{"satellite": withField(owner, "servedOnly: true")})
			r := modelServed(t, cfg)
			for range 3 {
				answeredAtOnce(t, r, relayed+"/Nowhere", 404)
			}
			wantLoad(t, r, "satellite", "up", "three relayed requests its owner does not find")
			for range 3 {
				answeredAtOnce(t, r, relayed, 200)
			}
			wantLoad(t, r, "satellite", "refusing", "three relayed requests it serves")
		})
		t.Run("the owner counts only the requests relayed to it", func(t *testing.T) {
			r := modelServed(t, cfg)
			for range 5 {
				answeredAtOnce(t, r, root, 200)
			}
			wantLoad(t, r, "satellite", "up", "five requests the BMC answers itself")
			answeredAtOnce(t, r, relayed, 200)
			wantLoad(t, r, "bmc", "slow", "six requests")
			wantLoad(t, r, "satellite", "up", "one relayed request")
		})
		t.Run("a relayed controller's load beside the BMC's", func(t *testing.T) {
			const owner = "{slow: {when: {requests: 1, within: 1h}, delay: 30m}}"
			m, cfg := laddered(t, map[string]string{"satellite": owner})
			relayed := m.Relayed(0)
			t.Run("a slow owner's answer is made, and dated, once its delay is over", func(t *testing.T) {
				r := modelServed(t, cfg)
				answeredAtOnce(t, r, relayed, 200)
				asked := answeredAtOnce(t, r, relayed, 200)
				wantLoad(t, r, "satellite", "slow", "two relayed requests")
				sent := slowly(t, r, "GET", relayed, 30*time.Minute)
				a, _ := value(asked.Headers, "Date")
				b, _ := value(sent.Headers, "Date")
				at, err := http.ParseTime(a)
				testkit.Must(t, err)
				bt, err := http.ParseTime(b)
				testkit.Must(t, err)
				if bt.Sub(at) != 30*time.Minute {
					t.Errorf("an answer sent 30m after the one before it is dated %v after it", bt.Sub(at))
				}
			})
			t.Run("a relayed write waiting on a slow owner holds nothing of the BMC's", func(t *testing.T) {
				r := modelServed(t, cfg)
				answeredAtOnce(t, r, relayed, 200)
				answeredAtOnce(t, r, relayed, 200)
				waiting := r.clk.Waiters()
				wrote := r.Later(t, "PATCH", relayed, `{"AssetTag":"x"}`)
				testkit.Must(t, r.clk.BlockUntil(waiting+1, surfaceWait))
				reset := operatorLater(r.n, "/admin/v1/controller/reset", `{"controller":"bmc"}`)
				if code := nodetest.Within(t, reset); code != 204 {
					t.Fatalf("the BMC's reset with a relayed write waiting = %d, want 204", code)
				}
				if code := nodetest.Within(t, nodetest.AdvanceLater(r.n, "30m")); code != 200 {
					t.Fatalf("the advance = %d, want 200", code)
				}
				nodetest.Within(t, wrote)
			})
			t.Run("an owner's last state restarts it, or holds it, behind the BMC's not-ready form", func(t *testing.T) {
				for _, recovers := range []string{"1", "0"} {
					m, cfg := laddered(t, map[string]string{"satellite": "{last: {when: {requests: 1, within: 1h}, recovers: " +
						recovers + "}}"})
					recovered := recoveries(t)
					r := modelServed(t, cfg)
					relayed := m.Relayed(0)
					answeredAtOnce(t, r, relayed, 200)
					answeredAtOnce(t, r, relayed, 200)
					if recovers == "1" {
						received(t, recovered, "the owner that always recovers never restarted")
						wantLoad(t, r, "satellite", "up", "the owner restarted")
					} else {
						wantLoad(t, r, "satellite", "stuck", "the owner that never recovers")
					}
					if got := answeredAtOnce(t, r, relayed, 503); !bytes.Equal(got.Body, m.NotReady(t)) {
						t.Errorf("recovers %s: the owner answers %q, want the relay's not-ready form", recovers, got.Body)
					}
					adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"satellite"}`)
					wantLoad(t, r, "satellite", "up", "the owner's reset")
					r.clk.Advance(bootOf(t, m, "satellite"))
					answeredAtOnce(t, r, relayed, 200)
				}
			})
		})
		t.Run("a request that waited out a slow owner meets the BMC's surface as one just read", func(t *testing.T) {
			m, cfg := laddered(t, map[string]string{"satellite": "{slow: {when: {requests: 1, within: 1h}, delay: 5s}}",
				"bmc": "{silent: {when: {connections: 2}}}"})
			relayed := m.Relayed(0)
			slowOwner := func(t *testing.T) (*replay, <-chan struct{}) {
				t.Helper()
				r := modelServed(t, cfg)
				held := heldOn(t, https.OnHeld, r.n.RedfishAddr())
				answeredAtOnce(t, r, relayed, 200)
				answeredAtOnce(t, r, relayed, 200)
				wantLoad(t, r, "satellite", "slow", "two relayed requests")
				return r, held
			}
			t.Run("stuck once the wait is over: the controller is not asked", func(t *testing.T) {
				r, held := slowOwner(t)
				before := len(requestLog(t, r.n))
				waiting := r.clk.Waiters()
				wrote := r.Later(t, "PATCH", relayed, `{"AssetTag":"x"}`)
				testkit.Must(t, r.clk.BlockUntil(waiting+1, surfaceWait))
				setSurface(t, r, "stuck", "")
				r.clk.Advance(slowDelay)
				received(t, held, "the request was never held")
				if n := len(requestLog(t, r.n)); n != before {
					t.Fatalf("the controller took %d requests while its surface was stuck, want none", n-before)
				}
				setSurface(t, r, "up", "")
				if code := nodetest.Within(t, wrote); code == 0 {
					t.Error("the request held while stuck was not answered once the surface was up")
				}
			})
			t.Run("silent once the wait is over: the request is held", func(t *testing.T) {
				r, held := slowOwner(t)
				waiting := r.clk.Waiters()
				got := r.Later(t, "GET", relayed)
				testkit.Must(t, r.clk.BlockUntil(waiting+1, surfaceWait))
				dialled(t, r, 1)
				awaitSurface(t, r.n, surf.Silent)
				received(t, held, "the connection that made the surface silent was never held")
				r.clk.Advance(slowDelay)
				received(t, held, "the request was never held")
				select {
				case code := <-got:
					t.Fatalf("the request was answered %d by a silent surface", code)
				default:
				}
				setSurface(t, r, "up", "")
				if code := nodetest.Within(t, got); code != 200 {
					t.Errorf("the request held while silent = %d once the surface was up, want 200", code)
				}
			})
			t.Run("a request the BMC refuses itself waits nothing of the owner's", func(t *testing.T) {
				r, _ := slowOwner(t)
				if got := tried(t, r.n.RedfishAddr().String(), relayed); got != 401 {
					t.Errorf("a relayed path with no credentials = %d, want 401 at once", got)
				}
			})
			t.Run("a request the BMC answers while it boots waits nothing of the owner's", func(t *testing.T) {
				r, _ := slowOwner(t)
				controllerReset(t, r)
				r.wantWriteNotReady(t, "PATCH", relayed, `{"AssetTag":"x"}`)
			})
		})
	})
}

func TestLoadLast(t *testing.T) {
	t.Run("T-LOAD-005", func(t *testing.T) {
		t.Run("one seed draws one outcome, and another seed the other", func(t *testing.T) {
			_, cfg := laddered(t, map[string]string{"bmc": ladderOf("0.5", "", "")})
			drawn := func(seed string) bool {
				recovered := recoveries(t)
				c := cfg
				c.Seed = []byte(seed)
				return toLast(t, modelServed(t, c), recovered)
			}
			first := drawn("s")
			if again := drawn("s"); again != first {
				t.Fatalf("one seed drew recovered %v, then %v", first, again)
			}
			for i := range 32 {
				if drawn("other-"+strconv.Itoa(i)) != first {
					return
				}
			}
			t.Errorf("32 seeds each drew recovered %v, want one to draw the other outcome", first)
		})
		t.Run("each last state a node reaches is drawn afresh", func(t *testing.T) {
			m, cfg := laddered(t, map[string]string{"bmc": twoAsks})
			recovered := recoveries(t)
			r := modelServed(t, cfg)
			seen := map[bool]bool{}
			for range 32 {
				drew := lastOf(t, r, recovered)
				if seen[drew] = true; len(seen) == 2 {
					return
				}
				if !drew {
					controllerReset(t, r)
				}
				r.clk.Advance(bootOf(t, m, "bmc"))
			}
			t.Errorf("32 last states each drew recovered %v, want both outcomes", seen)
		})
		t.Run("a controller that recovers restarts, its sessions ending, and answers once it has booted", func(t *testing.T) {
			m, cfg := laddered(t, map[string]string{"bmc": "{last: {when: {requests: 2, within: 1h}, recovers: 1}}"})
			recovered := recoveries(t)
			r := modelServed(t, cfg)
			token := loginAt(t, r.n.RedfishAddr().String(), r.Account)
			tokened := func() *wire.Response {
				req := r.Request("GET", m.System(), []wire.Header{{Name: "X-Auth-Token", Value: token}})
				req.Headers = withoutAuthorization(req.Headers)
				return r.Send(t, req)
			}
			if got := tokened(); got.Status != 200 {
				t.Fatalf("the session = %d, want it taken", got.Status)
			}
			wantLoad(t, r, "bmc", "up", "two requests, at the last step's threshold")
			r.wantDropped(t, "GET", root)
			if !landed(t, r, recovered) {
				t.Fatal("a ladder that always recovers is stuck")
			}
			wantLoad(t, r, "bmc", "up", "the controller recovered")
			r.wantDropped(t, "GET", root)
			r.clk.Advance(bootOf(t, m, "bmc"))
			answeredAtOnce(t, r, root, 200)
			if got := tokened(); got.Status/100 != 4 {
				t.Errorf("the session from before the restart = %d, want it gone", got.Status)
			}
		})
		for _, c := range []struct {
			scope       string
			resetEndsIt bool
		}{{"surface", true}, {"controller", false}} {
			t.Run("a stuck last state scoped to the "+c.scope+" answers nothing until an act ends it", func(t *testing.T) {
				recovered := recoveries(t)
				r := bmcLadder(t, ladderOf("0", c.scope, "ac-cycle"))
				if toLast(t, r, recovered) {
					t.Fatal("a ladder that never recovers recovered")
				}
				hs := startedTLS(t, r.n)
				controllerReset(t, r)
				if !c.resetEndsIt {
					wantLoad(t, r, "bmc", "stuck", "a reset of the controller, which a stuck controller does not take")
					acCycle(t, r)
				}
				wantLoad(t, r, "bmc", "up", "the act that ends it")
				if err := <-hs; err != nil {
					t.Errorf("a connection made while stuck ended its handshake with %v once up", err)
				}
			})
		}
		t.Run("a recovery beside what the node does", func(t *testing.T) {
			const always = "{last: {when: {requests: 1, within: 1h}, recovers: 1}}"
			stage := func(t *testing.T, r *replay) {
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
					fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"pending","version":%q}`, imageL2))
			}
			t.Run("a recovery that realises a staged image moves the node", func(t *testing.T) {
				w, _, release := watched(t, "")
				defer release()
				r := modelServed(t, levelsLadder(t, always))
				stage(t, r)
				answeredAtOnce(t, r, levelSystem, 200)
				r.wantDropped(t, "GET", levelSystem)
				nodetest.Within(t, w.decided)
				if at := r.n.Bundle(); at != "b2" {
					t.Fatalf("the node is at %s after the recovery realised L2, want b2", at)
				}
				r.clk.Advance(bootOf(t, machines.Named(t, "levels"), "bmc"))
				servingAgain(t, r.n.RedfishAddr().String())
			})
			t.Run("a recovery waits for the watch to move the node, serving meanwhile", func(t *testing.T) {
				w, s, release := watched(t, "watching", "recovered")
				defer release()
				r := modelServed(t, levelsLadder(t, always))
				nodetest.Within(t, w.held)
				stage(t, r)
				answeredAtOnce(t, r, levelSystem, 200)
				r.wantDropped(t, "GET", levelSystem)
				nodetest.Within(t, s.At["recovered"])
				s.Let["recovered"]()
				if at := r.n.Bundle(); at != "b1" {
					t.Fatalf("the node is at %s with its watch held, want b1", at)
				}
				r.clk.Advance(bootOf(t, machines.Named(t, "levels"), "bmc"))
				servingAgain(t, r.n.RedfishAddr().String())
				release()
				nodetest.Within(t, w.decided)
				if at := r.n.Bundle(); at != "b2" {
					t.Errorf("the node is at %s once its watch went on, want b2", at)
				}
			})
			for _, c := range []struct {
				name string
				act  func(t *testing.T, r *replay)
			}{
				{"a reset of the controller before its recovery is made stands for it", func(t *testing.T, r *replay) {
					controllerReset(t, r)
					r.clk.Advance(bootOf(t, machines.Named(t, "relay"), "bmc"))
				}},
				{"an operator's set of the surface before its recovery is made cancels it", func(t *testing.T, r *replay) {
					setSurface(t, r, "up", "")
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					events, over, gate := make(chan string, 16), make(chan string, 16), make(chan struct{})
					var held atomic.Bool
					faulting(t, func(node int, unit string) {
						if node == 1 && unit == "recovery over" {
							over <- unit
						}
						if node != 1 || unit != "recovering" && unit != "recovered" {
							return
						}
						events <- unit
						if unit == "recovering" && held.CompareAndSwap(false, true) {
							<-gate
						}
					})
					let := sync.OnceFunc(func() { close(gate) })
					t.Cleanup(let)
					r := bmcLadder(t, always)
					answeredAtOnce(t, r, root, 200)
					tried(t, r.n.RedfishAddr().String(), root)
					if got := nodetest.Within(t, events); got != "recovering" {
						t.Fatalf("the draw went to %s, want its recovery held before it is made", got)
					}
					c.act(t, r)
					servingAgain(t, r.n.RedfishAddr().String())
					setSurface(t, r, "up", "")
					let()
					nodetest.Within(t, over) // or it would make the recovery that is drawn next
					if got := tried(t, r.n.RedfishAddr().String(), root); got != 200 {
						t.Fatalf("the first request after the act = %d, want 200", got)
					}
					tried(t, r.n.RedfishAddr().String(), root)
					for _, want := range []string{"recovering", "recovered"} {
						if got := nodetest.Within(t, events); got != want {
							t.Fatalf("after the act, the recoveries went to %s, want %s: the one it cancelled made",
								got, want)
						}
					}
				})
			}
			t.Run("a restart that an operator set in place of the recovery's is left to end by itself", func(t *testing.T) {
				events, gate := make(chan string, 16), make(chan struct{})
				faulting(t, func(node int, unit string) {
					if node == 1 && (unit == "recovering" || unit == "recovered" || unit == "recovery over") {
						events <- unit
						if unit == "recovering" {
							<-gate
						}
					}
				})
				let := sync.OnceFunc(func() { close(gate) })
				t.Cleanup(let)
				r := bmcLadder(t, always)
				answeredAtOnce(t, r, root, 200)
				tried(t, r.n.RedfishAddr().String(), root)
				nodetest.Within(t, events)
				setSurface(t, r, "up", "")
				setSurface(t, r, "restarting", "")
				let()
				if got := nodetest.Within(t, events); got != "recovery over" {
					t.Errorf("the recovery went to %s though the restart is the operator's", got)
				}
			})
			t.Run("a recovery is not made of a controller that is gone by then", func(t *testing.T) {
				// gated holds the first recovery until let, and gives what the hooks then tell.
				gated := func(t *testing.T, also func(unit string)) (events chan string, let func()) {
					events, gate := make(chan string, 16), make(chan struct{})
					faulting(t, func(_ int, unit string) {
						switch unit {
						case "recovering":
							events <- unit
							<-gate
						case "recovered", "recovery over":
							events <- unit
						default:
							also(unit)
						}
					})
					let = sync.OnceFunc(func() { close(gate) })
					t.Cleanup(let)
					return events, let
				}
				unmade := func(t *testing.T, events chan string) {
					t.Helper()
					if got := nodetest.Within(t, events); got != "recovery over" {
						t.Errorf("the recovery went to %s, want it over and not made", got)
					}
				}
				t.Run("the node has moved to another level", func(t *testing.T) {
					left := make(chan struct{})
					events, let := gated(t, func(unit string) {
						if unit == "left" {
							close(left)
						}
					})
					r := modelServed(t, levelsLadder(t, always))
					answeredAtOnce(t, r, levelSystem, 200)
					r.wantDropped(t, "GET", levelSystem)
					nodetest.Within(t, events)
					var moved sync.WaitGroup
					moved.Go(func() { adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`) })
					defer moved.Wait()
					nodetest.Within(t, left)
					let()
					unmade(t, events)
				})
				t.Run("the relayed controller has crashed", func(t *testing.T) {
					entered, crash := make(chan struct{}), make(chan struct{})
					var once atomic.Bool
					events, let := gated(t, func(unit string) {
						if unit == "satellite" && once.CompareAndSwap(false, true) {
							close(entered)
							<-crash
							panic("the relayed controller, mid-request")
						}
					})
					m, cfg := laddered(t, map[string]string{"satellite": always})
					r := modelServed(t, cfg)
					relayed := m.Relayed(0)
					status := make(chan int, 1)
					slow := &replay{Replay: nodetest.ReplayAt(t, r.n.RedfishAddr().String()), n: r.n}
					go func() { status <- slow.StatusOf("GET", relayed) }()
					end := sync.OnceFunc(func() { close(crash) })
					t.Cleanup(end)
					nodetest.Within(t, entered)
					answeredAtOnce(t, r, relayed, 200)
					answeredAtOnce(t, r, relayed, 200)
					nodetest.Within(t, events)
					end()
					if got := nodetest.Within(t, status); got != 503 {
						t.Fatalf("the request that the relayed controller panicked in = %d, want 503", got)
					}
					let()
					unmade(t, events)
				})
			})
			t.Run("a panic restarting a controller that recovered is the node's crash", func(t *testing.T) {
				recovered := drew(t, "recovered")
				r := bmcLadder(t, always)
				answeredAtOnce(t, r, root, 200)
				if got := tried(t, r.n.RedfishAddr().String(), root); got != 0 {
					t.Fatalf("the request that drew a recovery = %d, want it dropped as its process restarts", got)
				}
				received(t, recovered, "the controller never recovered")
				r.clk.Advance(bootOf(t, machines.Named(t, "relay"), "bmc"))
				servingAgain(t, r.n.RedfishAddr().String())
				if f := r.n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindPanic || f[0].Unit != "recovery" {
					t.Errorf("the failures are %+v, want the panic in the recovery", f)
				}
			})
			t.Run("the connections that reached a recovery go with the process, and draw nothing after it", func(t *testing.T) {
				recovered := recoveries(t)
				r := bmcLadder(t, "{last: {when: {connections: 1}, recovers: 1}}")
				for _, c := range dialled(t, r, 2) {
					ended(t, c)
				}
				received(t, recovered, "the controller never recovered")
				hs := startedTLS(t, r.n)
				if err := nodetest.Within(t, hs); err != nil {
					t.Fatalf("a connection after the recovery = %v, want it taken", err)
				}
				wantLoad(t, r, "bmc", "up", "one connection after the recovery")
				select {
				case <-recovered:
					t.Error("the connection after the recovery drew another")
				default:
				}
			})
			t.Run("a crash mid-ladder starts the next life up", func(t *testing.T) {
				r := bmcLadder(t, stepped)
				reachRefusing(t, r)
				drew(t, "admin")
				code, _, _ := nodetest.AdminSent(r.n, "GET", "/admin/v1/status", "")
				if code == 200 {
					t.Fatal("the status call that panics was answered")
				}
				servingAgain(t, r.n.RedfishAddr().String())
				wantLoad(t, r, "bmc", "up", "the next life")
				answeredAtOnce(t, r, root, 200)
			})
			t.Run("a move mid-ladder starts the next level up", func(t *testing.T) {
				_, _, release := watched(t, "")
				defer release()
				r := modelServed(t, levelsLadder(t, "{slow: {when: {requests: 1, within: 1h}, delay: 5s}}"))
				answeredAtOnce(t, r, levelSystem, 200)
				answeredAtOnce(t, r, levelSystem, 200)
				wantLoad(t, r, "bmc", "slow", "two requests")
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
					fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, imageL2))
				if at := r.n.Bundle(); at != "b2" {
					t.Fatalf("the node is at %s, want b2", at)
				}
				wantLoad(t, r, "bmc", "up", "the next level")
				answeredAtOnce(t, r, levelSystem, 200)
			})
			t.Run("each life draws from a seed of its own", func(t *testing.T) {
				_, cfg := laddered(t, map[string]string{"bmc": twoAsks})
				for i := range 32 {
					recovered := drew(t, "")
					c := cfg
					c.Seed = []byte("life-" + strconv.Itoa(i))
					r := modelServed(t, c)
					first := lastOf(t, r, recovered)
					r.clk.Advance(bootOf(t, machines.Named(t, "relay"), "bmc"))
					recovered = drew(t, "admin")
					nodetest.AdminSent(r.n, "GET", "/admin/v1/status", "")
					servingAgain(t, r.n.RedfishAddr().String())
					// The load counts afresh, the request that found the node serving again left out.
					adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set",
						`{"controller":"bmc","surface":"redfish","state":"up"}`)
					if lastOf(t, r, recovered) != first {
						return
					}
				}
				t.Error("32 seeds each drew one outcome in a life and the same in the next, want a life's draws its own")
			})
		})
	})
}

// withoutAuthorization is hs without the account's credentials.
func withoutAuthorization(hs []wire.Header) []wire.Header {
	var out []wire.Header
	for _, h := range hs {
		if !strings.EqualFold(h.Name, "Authorization") {
			out = append(out, h)
		}
	}
	return out
}

func TestLoadRefusal(t *testing.T) {
	t.Parallel()
	t.Run("T-LOAD-006", func(t *testing.T) {
		for _, c := range []struct {
			name, refusing, retry string
			status                int
		}{
			{"429 with Retry-After where the ladder says so", "{when: {requests: 4, within: 1h}, status: 429, " +
				"retryAfter: 30s}", "30", 429},
			{"the family's 503 by default", "{when: {requests: 4, within: 1h}}", "", 503},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := bmcLadder(t, strings.Replace(stepped, "refusing: {when: {requests: 4, within: 1h}}",
					"refusing: "+c.refusing, 1))
				reachRefusing(t, r)
				got := refused(t, r, root, c.status)
				retry, n := value(got.Headers, "Retry-After")
				if c.retry == "" && n != 0 || c.retry != "" && (n != 1 || retry != c.retry) {
					t.Errorf("the refusal carries %d Retry-After %q, want %q", n, retry, c.retry)
				}
				log := r.n.Sim().Log()
				if e := log[len(log)-1]; e.Path != root || e.Status != c.status {
					t.Errorf("the last request logged is %s at %d, want the refusal of %s at %d", e.Path, e.Status, root,
						c.status)
				}
				refused(t, r, root, c.status)
				wantLoad(t, r, "bmc", "silent", "past the third threshold, whatever the refusal's form")
			})
		}
	})
}

// levelsLadder is the levels machine whose BMC climbs ladder at each of its levels.
func levelsLadder(t *testing.T, ladder string) rig {
	t.Helper()
	var changes []machines.Change
	for _, set := range []string{"L1", "L2"} {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+set+".yaml", "capabilities:\n",
			"capabilities:\n  load: "+ladder+"\n"))
	}
	return levelRig(t, "levels", changes...)
}

// dialled are up to n connections to the Redfish port of r that send nothing, closed as the test ends. A connection the
// rig still holds may count on the ladder, so a dial can meet a process the count already restarted: dialling ends there.
func dialled(t *testing.T, r *replay, n int) []net.Conn {
	t.Helper()
	var out []net.Conn
	for range n {
		c, err := net.Dial("tcp", r.n.RedfishAddr().String())
		if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) {
			break
		}
		testkit.Must(t, err)
		t.Cleanup(func() { c.Close() })
		out = append(out, c)
	}
	return out
}

// rawGet sends GET path on a connection of its own, and gives the status it is answered with: 0 for none.
func rawGet(t *testing.T, r *replay, path string) <-chan int {
	t.Helper()
	got := make(chan int, 1)
	c, _ := raw(t, r.n)
	testkit.Must(t, c.SetReadDeadline(time.Now().Add(nodetest.Failsafe)))
	// The answer may come after the test has ended, which closes c: the reader uses nothing of t's.
	go func() {
		if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
			got <- 0
			return
		}
		line, _ := bufio.NewReader(c).ReadString('\n')
		_, code, _ := strings.Cut(line, " ")
		status, _ := strconv.Atoi(code[:min(3, len(code))])
		got <- status
	}()
	return got
}

// ended fails unless the node closes c, which sends nothing, before the failsafe.
func ended(t *testing.T, c net.Conn) {
	t.Helper()
	testkit.Must(t, c.SetReadDeadline(time.Now().Add(nodetest.Failsafe)))
	if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a connection the node should have let go of read %v", err)
	}
}

// twoAsks is a ladder whose last state the second request reaches, and recovers from by even chance.
const twoAsks = "{last: {when: {requests: 1, within: 1h}, recovers: 0.5}}"

// lastOf reaches the last state of a BMC that climbs twoAsks, and says whether it recovered.
func lastOf(t *testing.T, r *replay, recovered <-chan struct{}) bool {
	t.Helper()
	if status := nodetest.Within(t, rawGet(t, r, root)); status != 200 {
		t.Fatalf("the first request = %d, want 200", status)
	}
	rawGet(t, r, root)
	return landed(t, r, recovered)
}
