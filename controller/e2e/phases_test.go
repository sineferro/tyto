// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	gpuSlot   = machine.Key("gpu1.firmware.applying")
	gpuPend   = machine.Key("gpu1.firmware.pending")
	gpuAct    = machine.Key("gpu1.firmware.active")
	gpuMark   = machine.Key("f:gpu1.fallback")
	gpuBrick  = machine.Key("f:gpu1.dark")
	verifyFor = 10 * time.Second
	applyFor  = 2 * time.Minute
)

// phased is the update rig's service running its updates in phases.
func phased() controller.Update {
	u := updated()
	u.Phases = &controller.Phases{
		Transfer: []string{"T.1"},
		Verify:   controller.PhaseTime{For: verifyFor, Messages: []string{"V.1"}},
		Apply:    controller.PhaseTime{For: applyFor, Messages: []string{"A.1"}},
		Activate: []string{"W.1"},
	}
	u.Rule = func(string, string) controller.FlashRule { return controller.FlashRule{} }
	return u
}

// flashed is a rig of the phased service whose machine takes a flash by holding the image in its applying slot, as the
// machine does, and whose moves wait on.
type flashed struct {
	*wrig
	cfg   controller.Update
	moved chan struct{}
	mu    sync.Mutex
	asked []time.Time // the node times the machine was asked to flash at
}

func flashRigOf(t *testing.T, cfg controller.Update, opts ...controller.Option) *flashed {
	t.Helper()
	return flashRigOn(t, writeTree(), cfg, opts...)
}

// flashRigOn is flashRigOf over tree.
func flashRigOn(t *testing.T, tree captured, cfg controller.Update, opts ...controller.Option) *flashed {
	t.Helper()
	wr := withReset(writesWith(families[0].forms, nil))
	wr.Update = &cfg
	w := writeRigOn(t, families[0], tree, append([]controller.Option{controller.WithWrites(wr)}, opts...)...)
	f := &flashed{wrig: w, cfg: cfg, moved: make(chan struct{}, 1024)}
	t.Cleanup(controller.OnMove(func() { f.moved <- struct{}{} }))
	t.Cleanup(func() {
		w.m.Stop()
		controller.Unwatched()
	})
	w.m.Script(func(c machine.Command, s machine.Instant) (machine.Result, []machine.Change) {
		if a, is := c.Act.(machine.Flash); is {
			f.mu.Lock()
			f.asked = append(f.asked, s.Now())
			f.mu.Unlock()
			var changes []machine.Change
			for _, im := range a.Images {
				changes = append(changes, machine.Change{Key: machine.Slot(im.Component, im.Firmware, machine.Applying),
					Value: ok(im.Version)})
			}
			return machine.Result{Outcome: machine.Applied}, changes
		}
		return w.script(c, s)
	})
	return f
}

// settles waits, as the controller moves its updates on, until the first run is in state and phase.
func (f *flashed) settles(t *testing.T, state, phase string) {
	t.Helper()
	for {
		if r := f.run(t); r.State == state && r.Phase == phase {
			return
		}
		select {
		case <-f.moved:
		case <-time.After(30 * time.Second):
			t.Fatalf("the update did not reach %s in %s", state, phase)
		}
	}
}

// flashes are the images of the flashes the machine was asked for.
func (f *flashed) flashes() []machine.FlashImage {
	var out []machine.FlashImage
	for _, c := range f.m.Commands() {
		if a, is := c.Act.(machine.Flash); is {
			out = append(out, a.Images...)
		}
	}
	return out
}

func dropped(k machine.Key) machine.Change { return machine.Change{Key: k, Gone: true} }

func holding(k machine.Key, v string) machine.Change { return machine.Change{Key: k, Value: ok(v)} }

// applyDone is the machine ending the apply of the gpu's image.
func (f *flashed) applyDone(version string) {
	end := machine.Flash{Images: []machine.FlashImage{{Component: "gpu1"}}}
	f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}, Act: end},
		dropped(gpuSlot), holding(gpuPend, version))
}

// cut is the machine interrupting the apply, leaving changes.
func (f *flashed) cut(changes ...machine.Change) {
	f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
		append([]machine.Change{dropped(gpuSlot)}, changes...)...)
}

