// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
	surf "github.com/sineferro/tyto/view/life"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// darkCrashed is a node whose BMC's own image a cut flash left dark, and whose surface the load of two requests that the
// dark BMC answers none of has crashed: an act is refused on a dark BMC, but its load still counts.
func darkCrashed(t *testing.T) *replay {
	t.Helper()
	trigger := "  surface-life: {redfish: {restart: 45s, triggers: [{when: {requests: 1, within: 1h}, state: crashed}]}}\n"
	r := phasedNode(t, ", applyFor: 1s", ", interrupted: dark",
		machines.Replace(phasedSet, "capabilities:\n", "capabilities:\n"+trigger))
	pushImage(t, r, imageGood)
	r.clk.Advance(verifyTime)
	r.clk.Advance(10 * time.Second)
	adminSend(t, r.n, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
	adminSend(t, r.n, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
	r.clk.Advance(time.Hour)
	for range 2 {
		if _, _, err := r.client.Do(context.Background(), r.request("GET", "/redfish/v1", r.extra), func(_ *wire.Response,
			b io.Reader) error {
			_, err := io.Copy(io.Discard, b)
			return err
		}); err == nil {
			t.Fatal("a controller whose own image is dark answers")
		}
	}
	if got := surfaceState(t, r.n); got != "crashed" {
		t.Fatalf("the surface of the dark BMC is %s after two requests, want the crash its trigger sets", got)
	}
	return r
}

func TestSurfaceResetDark(t *testing.T) {
	t.Run("a reset of a controller whose own image is dark ends its surface's state, though no reset reaches the machine",
		func(t *testing.T) {
			r := darkCrashed(t)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			if got := surfaceState(t, r.n); got != "up" {
				t.Errorf("the surface of a dark BMC is %s after its reset, want up", got)
			}
		})
}

func TestSurfaceDarkImage(t *testing.T) {
	t.Run("a BMC whose own image is dark takes no surface act, and a replace of its part ends its surface's state",
		func(t *testing.T) {
			r := darkCrashed(t)
			adminWant(t, r.n, 409, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"up"}`,
				"controller-dark")
			if got := surfaceState(t, r.n); got != "crashed" {
				t.Fatalf("the surface is %s after a refused act, want crashed", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"bmc","serial":"SN-0002"}`)
			if got := surfaceState(t, r.n); got != "up" {
				t.Errorf("the surface is %s once the dark part is replaced, want up with the controller's fresh boot", got)
			}
			setSurface(t, r, "stuck", "")
			if got := surfaceState(t, r.n); got != "stuck" {
				t.Errorf("the surface of a BMC lit again is %s after an act, want stuck", got)
			}
		})
}

// oneRequest is a life that is stuck by the request after the first, which is held by the state it sets.
const oneRequest = "{restart: 45s, triggers: [{when: {requests: 1, within: 1h}, state: stuck}]}"

// statusWith is statusOf with a body.
func statusWith(r *replay, method, path, body string) int {
	drain := func(_ *wire.Response, b io.Reader) error { _, err := io.Copy(io.Discard, b); return err }
	resp, _, err := r.client.Do(context.Background(), r.request(method, path, r.extra, body), drain)
	if err != nil {
		return 0
	}
	return resp.Status
}

func TestSurfaceStuckServed(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("a stuck surface at the node", func(t *testing.T) {
		t.Run("the controller logs nothing of a request held while stuck", func(t *testing.T) {
			r := modelServed(t, rigs(oneRequest))
			if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Fatalf("GET before the hold = %d", got.Status)
			}
			logged := len(requestsAt(t, r.n))
			done := make(chan int, 1)
			go func() { done <- r.statusOf("GET", "/redfish/v1") }()
			awaitSurface(t, r.n, surf.Stuck) // the request fired the trigger, and meets the state it set
			if n := len(requestsAt(t, r.n)); n != logged {
				t.Errorf("the controller logged %d requests while stuck, want the %d before", n, logged)
			}
			wantSet(t, r.n, "up", "")
			if code := nodetest.Within(t, done); code != 200 {
				t.Errorf("the held request answered %d once the surface was up, want 200", code)
			}
		})
	})
}

