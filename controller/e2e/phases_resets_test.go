// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

const (
	boardSlot = statekey.Key("board1.firmware.applying")
	boardPend = statekey.Key("board1.firmware.pending")
)

var (
	bmcReset  = machine.Reset{Target: "bmc", Class: machine.ControllerReset}
	hostReset = machine.Reset{Target: "host", Class: machine.HostReset}
	dcCycle   = machine.Reset{Target: "host", Class: machine.DCCycle}

	inTransition = machine.Result{Outcome: machine.Refused, Constraint: machine.InTransition}
	underWay     = machine.Result{Outcome: machine.Applied, Constraint: machine.InTransition}
)

// restarting is the phased service whose controller makes the resets by itself that activate the gpu's and the board's image.
// Its machine tells of each reset it is asked for, answers one of its computer with the next of answers, or takes it, and then
// has active what waits for a reset of its class.
type restarting struct {
	*flashed
	asked chan machine.Reset
}

func restartRig(t *testing.T, gpu, board machine.Reset, answers []machine.Result, opts ...controller.Option) *restarting {
	t.Helper()
	return restartRigOf(t, restartedBy(gpu, board), answers, opts...)
}

// busy is how the service refuses another update until it has made the resets it owes.
var busy = refusalOf(503, profile.Redfish, "ServiceTemporarilyUnavailable")

// restartedBy is the phased service whose controller resets by itself, by gpu and by board for the image of each.
func restartedBy(gpu, board machine.Reset) update.Config {
	cfg := phased()
	by := map[string]machine.Reset{"gpu1": gpu, "board1": board}
	cfg.Rule = func(c, _ string) update.FlashRule { return update.FlashRule{Reset: by[c]} }
	cfg.Busy = "busy"
	cfg.Refusals["busy"] = update.Refusal{Now: &busy.V}
	return cfg
}

func restartRigOf(t *testing.T, cfg update.Config, answers []machine.Result, opts ...controller.Option) *restarting {
	t.Helper()
	r := &restarting{flashed: flashRigOf(t, cfg, opts...), asked: make(chan machine.Reset, 64)}
	r.m.Script(func(c machine.Command, s machine.Instant) (machine.Result, []machine.Change) {
		switch a := c.Act.(type) {
		case machine.Flash:
			var out []machine.Change
			for _, im := range a.Images {
				out = append(out, holding(statekey.Slot(im.Component, im.Firmware, statekey.Applying), im.Version))
			}
			return machine.Result{Outcome: machine.Applied}, out
		case machine.Reset:
			res := machine.Result{Outcome: machine.Applied}
			if len(answers) > 0 && a.Class != machine.ControllerReset {
				res, answers = answers[0], answers[1:]
			}
			r.asked <- a
			if res != (machine.Result{Outcome: machine.Applied}) {
				return res, nil
			}
			var out []machine.Change
			for _, part := range []string{"gpu1", "board1"} {
				reset := cfg.Rule(part, "firmware").Reset
				pend := statekey.Slot(part, "firmware", statekey.Pending)
				if v, held := s.Value(pend); held && fw.Realises(string(reset.Class), string(a.Class)) {
					out = append(out, dropped(pend), holding(statekey.Slot(part, "firmware", statekey.Active), v.Text))
				}
			}
			return res, out
		}
		return machine.Result{Outcome: machine.Invalid}, nil
	})
	return r
}

// applied has the machine end the apply of both images of imgTwo.
func (r *restarting) applied(t *testing.T) (task string) {
	t.Helper()
	task, _, _, _ = taskOf(t, r.push(pushURI, imgTwo))
	r.clk.Advance(verifyFor)
	r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuPend, "v3"),
		dropped(boardSlot), holding(boardPend, "b7"))
	return task
}

func (r *restarting) wantAsked(t *testing.T, what string, want ...machine.Reset) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-r.asked:
			if got != w {
				t.Fatalf("%s: the machine was asked for %+v, want %+v", what, got, w)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the machine was not asked for %+v", what, w)
		}
	}
}