// task is the Task at loc as a client reads it: its state, percent complete and message ids.
func (f *flashed) task(t *testing.T, loc string) (state, percent string, msgs []string) {
	t.Helper()
	a := f.read(loc)
	if a.Status != 200 {
		t.Fatalf("GET %s = %d, want the Task", loc, a.Status)
	}
	state, _ = valueAt(t, a, "/TaskState")
	percent, _ = valueAt(t, a, "/PercentComplete")
	_, _, _, msgs = taskOf(t, controller.Answer{Status: 202, Header: a.Header, Body: a.Body})
	return state, percent, msgs
}

func (f *flashed) run(t *testing.T) controller.Run {
	t.Helper()
	rs := f.cfg.Ledger.Report().Runs
	if len(rs) == 0 {
		t.Fatal("the ledger holds no run")
	}
	return rs[0]
}

func (f *flashed) wantRun(t *testing.T, what, state, phase string) controller.Run {
	t.Helper()
	r := f.run(t)
	if r.State != state || r.Phase != phase {
		t.Fatalf("%s: the run is %s in %s, want %s in %s", what, r.State, r.Phase, state, phase)
	}
	return r
}

func TestUpdatePhases(t *testing.T) {
	t.Run("T-MODEL-353", func(t *testing.T) {
		f := flashRigOf(t, phased())
		a := f.push(pushURI, imgGood)
		loc, state, _, msgs := taskOf(t, a)
		if state != "Running" || !slices.Equal(msgs, []string{"T.1", "V.1"}) {
			t.Errorf("at the answer the Task is %s with %v, want running in its verify", state, msgs)
		}
		f.wantRun(t, "at the answer", controller.RunRunning, controller.PhaseVerify)
		if _, pc, _ := f.task(t, loc); pc != "25" {
			t.Errorf("at the answer the Task is %s%% complete, want 25", pc)
		}
		if len(f.flashes()) != 0 {
			t.Fatal("the image was flashed before it was verified")
		}
		if c := f.cfg.Ledger.Counts(); c.Running != 1 {
			t.Errorf("counts %+v, want one running", c)
		}
		if b := f.push(pushURI, imgGood); b.Status == 202 {
			t.Error("an update while one verifies was taken")
		}
		f.after(verifyFor - time.Second)
		if len(f.flashes()) != 0 {
			t.Fatal("the image was flashed a second before its verify ended")
		}
		f.after(time.Second)
		got := f.flashes()
		want := machine.FlashImage{Component: "gpu1", Firmware: "firmware", Version: "v2", For: applyFor}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("flashes %+v, want the image's for the apply time", got)
		}
		st, pc, msgs := f.task(t, loc)
		if st != `"Running"` || pc != "50" || !slices.Equal(msgs, []string{"T.1", "V.1", "A.1"}) {
			t.Errorf("in its apply the Task is %s at %s with %v", st, pc, msgs)
		}
		f.wantRun(t, "in its apply", controller.RunRunning, controller.PhaseApply)
		if b := f.push(pushURI, imgGood); b.Status == 202 {
			t.Error("an update while one applies was taken")
		}
		f.after(applyFor)
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		st, pc, msgs = f.task(t, loc)
		if st != `"Running"` || pc != "75" || !slices.Equal(msgs, []string{"T.1", "V.1", "A.1", "W.1"}) {
			t.Errorf("awaiting its activation the Task is %s at %s with %v", st, pc, msgs)
		}
		r := f.wantRun(t, "awaiting its activation", controller.RunRunning, controller.PhaseActivate)
		if r.Ended != nil {
			t.Errorf("a run that awaits its activation ended at %v", r.Ended)
		}
		if b := f.push(pushURI, imgGood); b.Status != 202 {
			t.Errorf("an update while one awaits its activation = %d, want it taken", b.Status)
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
		f.settles(t, controller.RunCompleted, controller.PhaseDone)
		st, pc, _ = f.task(t, loc)
		if st != `"Completed"` || pc != "100" {
			t.Errorf("after its activation the Task is %s at %s, want completed", st, pc)
		}
		first := f.cfg.Ledger.Report().Runs[0]
		if first.State != controller.RunCompleted || first.Phase != controller.PhaseDone || first.Ended == nil ||
			first.Sets["gpu1.firmware"] != "v2" {
			t.Errorf("the run ended as %+v, want completed and done", first)
		}
	})
	t.Run("a SimpleUpdate in phases leaves the controller free as it awaits its activation", func(t *testing.T) {
		cfg := phased()
		cfg.Fetch = fetching(t, new(atomic.Int32))().Fetch
		f := flashRigOf(t, cfg)
		srv := serve(t, true, plain(served(imgGood)))
		taskOf(t, f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")))
		f.after(verifyFor + applyFor)
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		if b := f.push(pushURI, imgGood); b.Status != 202 {
			t.Errorf("an update while a SimpleUpdate awaits its activation = %d, want it taken", b.Status)
		}
	})
	t.Run("a phase of no time is passed at the answer", func(t *testing.T) {
		cfg := phased()
		cfg.Phases.Verify.For, cfg.Phases.Apply.For = 0, 0
		f := flashRigOf(t, cfg)
		_, state, _, msgs := taskOf(t, f.push(pushURI, imgGood))
		if state != "Running" || !slices.Equal(msgs, []string{"T.1", "V.1", "A.1"}) {
			t.Errorf("the Task is %s with %v, want it applying at once", state, msgs)
		}
		if got := f.flashes(); len(got) != 1 || got[0].For != 0 {
			t.Errorf("flashes %+v, want one of no time", got)
		}
	})
	t.Run("an update with no phases is as it was: the pending slot written and the Task complete at once", func(t *testing.T) {
		f := flashRigOf(t, updated())
		_, state, _, _ := taskOf(t, f.push(pushURI, imgGood))
		if state != "Completed" || len(f.flashes()) != 0 {
			t.Errorf("the Task is %s with %d flashes, want it completed with none", state, len(f.flashes()))
		}
	})
	t.Run("an image that sets nothing is taken at once, with no phase to pass", func(t *testing.T) {
		cfg := phased()
		cfg.Catalogue = nil
		f := flashRigOf(t, cfg)
		_, state, _, _ := taskOf(t, f.push(pushURI, imgOther))
		if state != "Completed" || len(f.flashes()) != 0 {
			t.Errorf("the Task is %s with %d flashes, want it completed with none", state, len(f.flashes()))
		}
	})
	t.Run("a rule's apply time wins over the phase's", func(t *testing.T) {
		cfg := phased()
		cfg.Rule = func(c, fw string) controller.FlashRule { return controller.FlashRule{Apply: 30 * time.Second} }
		f := flashRigOf(t, cfg)
		f.push(pushURI, imgGood)
		f.after(verifyFor)
		if got := f.flashes(); len(got) != 1 || got[0].For != 30*time.Second {
			t.Errorf("flashes %+v, want the rule's apply time in place of the phase's", got)
		}
	})
	t.Run("an image of two firmwares flashes each, and ends with the last", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.push(pushURI, imgTwo)
		f.after(verifyFor)
		got := f.flashes()
		if len(got) != 2 || got[0].Component != "board1" || got[1].Component != "gpu1" {
			t.Fatalf("flashes %+v, want the board's and the gpu's", got)
		}
		boardSlot := machine.Slot("board1", "firmware", machine.Applying)
		boardPend := machine.Slot("board1", "firmware", machine.Pending)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(boardSlot), holding(boardPend, "b7"))
		f.wantRun(t, "with the gpu still applying", controller.RunRunning, controller.PhaseApply)
		f.applyDone("v3")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
	})
	t.Run("an image's flash is one act of the machine", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.push(pushURI, imgTwo)
		f.after(verifyFor)
		var acts int
		for _, c := range f.m.Commands() {
			if _, is := c.Act.(machine.Flash); is {
				acts++
			}
		}
		if acts != 1 {
			t.Errorf("%d flashes asked of the machine, want the image's in one", acts)
		}
	})
	t.Run("the apply counts from the verify's end, however far one advance takes the clock", func(t *testing.T) {
		for _, late := range []time.Duration{0, 30 * time.Second, applyFor + time.Minute} {
			t.Run(late.String()+" late", func(t *testing.T) {
				f := flashRigOf(t, phased())
				start := f.clk.Now().Add(verifyFor)
				f.push(pushURI, imgGood)
				f.after(verifyFor + late)
				f.mu.Lock()
				asked := slices.Clone(f.asked)
				f.mu.Unlock()
				if got := f.flashes(); len(got) != 1 || got[0].For != applyFor || len(asked) != 1 || !asked[0].Equal(start) {
					t.Errorf("flashes %+v asked at %v, want one of the image's whole apply at the verify's end", got, asked)
				}
			})
		}
	})
	t.Run("a flash the machine refuses ends the run refused, in its apply", func(t *testing.T) {
		f := flashRigOf(t, phased())
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
		f.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
			return machine.Result{Outcome: machine.Refused, Constraint: "dark"}, nil
		})
		f.after(verifyFor)
		r := f.wantRun(t, "after the refusal", controller.RunRefused, controller.PhaseApply)
		if st, _, _ := f.task(t, loc); st != `"Exception"` || r.Ended == nil {
			t.Errorf("the Task is %s and the run ended %v, want an exception", st, r.Ended)
		}
		if b := f.push(pushURI, imgGood); b.Status != 202 {
			t.Errorf("an update after it = %d, want the controller free", b.Status)
		}
	})
}