func TestSurfaceStuckWrites(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("a write held by a stuck surface at the node", func(t *testing.T) {
		const reset = levelsHost + "/Actions/ComputerSystem.Reset"
		t.Run("a write held while stuck is not taken by the machine, and is taken once the surface is up", func(t *testing.T) {
			r := modelServed(t, rigs(oneRequest))
			if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Fatalf("GET before the trigger = %d", got.Status)
			}
			before := hostPower(t, r)
			done := make(chan int, 1)
			go func() { done <- statusWith(r, "POST", reset, `{"ResetType":"ForceOff"}`) }()
			awaitSurface(t, r.n, surf.Stuck) // the write fired the trigger, and meets the state it set
			if got := hostPower(t, r); got != before {
				t.Errorf("the machine's power is %s while the write is held, want it as before, %s", got, before)
			}
			wantSet(t, r.n, "up", "")
			if code := nodetest.Within(t, done); code/100 != 2 {
				t.Errorf("the held write answered %d once the surface was up, want a success", code)
			}
			if got := hostPower(t, r); got == before {
				t.Errorf("the machine's power is still %s after the held write went on", got)
			}
		})
	})
}

// hostPower is the power the levels machine's BMC powers is at in r's machine, read from the machine itself and not
// through the surface that holds the write.
func hostPower(t *testing.T, r *replay) string {
	t.Helper()
	m := machines.Named(t, "levels")
	computer := m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Wiring[string(answerer.BMC)].Power
	v, _ := r.n.Machine().View().Value(machine.Region(computer, machine.PowerRegion))
	return v.Text
}

// opened is a connection the node's listener took and a request it answered, left open to count among those the listener
// holds.
func opened(t *testing.T, r *replay) {
	t.Helper()
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	testkit.Must(t, err)
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(surfaceWait))
	_, err = c.Write([]byte("GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\n\r\n"))
	testkit.Must(t, err)
	_, err = bufio.NewReader(c).ReadString('\n')
	testkit.Must(t, err)
}

func TestSurfaceTriggersServed(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("triggers at the node", func(t *testing.T) {
		t.Run("the connection that makes more than the count open meets the state, and again once up", func(t *testing.T) {
			r := modelServed(t, rigs("{restart: 45s, triggers: [{when: {connections: 2}, state: stuck}]}"))
			opened(t, r)
			opened(t, r)
			wantState(t, r.n, "up")
			hs := startedTLS(t, r.n)
			st := awaitSurface(t, r.n, surf.Stuck)
			if st.Cause != (surf.Cause{By: surf.ByTrigger}) {
				t.Errorf("the surface is stuck by %+v, want trigger 0", st.Cause)
			}
			row := wantState(t, r.n, "stuck")
			if row.By != "trigger" || row.Trigger == nil || *row.Trigger != 0 || row.Until != nil {
				t.Errorf("status lists %+v, want stuck by trigger 0, with no end", row)
			}
			wantSet(t, r.n, "up", "")
			if err := <-hs; err != nil {
				t.Errorf("the connection that fired the trigger was not handshaken once the surface was up: %v", err)
			}
			hs = startedTLS(t, r.n)
			if again := awaitSurface(t, r.n, surf.Stuck); !again.Since.Equal(st.Since) || again.Cause.By != surf.ByTrigger {
				t.Errorf("the surface is %+v after the trigger fired again", again)
			}
			wantSet(t, r.n, "up", "")
			<-hs
		})
	})
}

