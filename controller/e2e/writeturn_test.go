// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// TestOperatorTurns has an operator's call made from inside a PATCH, where the PATCH has passed its gates: the call
// must wait for the PATCH to end, so that the two take effect in one order or the other.
func TestOperatorTurns(t *testing.T) {
	for _, c := range []struct {
		what string
		call func(*controller.Sim)
		want func(w *wrig)
	}{
		{"lockdown", func(s *controller.Sim) { s.Lockdown(true) }, func(w *wrig) {
			w.wantStore("the PATCH then the lockdown", kept(syslog, "/SyslogServer", `"late"`))
			w.wantRefusal("a PATCH after the lockdown", w.write("PATCH", syslog, `{"EnableSyslog":true}`), formsA.Lockdown)
		}},
		{"factory default", func(s *controller.Sim) { s.FactoryDefault() }, func(w *wrig) {
			w.wantStore("the PATCH then the factory default")
			w.wantNotReady("a PATCH after the factory default", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		}},
		{"reset", func(s *controller.Sim) { s.Reset() }, func(w *wrig) {
			w.wantStore("the PATCH then the reset", kept(syslog, "/SyslogServer", `"late"`))
			w.wantNotReady("a PATCH after the reset", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		}},
		{"restore", func(s *controller.Sim) { _ = s.Restore(controller.Durable{Lockdown: true}) }, func(w *wrig) {
			w.wantStore("the PATCH then the restore")
			w.wantRefusal("a PATCH after the restore", w.write("PATCH", syslog, `{"EnableSyslog":true}`), formsA.Lockdown)
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			var (
				armed   atomic.Bool
				sim     *controller.Sim
				inside  bool
				landed  = make(chan struct{})
				waiting = make(chan struct{})
			)
			restore := controller.OnWait(func() { close(waiting) })
			defer restore()
			owns := func(p string) bool {
				if p == syslog && armed.CompareAndSwap(true, false) {
					go func() {
						c.call(sim)
						close(landed)
					}()
					select {
					case <-landed:
						inside = true
					case <-waiting:
					}
				}
				return false
			}
			spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
				return controller.Answer{Status: 200}
			})}
			w := writeRig(t, families[0], relaying(owns, spy))
			sim = w.sim
			armed.Store(true)
			w.wantDone("the PATCH the call lands in", w.write("PATCH", syslog, `{"SyslogServer":"late"}`))
			<-landed
			if inside {
				t.Fatalf("the %s took effect inside a PATCH under way", c.what)
			}
			c.want(w)
		})
	}
}

// stalling is a machine whose commands wait to be let through, holding nothing of the machine's while they wait.
type stalling struct {
	*machinetest.Machine
	entered, hold chan struct{}
}

func (m *stalling) Do(c machine.Command) machine.Result {
	close(m.entered)
	<-m.hold
	return m.Machine.Do(c)
}

func TestStalledCommand(t *testing.T) {
	clk := clock.NewDriven(epoch)
	inner := machinetest.New(clk, map[statekey.Key]machine.Value{"host.power": ok("On")})
	inner.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
		return machine.Result{Outcome: machine.Applied}, nil
	})
	m := &stalling{Machine: inner, entered: make(chan struct{}), hold: make(chan struct{})}
	sim, err := controller.New(writeTree(), direct, m, clk,
		controller.WithSessions(sessionsFrom([]byte("seed-stall"), []controller.Account{admin}, rulesA)),
		controller.WithWrites(withReset(writesWith(formsA, &recBinder{}))), controller.WithBootTime("bmc", bootPause))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan controller.Answer)
	go func() {
		done <- sim.Do(context.Background(), &controller.Request{Method: "POST", Path: reset1,
			Header: []wire.Header{basicFor(admin)}, Write: handed(t, resetBody("On"))})
	}()
	<-m.entered
	got := sim.Do(context.Background(), &controller.Request{Method: "GET", Path: syslog,
		Header: []wire.Header{basicFor(admin)}})
	if got.Status != 200 || !strings.Contains(string(got.Body), "SyslogServer") {
		t.Errorf("a GET while a machine command stalls = %d %q, want the resource", got.Status, got.Body)
	}
	_ = sim.Save()
	_ = sim.Unmodelled()
	close(m.hold)
	if a := <-done; a.Status != formsA.Done.V.Status {
		t.Errorf("the stalled reset = %d %q, want it applied once let through", a.Status, a.Body)
	}
}

// stallingOn is a machine whose first command waits to be let through, and says when it has met it.
type stallingOn struct {
	*machinetest.Machine
	entered, hold chan struct{}
	once          atomic.Bool
}

func (m *stallingOn) Do(c machine.Command) machine.Result {
	if m.once.CompareAndSwap(false, true) {
		close(m.entered)
		<-m.hold
	}
	return m.Machine.Do(c)
}

// TestWriteWaitsOutAReset pins that a write that waited for the turn of an operator's reset, and so met the controller
// up, is answered not ready once the reset has taken it down: not applied, and not left unanswered. A write under way
// holds the turn, the call waits for it, and the write that follows waits behind the call.
func TestWriteWaitsOutAReset(t *testing.T) {
	for _, call := range []struct {
		what string
		do   func(*controller.Sim)
	}{{"reset", func(s *controller.Sim) { s.Reset() }}, {"factory default", func(s *controller.Sim) { s.FactoryDefault() }}} {
		t.Run(call.what, func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			inner := machinetest.New(clk, map[statekey.Key]machine.Value{"host.power": ok("On")})
			inner.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
				return machine.Result{Outcome: machine.Applied}, nil
			})
			m := &stallingOn{Machine: inner, entered: make(chan struct{}), hold: make(chan struct{})}
			sim, err := controller.New(writeTree(), direct, m, clk,
				controller.WithSessions(sessionsFrom([]byte("seed-turn"), []controller.Account{admin}, rulesA)),
				controller.WithWrites(withReset(writesWith(formsA, &recBinder{}))), controller.WithBootTime("bmc", bootPause))
			if err != nil {
				t.Fatal(err)
			}
			callWaits, writeWaits := make(chan struct{}, 1), make(chan struct{}, 1)
			defer controller.OnWait(func() { callWaits <- struct{}{} })()
			defer controller.OnWriteWait(func() { writeWaits <- struct{}{} })()
			send := func(method, path string, body string) chan controller.Answer {
				out := make(chan controller.Answer, 1)
				go func() {
					out <- sim.Do(context.Background(), &controller.Request{Method: method, Path: path,
						Header: []wire.Header{basicFor(admin)}, Write: handed(t, body)})
				}()
				return out
			}
			under := send("POST", reset1, resetBody("On"))
			<-m.entered
			reset := make(chan struct{})
			go func() {
				call.do(sim)
				close(reset)
			}()
			<-callWaits
			waited := send("PATCH", syslog, `{"EnableSyslog":true}`)
			<-writeWaits
			close(m.hold)
			if a := <-under; a.Status != formsA.Done.V.Status {
				t.Errorf("the write under way = %+v, want it applied", a)
			}
			<-reset
			a := <-waited
			if a.Unanswered || a.Status != formsA.NotReady.V.Status {
				t.Errorf("a write that waited out the %s = %+v, want the not-ready answer", call.what, a)
			}
			w := &wrig{rig: &rig{t: t, sim: sim, clk: clk}, m: inner, f: families[0], binder: &recBinder{}}
			w.wantStore("the write that waited out the " + call.what)
		})
	}
}