func TestUpdateInterrupted(t *testing.T) {
	apply := func(t *testing.T, cfg controller.Update) (*flashed, string) {
		t.Helper()
		f := flashRigOf(t, cfg)
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
		f.after(verifyFor)
		return f, loc
	}
	for _, c := range []struct {
		name, result string
		rule         controller.FlashRule
		changes      []machine.Change
	}{
		{"fallback", "fallback", controller.FlashRule{}, []machine.Change{holding(gpuMark, "fallback")}},
		{"recovery", "recovery", controller.FlashRule{Recovery: "BOOT-1"}, []machine.Change{holding(gpuAct, "BOOT-1")}},
		{"dark", "dark", controller.FlashRule{}, []machine.Change{{Key: gpuBrick, Value: ok("")}}},
	} {
		t.Run("T-MODEL-355 "+c.name, func(t *testing.T) {
			cfg := phased()
			cfg.Rule = func(string, string) controller.FlashRule { return c.rule }
			f, loc := apply(t, cfg)
			f.cut(c.changes...)
			f.settles(t, controller.RunInterrupted, controller.PhaseApply)
			r := f.wantRun(t, "after the cut", controller.RunInterrupted, controller.PhaseApply)
			if r.Outcome == nil || *r.Outcome != (controller.RunOutcome{Component: "gpu1", Firmware: "firmware",
				Result: c.result}) || r.Ended == nil {
				t.Errorf("the run's outcome is %+v, ended %v", r.Outcome, r.Ended)
			}
			if st, pc, _ := f.task(t, loc); st != `"Exception"` || pc != "50" {
				t.Errorf("the Task is %s at %s%%, want an exception where its apply left it", st, pc)
			}
			if n := f.cfg.Ledger.Counts(); n.Interrupted != 1 || n.Running != 0 {
				t.Errorf("counts %+v, want one interrupted and none running", n)
			}
			if b := f.push(pushURI, imgGood); b.Status != 202 {
				t.Errorf("an update after it = %d, want the controller free", b.Status)
			}
		})
	}
	t.Run("the outcome is the one the cut left, whatever the machine holds by the time it is read", func(t *testing.T) {
		for _, c := range []struct {
			name, result string
			rule         controller.FlashRule
			cut, after   []machine.Change
		}{
			{"a recovery the level act then overwrites", "recovery", controller.FlashRule{Recovery: "BOOT-1"},
				[]machine.Change{holding(gpuAct, "BOOT-1")}, []machine.Change{holding(gpuAct, "v9")}},
			{"a dark part then replaced", "dark", controller.FlashRule{},
				[]machine.Change{{Key: gpuBrick, Value: ok("")}}, []machine.Change{dropped(gpuBrick)}},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := phased()
				cfg.Rule = func(string, string) controller.FlashRule { return c.rule }
				f, _ := apply(t, cfg)
				f.cut(c.cut...)
				f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, c.after...)
				f.settles(t, controller.RunInterrupted, controller.PhaseApply)
				if r := f.run(t); r.Outcome == nil || r.Outcome.Result != c.result {
					t.Errorf("the run's outcome is %+v, want %s", r.Outcome, c.result)
				}
			})
		}
	})
	t.Run("a fallback mark an older cut left, which the landing clears, is no outcome", func(t *testing.T) {
		f := flashRigOf(t, phased())
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(gpuMark, "fallback"))
		f.push(pushURI, imgGood)
		f.after(verifyFor)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), dropped(gpuMark),
			holding(gpuPend, "v2"))
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
	})
	t.Run("an image that lands active, which no reset need realise, completes the run with no activation", func(t *testing.T) {
		cfg := phased()
		cfg.Rule = func(string, string) controller.FlashRule { return controller.FlashRule{Recovery: "v2"} }
		f, loc := apply(t, cfg)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuAct, "v2"))
		f.settles(t, controller.RunCompleted, controller.PhaseDone)
		if _, _, msgs := f.task(t, loc); !slices.Equal(msgs, []string{"T.1", "V.1", "A.1"}) {
			t.Errorf("the Task holds %v, want no activation's messages", msgs)
		}
	})
	t.Run("an end of the apply the machine has forgotten is read from the machine as it stands", func(t *testing.T) {
		f := flashRigOf(t, phased())
		var once atomic.Bool
		defer controller.OnMove(func() {
			// Only once the flash is made: a move before it is no part of this apply.
			if len(f.flashes()) > 0 && once.CompareAndSwap(false, true) {
				f.applyDone("v2")
				f.m.Forget(f.m.View().Seq())
			}
			f.moved <- struct{}{}
		})()
		f.push(pushURI, imgGood)
		f.after(verifyFor)
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
	})
	t.Run("an apply that ends with no outcome and no image is abandoned: the part was replaced", func(t *testing.T) {
		f, _ := apply(t, phased())
		f.cut(holding(gpuAct, "v1"))
		f.settles(t, controller.RunAbandoned, controller.PhaseApply)
		if r := f.wantRun(t, "after the replace", controller.RunAbandoned, controller.PhaseApply); r.Outcome != nil {
			t.Errorf("the run holds the outcome %+v", r.Outcome)
		}
	})
	t.Run("an apply the controller's own reset interrupts ends its run, though the Task went with the reset", func(t *testing.T) {
		f, loc := apply(t, phased())
		f.sim.Reset()
		f.cut(holding(gpuMark, "fallback"))
		f.settles(t, controller.RunInterrupted, controller.PhaseApply)
		f.wantRun(t, "after the reset", controller.RunInterrupted, controller.PhaseApply)
		f.after(bootPause)
		if a := f.do("GET", loc, "", basicFor(admin)); a.Status != 404 {
			t.Errorf("a Task after the controller's reset = %d, want gone", a.Status)
		}
	})
	t.Run("an apply whose machine has stopped ends abandoned, with nothing left to watch", func(t *testing.T) {
		f, _ := apply(t, phased())
		f.m.Stop()
		f.settles(t, controller.RunAbandoned, controller.PhaseApply)
	})
	t.Run("a controller that replaces another holds the apply it goes on with, as busy", func(t *testing.T) {
		f, _ := apply(t, phased())
		next := f.successor(t, phased())
		next.sim.Continue(f.sim)
		if b := next.push(pushURI, imgGood); b.Status == 202 {
			t.Error("an update at the next controller while the apply goes on was taken")
		}
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		if b := next.push(pushURI, imgGood); b.Status != 202 {
			t.Errorf("an update at the next controller once the apply ended = %d, want it taken", b.Status)
		}
	})
	t.Run("a cut the machine left behind holds the outcome of an apply carried to another", func(t *testing.T) {
		cfg := phased()
		cfg.Rule = func(string, string) controller.FlashRule { return controller.FlashRule{Recovery: "BOOT-1"} }
		f, _ := apply(t, cfg)
		f.cut(holding(gpuAct, "BOOT-1"))
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(gpuAct, "v9"))
		m := machinetest.New(f.clk, map[machine.Key]machine.Value{gpuAct: ok("v9")})
		t.Cleanup(m.Stop)
		next := f.successorOn(t, m, nil)
		next.sim.Continue(f.sim)
		f.settles(t, controller.RunInterrupted, controller.PhaseApply)
		if r := f.run(t); r.Outcome == nil || r.Outcome.Result != "recovery" {
			t.Errorf("the run's outcome is %+v, want recovery", r.Outcome)
		}
	})
	t.Run("a controller that takes no updates still follows an apply it carries, on its own machine", func(t *testing.T) {
		f, _ := apply(t, phased())
		m := machinetest.New(f.clk, map[machine.Key]machine.Value{gpuSlot: ok("v2"), gpuAct: ok("v1")})
		next := f.successorOn(t, m, nil)
		next.sim.Continue(f.sim)
		f.m.Stop()
		m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuPend, "v2"))
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
		f.settles(t, controller.RunCompleted, controller.PhaseDone)
	})
	t.Run("a cut whose batch the machine left has forgotten is read from that machine as it stands", func(t *testing.T) {
		cfg := phased()
		cfg.Rule = func(string, string) controller.FlashRule { return controller.FlashRule{Recovery: "BOOT-1"} }
		f, _ := apply(t, cfg)
		f.cut(holding(gpuAct, "BOOT-1"))
		f.m.Forget(f.m.View().Seq())
		m := machinetest.New(f.clk, map[machine.Key]machine.Value{gpuAct: ok("v9")})
		t.Cleanup(m.Stop)
		next := f.successorOn(t, m, nil)
		next.sim.Continue(f.sim)
		f.settles(t, controller.RunInterrupted, controller.PhaseApply)
		if r := f.run(t); r.Outcome == nil || r.Outcome.Result != "recovery" {
			t.Errorf("the run's outcome is %+v, want recovery", r.Outcome)
		}
	})
	t.Run("an apply carried through a controller that takes no updates goes on at the one after it", func(t *testing.T) {
		f, _ := apply(t, phased())
		state := map[machine.Key]machine.Value{gpuSlot: ok("v2"), gpuAct: ok("v1")}
		between := machinetest.New(f.clk, state)
		t.Cleanup(between.Stop)
		mid := f.successorOn(t, between, nil)
		mid.sim.Continue(f.sim)
		f.m.Stop()
		last := machinetest.New(f.clk, state)
		t.Cleanup(last.Stop)
		cfg := phased()
		cfg.Ledger = f.cfg.Ledger
		next := f.successorOn(t, last, &cfg)
		next.sim.Continue(mid.sim)
		between.Stop()
		last.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(gpuSlot), holding(gpuPend, "v2"))
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
	})
	t.Run("a controller that replaces another goes on with its apply and its Task", func(t *testing.T) {
		f, loc := apply(t, phased())
		next := f.successor(t, phased())
		next.sim.Continue(f.sim)
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		if r := f.wantRun(t, "at the next controller", controller.RunRunning, controller.PhaseActivate); r.Ended != nil {
			t.Errorf("the run ended at %v", r.Ended)
		}
		if a := next.read(loc); a.Status != 200 {
			t.Errorf("the carried Task = %d, want it read", a.Status)
		}
	})
}