func TestSurfaceEnded(t *testing.T) {
	t.Parallel()
	rigs := surfaceRigs(t)
	t.Run("T-MODEL-429", func(t *testing.T) {
		m := machines.Named(t, "levels")
		boot := bootOf(t, m, "bmc")
		pl := m.PlatformAt(t, m.Bundles(t)[0])
		computer := `{"computer":"` + nodetest.OnlyKey(t, "computers", pl.Hardware.Computers) + `"}`
		for name, end := range map[string]func(t *testing.T, r *replay){
			"a reset of the controller": func(t *testing.T, r *replay) {
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			},
			"an AC loss": func(t *testing.T, r *replay) {
				operated(t, r.n, "ac-loss", feedBody(t, m))
			},
			"an AC cycle": func(t *testing.T, r *replay) { operated(t, r.n, "ac-cycle", computer) },
		} {
			for _, state := range []string{"stuck", "crashed"} {
				t.Run(name+" ends a "+state+" surface, which is up with the controller", func(t *testing.T) {
					r := modelServed(t, rigs(plainLife))
					wantSet(t, r.n, state, "")
					end(t, r)
					wantState(t, r.n, "up")
					if name == "an AC loss" {
						return // the controllers have no power to answer with
					}
					advancedBy(t, r.n, boot.String())
					if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
						t.Errorf("GET /redfish/v1 once the controller booted = %d, want 200", got.Status)
					}
				})
			}
		}
		t.Run("a reset of the controller counts the load afresh, even of an up surface", func(t *testing.T) {
			r := modelServed(t, rigs("{restart: 45s, triggers: [{when: {requests: 3, within: 1h}, state: stuck}]}"))
			for range 3 {
				r.fetch(t, "GET", "/redfish/v1")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			advancedBy(t, r.n, boot.String())
			for range 3 {
				if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
					t.Fatalf("GET after the reset = %d, want 200", got.Status)
				}
			}
			wantState(t, r.n, "up")
		})
		t.Run("a stuck surface holds neither a reset of the controller nor a level move nor the node's end", func(t *testing.T) {
			r := modelServed(t, rigs(oneRequest))
			c, br := answered(t, r.n)
			sendRoot(t, c)
			awaitSurface(t, r.n, surf.Stuck) // the request fired the trigger, and is held
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if line, err := br.ReadString('\n'); err == nil {
				t.Errorf("a request held by a stuck surface was answered at the level the node left: %q", line)
			}
			wantState(t, r.n, "up")
			// The node's end, with a connection held, is the test's cleanup: Serve must return.
			wantSet(t, r.n, "stuck", "")
			startedTLS(t, r.n)
		})
	})
}

func TestSurfaceNodeLife(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("the node's life ends", func(t *testing.T) {
		for _, state := range []string{"stuck", "crashed"} {
			t.Run("a panic that ends the node's life ends a "+state+" surface, and its timers", func(t *testing.T) {
				r := modelServed(t, rigs(plainLife))
				addr := r.n.RedfishAddr().String()
				waiting := r.clk.Waiters()
				wantSet(t, r.n, state, "1h")
				var armed atomic.Bool
				armed.Store(true)
				faulting(t, func(_ int, unit string) {
					if unit == "admin" && armed.CompareAndSwap(true, false) {
						panic("a bug in the operator's listener")
					}
				})
				if resp, err := http.Get("http://" + r.n.AdminAddr().String() + "/admin/v1/status"); err == nil {
					resp.Body.Close()
				}
				servingAgain(t, addr)
				if st := r.n.Surface().Status().State; st != surf.Up {
					t.Errorf("the surface is %s in the node's next life, want up", st)
				}
				if f := r.n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindPanic {
					t.Errorf("failures %+v, want the one panic that ended the life", f)
				}
				wantState(t, r.n, "up")
				if got := r.clk.Waiters(); got != waiting {
					t.Errorf("the clock holds %d timers after the restart, want the %d before the surface had any", got, waiting)
				}
			})
		}
	})
	t.Run("a move leaves no timer of the surface it left", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		waiting := r.clk.Waiters()
		wantSet(t, r.n, "stuck", "1h")
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got := r.clk.Waiters(); got != waiting {
			t.Errorf("the clock holds %d timers after the moves, want the %d before the surface had any", got, waiting)
		}
	})
}

// gateHeld holds node 1's gate the next time it comes to look at its surface after arm is called, until a settle waits
// for it: an act that changed the surface and did not wait for its socket is answered with the old socket in place.
func gateHeld(t *testing.T) (arm func()) {
	t.Helper()
	var (
		mu       sync.Mutex
		held     bool
		let      func()
		released = make(chan struct{})
	)
	faulting(t, func(node int, unit string) {
		if node != 1 {
			return
		}
		mu.Lock()
		hold, wait, done := held && unit == "suiting", released, let
		if hold {
			held = false
		}
		mu.Unlock()
		switch {
		case unit == "settling" && done != nil:
			done()
		case hold:
			<-wait
		}
	})
	return func() {
		mu.Lock()
		defer mu.Unlock()
		held, let = true, sync.OnceFunc(func() { close(released) })
		t.Cleanup(let)
	}
}