// turned waits for what the controller does by itself, and has begun, to be over.
func (r *restarting) turned() { r.sim.Pause()() }

// wantFree holds that the controller has no reset left to make: it takes another update, and has asked for no more.
func (r *restarting) wantFree(t *testing.T, what string) {
	t.Helper()
	r.turned()
	if a := r.push(pushURI, imgGood); a.Status != 202 {
		t.Errorf("%s: another update = %d, want it taken", what, a.Status)
	}
	if len(r.asked) > 0 {
		t.Errorf("%s: the machine was asked for %+v, want nothing more", what, <-r.asked)
	}
}

func TestControllerRestartsItself(t *testing.T) {
	t.Run("T-UPDATE-005", func(t *testing.T) {
		r := restartRig(t, bmcReset, bmcReset, nil)
		token, _ := r.login(admin)
		task := r.applied(t)
		r.wantAsked(t, "applied", bmcReset)
		r.settles(t, update.RunCompleted, update.PhaseDone)
		r.turned()
		r.wantDown("a read as it restarts", r.do("GET", sys1, "", basicFor(admin)))
		r.clk.Advance(bootPause)
		if a := r.do("GET", sys1, "", bearing(token)); a.Status != 401 {
			t.Errorf("a session of before the restart = %d, want it gone", a.Status)
		}
		if a := r.do("GET", task, "", basicFor(admin)); a.Status != 404 {
			t.Errorf("the Task after the restart = %d, want it gone", a.Status)
		}
		r.wantFree(t, "started again")
	})
	t.Run("it restarts as gracefully as by its manager's action, keeping what that keeps", func(t *testing.T) {
		cfg := restartedBy(bmcReset, bmcReset)
		ws := withReset(writesWith(families[0].forms, nil))
		ws.Update, ws.ResetKeepsSessions = &cfg, true
		r := restartRigOf(t, cfg, nil, controller.WithWrites(ws))
		token, _ := r.login(admin)
		r.wantDone("a write of a stored property", r.write("PATCH", sys1, `{"AssetTag":"rack-7"}`))
		r.applied(t)
		r.wantAsked(t, "applied", bmcReset)
		r.turned()
		r.clk.Advance(bootPause)
		a := r.do("GET", sys1, "", bearing(token))
		if tag, _ := valueAt(t, a, "/AssetTag"); a.Status != 200 || tag != `"rack-7"` {
			t.Errorf("a read by a session of before the restart = %d with the tag %s, want both kept", a.Status, tag)
		}
	})
	t.Run("the computer's reset comes before its own, the stronger of two alone", func(t *testing.T) {
		for _, c := range []struct {
			name       string
			gpu, board machine.Reset
			want       []machine.Reset
		}{
			{"its own and its computer's", bmcReset, hostReset, []machine.Reset{hostReset, bmcReset}},
			{"its computer's and its own", hostReset, bmcReset, []machine.Reset{hostReset, bmcReset}},
			{"a reset, then a cycle", hostReset, dcCycle, []machine.Reset{dcCycle}},
			{"a cycle, then a reset", dcCycle, hostReset, []machine.Reset{dcCycle}},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := restartRig(t, c.gpu, c.board, nil)
				r.applied(t)
				r.wantAsked(t, "applied", c.want...)
				r.settles(t, update.RunCompleted, update.PhaseDone)
				r.clk.Advance(bootPause)
				r.wantFree(t, "completed")
			})
		}
	})
	t.Run("an image that no reset of its own activates waits on, past the reset for another", func(t *testing.T) {
		r := restartRig(t, hostReset, machine.Reset{}, nil)
		r.applied(t)
		r.wantAsked(t, "applied", hostReset)
		r.settles(t, update.RunRunning, update.PhaseActivate)
		r.wantFree(t, "with the board's image waiting")
		if run := r.run(t); run.State != update.RunRunning || run.Phase != update.PhaseActivate {
			t.Errorf("the run is %s in %s, want it to wait on", run.State, run.Phase)
		}
	})
	t.Run("a reset is asked for again while the computer is in a transition, the controller busy", func(t *testing.T) {
		for _, first := range []machine.Result{inTransition, underWay} {
			for name, end := range map[string]func(*restarting){
				"as the machine moves on": func(r *restarting) {
					r.m.Publish(ticked, machine.Change{Key: "q:pulse", Value: ok("1")})
				},
				"a second later, where the machine shows nothing": func(r *restarting) {
					testkit.Must(t, r.clk.BlockUntil(1, 30*time.Second))
					r.clk.Advance(time.Second)
				},
			} {
				t.Run(string(first.Outcome)+" "+name, func(t *testing.T) {
					r := restartRig(t, bmcReset, hostReset, []machine.Result{first})
					r.applied(t)
					r.wantAsked(t, "in the transition", hostReset)
					r.wantRefusal("another update, which the reset to come would end", r.push(pushURI, imgGood), busy)
					end(r)
					r.wantAsked(t, "after it", hostReset, bmcReset)
					r.settles(t, update.RunCompleted, update.PhaseDone)
				})
			}
		}
	})
	t.Run("a computer's reset refused for another reason leaves its image waiting, and is asked for once", func(t *testing.T) {
		r := restartRig(t, bmcReset, hostReset, []machine.Result{{Outcome: machine.Refused, Constraint: "psu-min"}})
		r.applied(t)
		r.wantAsked(t, "applied", hostReset, bmcReset)
		r.clk.Advance(bootPause)
		r.after(time.Minute)
		r.wantFree(t, "after the refusal")
		if run := r.run(t); run.State != update.RunRunning || run.Phase != update.PhaseActivate {
			t.Errorf("the run is %s in %s, want the board's image to wait still", run.State, run.Phase)
		}
	})
	t.Run("a reset by another as it waits its turn is enough", func(t *testing.T) {
		var r *restarting
		r = restartRig(t, hostReset, hostReset, nil, controller.WithItself(func(do func()) {
			r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v3"),
				dropped(boardPend), holding("board1.firmware.active", "b7"))
			do()
		}))
		r.applied(t)
		r.settles(t, update.RunCompleted, update.PhaseDone)
		r.wantFree(t, "activated by another")
	})
	t.Run("an update that ends as the reset waits its turn has none made", func(t *testing.T) {
		for name, end := range map[string]func(*testing.T, *restarting){
			"by a reset of the controller": func(t *testing.T, r *restarting) {
				r.sim.Reset()
				r.wantAsked(t, "reset", bmcReset)
				r.clk.Advance(bootPause)
			},
			"by a crash":   func(_ *testing.T, r *restarting) { r.sim.Crashed() },
			"by a restore": func(t *testing.T, r *restarting) { testkit.Must(t, r.sim.Restore(r.sim.Save())) },
			"by the controller that replaces it, whose own it is": func(t *testing.T, r *restarting) {
				cfg := r.cfg
				r.successor(t, cfg).sim.Continue(r.sim)
				r.wantAsked(t, "replaced", hostReset)
			},
		} {
			t.Run(name, func(t *testing.T) {
				var r *restarting
				over := make(chan struct{})
				r = restartRig(t, hostReset, machine.Reset{}, nil, controller.WithItself(func(do func()) {
					end(t, r)
					do()
					over <- struct{}{}
				}))
				r.applied(t)
				select {
				case <-over:
				case <-time.After(30 * time.Second):
					t.Fatal("the reset did not come to its turn")
				}
				if len(r.asked) > 0 {
					t.Errorf("the machine was asked for %+v after it, want nothing", <-r.asked)
				}
			})
		}
	})
	t.Run("two controllers that update at once each make theirs", func(t *testing.T) {
		var operator sync.Mutex // which a node holds over what any of its controllers does by itself
		turn := controller.WithItself(func(do func()) {
			operator.Lock()
			defer operator.Unlock()
			do()
		})
		cfg := restartedBy(bmcReset, hostReset)
		imgBoard := []byte("board-image")
		cfg.Catalogue[sumOf(imgBoard)] = update.Image{Sets: map[string]string{"board.firmware": "b7"}}
		r := restartRigOf(t, cfg, nil, turn)
		other := r.successorOn(t, r.m, &cfg, turn, controller.WithBootTime("bmc2", bootPause))
		taskOf(t, r.push(pushURI, imgGood))
		taskOf(t, other.push(pushURI, imgBoard))
		r.clk.Advance(verifyFor)
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuPend, "v2"),
			dropped(boardSlot), holding(boardPend, "b7"))
		for range 2 {
			select {
			case <-r.asked:
			case <-time.After(30 * time.Second):
				t.Fatal("the machine was not asked for a reset by each")
			}
		}
		from := map[machine.Reset]string{}
		for _, c := range r.m.Commands() {
			if by, is := c.Act.(machine.Reset); is {
				from[by] += c.From.ID
			}
		}
		if want := map[machine.Reset]string{bmcReset: "bmc", hostReset: "bmc2"}; !maps.Equal(from, want) {
			t.Errorf("the resets were asked for by %v, want %v", from, want)
		}
	})
	t.Run("it waits for the write under way", func(t *testing.T) {
		waited := make(chan struct{}, 64)
		defer controller.OnWait(func() { waited <- struct{}{} })()
		r := restartRig(t, bmcReset, bmcReset, nil)
		id := r.armed(t, update.Stalling{Phase: update.PhaseActivate})
		r.applied(t)
		r.stalledAt(t, update.PhaseActivate)
		give := r.sim.Pause()
		testkit.Must(t, r.cfg.Ledger.ClearStall(id))
		select {
		case <-waited:
		case a := <-r.asked:
			t.Errorf("the machine was asked for %+v in the turn of another", a)
		case <-time.After(30 * time.Second):
			t.Error("the reset did not come to wait for its turn")
		}
		give()
		r.settles(t, update.RunCompleted, update.PhaseDone)
	})
	t.Run("the controller that replaces it makes the reset it owed", func(t *testing.T) {
		r := restartRig(t, hostReset, hostReset, []machine.Result{inTransition})
		r.sim.Reset() // the life the update begins in is not the controller's first
		r.wantAsked(t, "reset", bmcReset)
		r.clk.Advance(bootPause)
		r.applied(t)
		r.wantAsked(t, "in the transition", hostReset)
		next := r.successorOn(t, r.m, nil)
		next.sim.Continue(r.sim)
		r.wantAsked(t, "replaced", hostReset)
		r.settles(t, update.RunCompleted, update.PhaseDone)
	})
	t.Run("the controller that replaces it, taking no update itself, makes none once it", func(t *testing.T) {
		for name, end := range map[string]func(*testing.T, *restarting, *wrig){
			"was reset": func(t *testing.T, r *restarting, next *wrig) {
				next.sim.Reset()
				r.wantAsked(t, "reset as it waits its turn", bmcReset)
				r.clk.Advance(bootPause)
			},
			"crashed": func(_ *testing.T, _ *restarting, next *wrig) { next.sim.Crashed() },
		} {
			t.Run(name, func(t *testing.T) {
				r := restartRig(t, hostReset, hostReset, []machine.Result{inTransition})
				r.applied(t)
				r.wantAsked(t, "in the transition", hostReset)
				over := make(chan struct{})
				var next *wrig
				next = r.successorOn(t, r.m, nil, controller.WithItself(func(do func()) {
					end(t, r, next)
					do()
					close(over)
				}))
				next.sim.Continue(r.sim)
				<-over
				if len(r.asked) > 0 {
					t.Errorf("the machine was asked for %+v by a controller that forgot the update, want nothing", <-r.asked)
				}
			})
		}
	})
	t.Run("the controller that replaces it makes none that was refused", func(t *testing.T) {
		r := restartRig(t, hostReset, machine.Reset{}, []machine.Result{{Outcome: machine.Refused, Constraint: "psu-min"}})
		r.applied(t)
		r.wantAsked(t, "refused", hostReset)
		r.turned()
		from := r.sim
		r.wrig = r.successor(t, r.cfg)
		r.sim.Continue(from)
		r.wantFree(t, "replaced after the refusal")
	})
	t.Run("an update that waits for another's reset does nothing by itself", func(t *testing.T) {
		var acts atomic.Int32
		r := restartRig(t, machine.Reset{}, machine.Reset{}, nil, controller.WithItself(func(do func()) { acts.Add(1); do() }))
		r.applied(t)
		r.settles(t, update.RunRunning, update.PhaseActivate)
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v3"))
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(boardPend),
			holding("board1.firmware.active", "b7"))
		r.settles(t, update.RunCompleted, update.PhaseDone)
		if n := acts.Load(); n != 0 {
			t.Errorf("the controller took %d turns of its own, want none", n)
		}
	})
	t.Run("a stall in the activation holds the reset back until it is cleared", func(t *testing.T) {
		r := restartRig(t, bmcReset, bmcReset, nil)
		id := r.armed(t, update.Stalling{Phase: update.PhaseActivate})
		r.applied(t)
		r.stalledAt(t, update.PhaseActivate)
		r.clk.Advance(time.Hour)
		if len(r.asked) > 0 {
			t.Fatalf("the machine was asked for %+v in the stall, want nothing", <-r.asked)
		}
		testkit.Must(t, r.cfg.Ledger.ClearStall(id))
		r.wantAsked(t, "cleared", bmcReset)
		r.settles(t, update.RunCompleted, update.PhaseDone)
	})
	t.Run("a controller that is down makes it once it is up again, as it has forgotten nothing", func(t *testing.T) {
		tried := make(chan struct{}, 64)
		r := restartRig(t, hostReset, hostReset, nil, controller.WithImage("bmc1"),
			controller.WithItself(func(do func()) { do(); tried <- struct{}{} }))
		dark := holding(statekey.Faulted("bmc1", statekey.FaultDark), "")
		taskOf(t, r.push(pushURI, imgTwo))
		r.clk.Advance(verifyFor)
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuPend, "v3"),
			dropped(boardSlot), holding(boardPend, "b7"), dark)
		select {
		case <-tried:
		case <-time.After(30 * time.Second):
			t.Fatal("the reset did not come to its turn")
		}
		if len(r.asked) > 0 {
			t.Errorf("the machine was asked for %+v by a controller that is down, want nothing", <-r.asked)
		}
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(dark.Key))
		r.wantAsked(t, "up again", hostReset)
		r.settles(t, update.RunCompleted, update.PhaseDone)
	})
}