func TestUpdateAbandoned(t *testing.T) {
	t.Run("T-MODEL-354", func(t *testing.T) {
		verifying := func(t *testing.T) (*flashed, string) {
			f := flashRigOf(t, phased())
			loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
			return f, loc
		}
		t.Run("a reset in the verify abandons the update: no flash, no Task, the controller free", func(t *testing.T) {
			f, loc := verifying(t)
			f.sim.Reset()
			r := f.wantRun(t, "after the reset", controller.RunAbandoned, controller.PhaseVerify)
			if r.Ended == nil {
				t.Error("the abandoned run has no end")
			}
			f.after(bootPause + verifyFor)
			if len(f.flashes()) != 0 {
				t.Errorf("flashes %+v after the reset, want none", f.flashes())
			}
			if a := f.do("GET", loc, "", basicFor(admin)); a.Status != 404 {
				t.Errorf("the Task after the reset = %d, want gone", a.Status)
			}
			if b := f.push(pushURI, imgGood); b.Status != 202 {
				t.Errorf("an update after it = %d, want the controller free", b.Status)
			}
		})
		t.Run("a controller that replaces another abandons the verify and carries no Task of it", func(t *testing.T) {
			f, loc := verifying(t)
			next := f.successor(t, phased())
			next.sim.Continue(f.sim)
			f.wantRun(t, "after the move", controller.RunAbandoned, controller.PhaseVerify)
			f.after(verifyFor)
			if len(f.flashes()) != 0 {
				t.Errorf("flashes %+v after the move, want none", f.flashes())
			}
			if a := next.do("GET", loc, "", basicFor(admin)); a.Status != 404 {
				t.Errorf("the Task at the next controller = %d, want gone", a.Status)
			}
		})
	})
}