func TestSurfaceSettled(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("an act is answered with the socket as the surface it changed says", func(t *testing.T) {
		refused := func(t *testing.T, r *replay) {
			t.Helper()
			wantRefused(t, r.n.RedfishAddr().String(), "the act is answered")
		}
		listened := func(t *testing.T, r *replay) {
			t.Helper()
			c, err := net.Dial("tcp", r.n.RedfishAddr().String())
			if err != nil {
				t.Errorf("a connection made as the act is answered = %v, want it taken", err)
				return
			}
			c.Close()
		}
		for name, c := range map[string]struct {
			before func(t *testing.T, r *replay)
			act    func(t *testing.T, r *replay)
			want   func(t *testing.T, r *replay)
		}{
			"a set": {func(*testing.T, *replay) {}, func(t *testing.T, r *replay) { wantSet(t, r.n, "crashed", "") }, refused},
			"an advance that ends a stuck state": {func(t *testing.T, r *replay) { wantSet(t, r.n, "stuck", "1m") },
				func(t *testing.T, r *replay) { advancedBy(t, r.n, "1m") }, refused},
			"a reset of the controller": {func(t *testing.T, r *replay) { wantSet(t, r.n, "crashed", "") },
				func(t *testing.T, r *replay) {
					adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
				}, listened},
			"a level move": {func(t *testing.T, r *replay) { wantSet(t, r.n, "crashed", "") },
				func(t *testing.T, r *replay) { adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`) }, listened},
		} {
			t.Run(name, func(t *testing.T) {
				r := modelServed(t, rigs(plainLife))
				arm := gateHeld(t)
				c.before(t, r)
				arm()
				c.act(t, r)
				c.want(t, r)
			})
		}
	})
}

func TestSurfaceSelfLevelled(t *testing.T) {
	t.Run("a move the node makes by itself, its surface stuck, is made and serves the new level", func(t *testing.T) {
		w, _, release := watched(t, "")
		defer release()
		r := modelServed(t, levelRig(t, "levels", surfacing(levelsL1, oneRequest), surfacing(levelsL2, plainLife)))
		c, br := answered(t, r.n)
		sendRoot(t, c)
		awaitSurface(t, r.n, surf.Stuck) // the request fired the trigger, and is held
		written(t, r.n, imageL2)
		nodetest.Within(t, w.decided)
		if at := r.n.Bundle(); at != "b2" {
			t.Fatalf("the node is at %s once it has judged the write, want b2", at)
		}
		if line, err := br.ReadString('\n'); err == nil {
			t.Errorf("a request held by a stuck surface was answered at the level the node left: %q", line)
		}
		wantState(t, r.n, "up")
		if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
			t.Errorf("GET /redfish/v1 at the new level = %d, want 200", got.Status)
		}
	})
}

func TestSurfaceMoved(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("a connection made while the node moves, the surface it left having restarted, is served", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		wantSet(t, r.n, "crashed", "")
		wantSet(t, r.n, "up", "")
		servingAgain(t, r.n.RedfishAddr().String()) // so that the move has a life serving to stop
		var armed, dialled atomic.Bool
		held, accepted, release := make(chan struct{}), make(chan struct{}, 8), make(chan struct{})
		stopped := make(chan struct{}, 1)
		faulting(t, func(node int, unit string) {
			switch {
			case node != 1:
			case unit == "stopped":
				select {
				case stopped <- struct{}{}:
				default:
				}
			case unit == "accepted" && dialled.Load():
				accepted <- struct{}{}
			case unit == "suiting" && armed.CompareAndSwap(true, false):
				held <- struct{}{}
				<-release
			}
		})
		armed.Store(true)
		moved := make(chan int, 1)
		go func() {
			code, _, _ := nodetest.AdminSent(r.n, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			moved <- code
		}()
		nodetest.Within(t, held) // the gate has yet to see the surface of the new level, which has counted no restart
		// A connection the life left takes before it stops is refused with it, the move made; one made after is the new
		// life's.
		nodetest.Within(t, stopped)
		dialled.Store(true)
		hs := startedTLS(t, r.n)
		nodetest.Within(t, accepted)
		close(release)
		if err := <-hs; err != nil {
			t.Errorf("a connection made as the node moved ended its handshake with %v, want it served", err)
		}
		if code := nodetest.Within(t, moved); code != 204 {
			t.Errorf("the move = %d, want 204", code)
		}
	})
}