// The Task of an update that waits to be activated is in the state the set gives, and no other phase's Task is.
func TestActivateState(t *testing.T) {
	cfg := phased()
	cfg.Phases.ActivateState = "Pending"
	f := flashRigOf(t, cfg)
	loc, state, _, _ := taskOf(t, f.push(pushURI, imgGood))
	if state != "Running" {
		t.Errorf("in its verify the Task is %s, want it running", state)
	}
	f.after(verifyFor)
	if st, _, _ := f.task(t, loc); st != `"Running"` {
		t.Errorf("in its apply the Task is %s, want it running", st)
	}
	f.applyDone("v2")
	f.settles(t, update.RunRunning, update.PhaseActivate)
	waits := func(what string, w *wrig) {
		t.Helper()
		a := w.read(loc)
		st, _ := valueAt(t, a, "/TaskState")
		pc, _ := valueAt(t, a, "/PercentComplete")
		_, ended := valueAt(t, a, "/EndTime")
		if st != `"Pending"` || pc != "75" || ended {
			t.Errorf("%s the Task is %s at %s, ended %v; want it pending", what, st, pc, ended)
		}
	}
	waits("applied,", f.wrig)
	next := f.successor(t, phased())
	next.sim.Continue(f.sim)
	waits("at a level whose set gives none,", next)
	f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
	f.settles(t, update.RunCompleted, update.PhaseDone)
	a := next.read(loc)
	if st, _ := valueAt(t, a, "/TaskState"); st != `"Completed"` {
		t.Errorf("activated, the Task is %s, want it completed", st)
	}
}