// successor is a controller on the same machine and clock, with the node's ledger, that takes the place of the first.
func (f *flashed) successor(t *testing.T, cfg controller.Update) *wrig {
	t.Helper()
	cfg.Ledger = f.cfg.Ledger
	return f.successorOn(t, f.m, &cfg)
}

// successorOn is a controller on m that takes the place of the first, taking updates as cfg says, or none where it is nil.
func (f *flashed) successorOn(t *testing.T, m *machinetest.Machine, cfg *controller.Update) *wrig {
	t.Helper()
	w := withReset(writesWith(f.f.forms, nil))
	w.Update = cfg
	sessions := sessionsFrom([]byte("seed-writes-"+f.f.name),
		[]controller.Account{admin, admin2, viewer, operator, roleless, auditor}, f.f.rules)
	sim, err := controller.New(writeTree(), direct, m, f.clk, controller.WithSessions(sessions),
		controller.WithWrites(w), controller.WithBootTime("bmc", bootPause))
	if err != nil {
		t.Fatal(err)
	}
	return &wrig{rig: &rig{t: t, sim: sim, clk: f.clk}, m: m, f: f.f}
}

func TestDarkOwnImage(t *testing.T) {
	t.Run("a controller whose own image is dark answers nothing until the part is replaced", func(t *testing.T) {
		w := updateRig(t, families[0], updated(), controller.WithImage("bmc1"))
		t.Cleanup(w.m.Stop)
		mark := func(part string, on bool) {
			c := machine.Change{Key: machine.Faulted(part, machine.FaultDark), Value: ok(""), Gone: !on}
			w.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, c)
		}
		answers := func() bool {
			return !w.do("GET", update, "", basicFor(admin)).Unanswered && !w.push(pushURI, imgGood).Unanswered
		}
		if !answers() {
			t.Fatal("a controller whose image is whole answers nothing")
		}
		mark("gpu1", true)
		if !answers() {
			t.Error("a controller answers nothing while another part is dark")
		}
		mark("bmc1", true)
		if answers() {
			t.Error("a controller whose own image is dark answers")
		}
		if a := w.do("GET", update, "", basicFor(admin)); !a.Unanswered {
			t.Errorf("a read answered %d", a.Status)
		}
		mark("bmc1", false)
		if !answers() {
			t.Error("a controller whose image is whole again answers nothing")
		}
	})
	t.Run("a reset of a controller whose own image is dark realises nothing, for it does not boot", func(t *testing.T) {
		for _, dark := range []bool{false, true} {
			w := updateRig(t, families[0], updated(), controller.WithImage("bmc1"))
			t.Cleanup(w.m.Stop)
			if dark {
				w.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}},
					machine.Change{Key: machine.Faulted("bmc1", machine.FaultDark), Value: ok("")})
			}
			w.sim.Reset()
			own := slices.ContainsFunc(w.m.Commands(), func(c machine.Command) bool {
				r, is := c.Act.(machine.Reset)
				return is && r.Class == machine.ControllerReset
			})
			if own == dark {
				t.Errorf("dark %v: the reset was given to the machine: %v", dark, own)
			}
		}
	})
}

func TestRebooted(t *testing.T) {
	t.Run("each reboot ends by calling what the controller was told, with its act, whether or not its image is dark",
		func(t *testing.T) {
			for _, dark := range []bool{false, true} {
				var acts []string
				count := controller.WithRebooted(func(by string) { acts = append(acts, by) })
				w := updateRig(t, families[0], updated(), controller.WithImage("bmc1"), count)
				t.Cleanup(w.m.Stop)
				if dark {
					w.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}},
						machine.Change{Key: machine.Faulted("bmc1", machine.FaultDark), Value: ok("")})
				}
				if len(acts) != 0 {
					t.Errorf("dark %v: told of reboots %v before any", dark, acts)
				}
				w.sim.Reset()
				w.sim.FactoryDefault()
				w.sim.Recover()
				w.sim.Hold()(controller.ByAC)
				want := []string{controller.ByControllerReset, controller.ByControllerReset, controller.ByRecovery,
					controller.ByAC}
				if !slices.Equal(acts, want) {
					t.Errorf("dark %v: told of reboots by %v after a reset, a factory default, a recovery and a release "+
						"with AC, want %v", dark, acts, want)
				}
			}
		})
}

func TestUpdateLock(t *testing.T) {
	busy := profile.Refusal{Status: 409, Form: profile.Redfish, Message: "ResourceInUse"}
	rig := func(t *testing.T, reset, writes bool) *flashed {
		t.Helper()
		cfg := phased()
		cfg.Busy = "busy"
		cfg.Refusals["busy"] = controller.UpdateRefusal{Now: &busy}
		cfg.Phases.LockReset, cfg.Phases.LockWrites = reset, writes
		return flashRigOn(t, tagged(), cfg, controller.WithManager(managerAt))
	}
	managerReset := func(f *flashed) controller.Answer {
		return f.write("POST", managerResetAt, `{"ResetType":"ForceRestart"}`)
	}
	patch := func(f *flashed) controller.Answer { return f.write("PATCH", sys1, `{"AssetTag":"x"}`) }
	refused := func(t *testing.T, what string, a controller.Answer) {
		t.Helper()
		if a.Status != busy.Status || !strings.Contains(string(a.Body), busy.Message) {
			t.Errorf("%s = %d %s, want the busy form", what, a.Status, a.Body)
		}
	}
	gaveReset := func(f *flashed) bool {
		return slices.ContainsFunc(f.m.Commands(), func(c machine.Command) bool { return c.Act == ownReset })
	}
	verifying := func(t *testing.T, f *flashed) {
		t.Helper()
		f.push(pushURI, imgGood)
		f.wantRun(t, "in the verify", controller.RunRunning, controller.PhaseVerify)
	}
	applying := func(t *testing.T, f *flashed) {
		t.Helper()
		verifying(t, f)
		f.after(verifyFor)
		f.wantRun(t, "in the apply", controller.RunRunning, controller.PhaseApply)
	}
	t.Run("with no lock a manager reset in the apply is taken, and its reset reaches the machine", func(t *testing.T) {
		f := rig(t, false, false)
		applying(t, f)
		f.wantDone("the manager reset", managerReset(f))
		if !gaveReset(f) {
			t.Error("the machine was not given the controller's reset")
		}
	})
	t.Run("a manager reset lock refuses the reset in the verify and the apply, and the update goes on", func(t *testing.T) {
		f := rig(t, true, false)
		verifying(t, f)
		refused(t, "a manager reset in the verify", managerReset(f))
		f.after(verifyFor)
		f.wantRun(t, "after a refused reset", controller.RunRunning, controller.PhaseApply)
		refused(t, "a manager reset in the apply", managerReset(f))
		if gaveReset(f) {
			t.Error("the machine was given the controller's reset")
		}
		if a := patch(f); a.Status == busy.Status {
			t.Errorf("a PATCH under a lock of the manager reset alone = %d, want it judged as ever", a.Status)
		}
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		f.wantDone("a manager reset once the apply ended", managerReset(f))
	})
	t.Run("a lock of writes alone leaves the manager reset in the apply to be taken", func(t *testing.T) {
		f := rig(t, false, true)
		applying(t, f)
		f.wantDone("the manager reset", managerReset(f))
		if !gaveReset(f) {
			t.Error("the machine was not given the controller's reset")
		}
	})
	t.Run("a lock of writes refuses every other write while busy, reads answer, and it lifts", func(t *testing.T) {
		f := rig(t, false, true)
		applying(t, f)
		refused(t, "a PATCH in the apply", patch(f))
		if a := f.do("GET", sys1, "", basicFor(admin)); a.Status != 200 {
			t.Errorf("a GET in the apply = %d, want it answered", a.Status)
		}
		f.applyDone("v2")
		f.settles(t, controller.RunRunning, controller.PhaseActivate)
		if a := patch(f); a.Status == busy.Status {
			t.Errorf("a PATCH once the apply ended = %d, want it judged as ever", a.Status)
		}
		f.wantDone("the manager reset", managerReset(f))
	})
	t.Run("a lock of both leaves sessions and accounts to be served as ever", func(t *testing.T) {
		tree := tagged()
		for path, r := range acctTree(nil, acctRoles, nil) {
			if path == accountService || path == acctsPath || strings.HasPrefix(path, strings.TrimSuffix(rolesPath, "/")) {
				tree[path] = r
			}
		}
		cfg := phased()
		cfg.Busy = "busy"
		cfg.Refusals["busy"] = controller.UpdateRefusal{Now: &busy}
		cfg.Phases.LockReset, cfg.Phases.LockWrites = true, true
		f := flashRigOn(t, tree, cfg, controller.WithManager(managerAt))
		applying(t, f)
		refused(t, "a PATCH in the apply", patch(f))
		_, session := f.login(admin)
		if a := f.do("DELETE", session, "", basicFor(admin)); a.Status != 204 && a.Status != 200 {
			t.Errorf("a logout in the apply = %d, want it served", a.Status)
		}
		f.enrolled("keeper-h", "pw-h-2468", "Administrator")
	})
	for _, c := range []struct {
		name          string
		reset, writes bool
	}{{"no lock", false, false}, {"a lock of the manager reset", true, false}, {"a lock of both", true, true}} {
		t.Run("the operator's reset of the controller in the apply reaches the machine under "+c.name, func(t *testing.T) {
			f := rig(t, c.reset, c.writes)
			applying(t, f)
			f.sim.Reset()
			if !gaveReset(f) {
				t.Error("the machine was not given the controller's reset")
			}
			f.cut(holding(gpuMark, "fallback"))
			f.settles(t, controller.RunInterrupted, controller.PhaseApply)
		})
	}
}
