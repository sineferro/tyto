// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// ways are the ways an image comes to the update service: each sends body, or has it fetched from srv, which serves it.
var ways = map[string]func(f *flashed, srv *site, body []byte) controller.Answer{
	"pushed": func(f *flashed, _ *site, body []byte) controller.Answer { return f.push(pushURI, body) },
	"in a form": func(f *flashed, _ *site, body []byte) controller.Answer {
		b, ct := mpart(paramsPart("{}"), filePart(body))
		return f.push(multiURI, b, ct)
	},
	"fetched": func(f *flashed, srv *site, _ []byte) controller.Answer {
		return f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS"))
	},
}

// A Task that is done once its image has arrived shows nothing of what comes after, by whatever way the image came: the run
// goes on to its end without it.
func TestTaskCompletedAtTransfer(t *testing.T) {
	arrivedBy := func(t *testing.T, way string, changes ...func(*update.Config)) (*flashed, string) {
		t.Helper()
		cfg := afterwards(t, append(changes, func(u *update.Config) { u.Phases.TaskAtTransfer = true })...)
		f := flashRigOf(t, cfg)
		loc, _, _, _ := taskOf(t, ways[way](f, serve(t, true, plain(served(imgGood))), imgGood))
		f.settles(t, update.RunRunning, update.PhaseVerify)
		if st, pc, msgs := f.task(t, loc); st != `"Completed"` || pc != "100" || !slices.Equal(msgs, []string{"T.1"}) {
			t.Fatalf("once the image has arrived the Task is %s at %s with %v, want it completed", st, pc, msgs)
		}
		return f, loc
	}
	for way := range ways {
		t.Run(way, func(t *testing.T) {
			f, loc := arrivedBy(t, way)
			done := string(f.read(loc).Body)
			f.wantRefusal("another update as it verifies", f.push(pushURI, imgGood), busy)
			f.after(verifyFor)
			f.wantRefusal("another update as it applies", f.push(pushURI, imgGood), busy)
			f.applyDone("v2")
			f.settles(t, update.RunRunning, update.PhaseActivate)
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v2"))
			f.settles(t, update.RunCompleted, update.PhaseDone)
			if got := string(f.read(loc).Body); got != done {
				t.Errorf("the Task became %s, want it as it was completed: %s", got, done)
			}
		})
	}
	t.Run("a machine that refuses the image, or an apply that is cut, leaves it completed", func(t *testing.T) {
		for name, c := range map[string]struct {
			then  func(*flashed)
			state string
		}{
			"refused": {func(f *flashed) {
				f.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
					return machine.Result{Outcome: machine.Refused, Constraint: "dark"}, nil
				})
				f.after(verifyFor)
			}, update.RunRefused},
			"cut": {func(f *flashed) { f.after(verifyFor); f.cut(holding(gpuMark, "1")) }, update.RunInterrupted},
		} {
			t.Run(name, func(t *testing.T) {
				f, loc := arrivedBy(t, "pushed")
				c.then(f)
				f.settles(t, c.state, update.PhaseApply)
				if st, pc, _ := f.task(t, loc); st != `"Completed"` || pc != "100" {
					t.Errorf("the Task is %s at %s, want it completed still", st, pc)
				}
			})
		}
	})
	t.Run("a stall in the transfer keeps it running", func(t *testing.T) {
		cfg := phased()
		cfg.Phases.TaskAtTransfer = true
		f := flashRigOf(t, cfg)
		f.armed(t, update.Stalling{Phase: update.PhaseTransfer})
		loc, state, _, _ := taskOf(t, f.push(pushURI, imgGood))
		if state != "Running" {
			t.Errorf("stalled the Task is %s, want it running", state)
		}
		f.cfg.Ledger.ClearStalls()
		if st, _, _ := f.task(t, loc); st != `"Completed"` {
			t.Errorf("cleared the Task is %s, want it completed", st)
		}
	})
}

// unread is an image that is never to be read.
type unread struct{ reads atomic.Int32 }

func (u *unread) Read([]byte) (int, error) { u.reads.Add(1); return 0, errors.New("read") }

// What a service requires is judged by the machine as it stands, in its order, before any of an image is read or fetched.
func TestUpdateRequires(t *testing.T) {
	const link, mode = statekey.Key("card.link.active"), statekey.Key("card.mode.active")
	requiring := func(u *update.Config) {
		u.Requires = []update.Requirement{{That: platform.Guard{Key: link, Equal: true, Word: "true"}, Refusal: "link-off"},
			{That: platform.Guard{Key: mode, Word: "Plain"}, Refusal: "wrong-mode"}}
		u.Refusals["link-off"] = update.Refusal{Now: &linkOff.V}
		u.Refusals["wrong-mode"] = update.Refusal{Task: &update.TaskEnd{Phase: update.PhaseTransfer, Messages: []string{"M.1"}}}
	}
	set := func(f *flashed, changes ...machine.Change) {
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, changes...)
	}
	t.Run("the first that does not hold refuses", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			holds   []machine.Change
			refused bool // by the first, at once, and else by the second, in a Task
		}{
			{"neither", []machine.Change{holding(link, "false"), holding(mode, "Plain")}, true},
			{"the second alone", []machine.Change{holding(link, "false"), holding(mode, "Smart")}, true},
			{"the first alone", []machine.Change{holding(link, "true"), holding(mode, "Plain")}, false},
			{"the first, and what cannot be read", []machine.Change{holding(link, "true")}, false},
			{"the first, and what has no power", []machine.Change{holding(link, "true"),
				{Key: mode, Value: machine.Value{Text: "Smart", Validity: machine.Unpowered}}}, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				var dials atomic.Int32
				srv := serve(t, true, plain(served(imgGood)))
				f := flashRigOf(t, afterwards(t, requiring, func(u *update.Config) {
					u.Fetch = fetching(t, &dials)().Fetch
					u.Fetch.Background = true
				}))
				set(f, c.holds...)
				body := &unread{}
				for i, a := range []controller.Answer{f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")),
					f.stream(pushURI, body, 9), f.stream(multiURI, body, 9)} {
					if c.refused {
						f.wantRefusal("an update", a, linkOff)
					} else if _, state, _, msgs := taskOf(t, a); state != "Exception" || !slices.Equal(msgs, []string{"M.1"}) {
						t.Errorf("update %d: the Task is %s with %v, want the second's refusal", i, state, msgs)
					}
				}
				if body.reads.Load() != 0 || dials.Load() != 0 {
					t.Errorf("%d reads and %d connections for refused updates, want none", body.reads.Load(), dials.Load())
				}
				for _, r := range f.cfg.Ledger.Report().Runs {
					if r.State != update.RunRefused || r.Phase != update.PhaseTransfer || r.By != "" {
						t.Errorf("the run is %+v, want it refused in its transfer", r)
					}
				}
			})
		}
	})
	t.Run("an update is taken by every way while all of it holds, and goes on once it does not", func(t *testing.T) {
		for way, send := range ways {
			t.Run(way, func(t *testing.T) {
				srv := serve(t, true, stalled(served(imgGood)))
				f := flashRigOf(t, afterwards(t, requiring))
				set(f, holding(link, "false"), holding(mode, "Smart"))
				f.wantRefusal("while the link is off", send(f, srv, imgGood), linkOff)
				set(f, holding(link, "true"))
				taskOf(t, send(f, srv, imgGood))
				srv.release()
				for f.cfg.Ledger.Report().Runs[1].Phase != update.PhaseVerify {
					<-f.moved
				}
				set(f, holding(link, "false"))
				f.after(verifyFor)
				if got := f.flashes(); len(got) != 1 {
					t.Errorf("flashes %+v, want the image's", got)
				}
			})
		}
	})
}

// A lockdown, and what the service requires, are judged again once the image has come, by whatever way it did: one that began to
// refuse meanwhile stops the update, whose answer or Task says why, and the controller is free again.
func TestUpdateRefusedAsItsImageComes(t *testing.T) {
	const link = statekey.Key("card.link.active")
	linked := func(on string) func(*flashed) {
		return func(f *flashed) {
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(link, on))
		}
	}
	requiring := func(refusal update.Refusal) func(*update.Config) {
		return func(u *update.Config) {
			u.Requires = []update.Requirement{{That: platform.Guard{Key: link, Equal: true, Word: "true"}, Refusal: "link-off"}}
			u.Refusals["link-off"] = refusal
		}
	}
	atOnce := requiring(update.Refusal{Now: &linkOff.V})
	locked := func(on bool) func(*flashed) { return func(f *flashed) { f.sim.Lockdown(on) } }
	for _, c := range []struct {
		name     string
		cfg      func(*update.Config)
		bar, let func(*flashed)
		answer   *profile.Value[profile.Refusal] // nil for a Task
		says     string
	}{
		{"a lockdown", atOnce, locked(true), locked(false), &families[0].forms.Lockdown,
			direct.MessageID.V + "OperationNotAllowed"},
		{"a requirement refused at once", atOnce, linked("false"), linked("true"), &linkOff,
			direct.MessageID.V + "ResourceInUse"},
		{"a requirement refused by a Task",
			requiring(update.Refusal{Task: &update.TaskEnd{Phase: update.PhaseTransfer, Messages: []string{"M.1"}}}),
			linked("false"), linked("true"), nil, "M.1"},
	} {
		stops := func(t *testing.T, f *flashed) {
			t.Helper()
			if r := f.run(t); r.State != update.RunRefused || r.Phase != update.PhaseTransfer || r.By != "" {
				t.Errorf("the run is %+v, want it refused in its transfer", r)
			}
			f.after(verifyFor)
			if got := f.flashes(); len(got) != 0 {
				t.Errorf("flashes %+v, want none", got)
			}
			c.let(f)
			taskOf(t, f.push(pushURI, imgGood))
		}
		answered := func(t *testing.T, f *flashed, a controller.Answer) {
			t.Helper()
			if c.answer != nil {
				f.wantRefusal("the update", a, *c.answer)
			} else if _, state, _, msgs := taskOf(t, a); state != "Exception" || !slices.Equal(msgs, []string{c.says}) {
				t.Errorf("the Task is %s with %v, want an exception with %s", state, msgs, c.says)
			}
			stops(t, f)
		}
		t.Run(c.name+", as an image is pushed", func(t *testing.T) {
			f := flashRigOf(t, afterwards(t, c.cfg))
			linked("true")(f)
			up := streaming(t, f.wrig, imgGood)
			c.bar(f)
			up.finish(t)
			answered(t, f, wait(t, "the push", up.answer))
		})
		t.Run(c.name+", as one is fetched", func(t *testing.T) {
			srv := serve(t, true, stalled(served(imgGood)))
			f := flashRigOf(t, afterwards(t, c.cfg, func(u *update.Config) { u.Fetch.Background = false }))
			linked("true")(f)
			done := later(t, func() controller.Answer { return f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")) })
			arrived(t, srv.entered)
			c.bar(f)
			srv.release()
			answered(t, f, wait(t, "the update", done))
		})
		t.Run(c.name+", as one is fetched after the answer", func(t *testing.T) {
			srv := serve(t, true, stalled(served(imgGood)))
			f := flashRigOf(t, afterwards(t, c.cfg))
			linked("true")(f)
			loc, _, _, _ := taskOf(t, f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")))
			arrived(t, srv.entered)
			c.bar(f)
			srv.release()
			f.settles(t, update.RunRefused, update.PhaseTransfer)
			if st, _, msgs := f.task(t, loc); st != `"Exception"` || !slices.Equal(msgs, []string{"T.1", c.says}) {
				t.Errorf("the Task is %s with %v, want an exception that ends with %s", st, msgs, c.says)
			}
			stops(t, f)
		})
	}
}

var linkOff = refusalOf(424, profile.Redfish, "ResourceInUse")

// installing is the phased service of a controller whose board is the part that an image installs its computer on, on a machine
// that takes an install by answer, with changes.
func installing(t *testing.T, answer machine.Result, changes []machine.Change, set ...func(*update.Config)) *flashed {
	t.Helper()
	cfg := phased()
	cfg.Phases.Verify = update.PhaseTime{}
	cfg.Installs = update.Installs{Computer: "host", Part: "board1"}
	for _, s := range set {
		s(&cfg)
	}
	f := flashRigOf(t, cfg)
	f.m.Script(func(c machine.Command, _ machine.Instant) (machine.Result, []machine.Change) {
		if _, is := c.Act.(machine.Install); is {
			return answer, changes
		}
		return machine.Result{Outcome: machine.Applied}, nil
	})
	return f
}

// An image that sets firmware of the part that installs a computer is one act of the machine's, an install, in place of a flash.
func TestUpdateInstalls(t *testing.T) {
	whole := machine.Install{Computer: "host", Images: []machine.InstallImage{
		{Component: "board1", Firmware: "firmware", Version: "b7"}, {Component: "gpu1", Firmware: "firmware", Version: "v3"}}}
	onItsWay := []machine.Change{holding(boardSlot, "b7"), holding(gpuSlot, "v3")}
	taken := machine.Result{Outcome: machine.Applied}
	acts := func(f *flashed) (installs []machine.Install, others int) {
		for _, c := range f.m.Commands() {
			switch a := c.Act.(type) {
			case machine.Install:
				installs = append(installs, a)
			case machine.Flash, machine.WriteSlot:
				others++
			}
		}
		return installs, others
	}
	wantWhole := func(t *testing.T, f *flashed) {
		t.Helper()
		got, others := acts(f)
		if len(got) != 1 || got[0].Computer != whole.Computer || !slices.Equal(got[0].Images, whole.Images) || others != 0 {
			t.Errorf("the machine was given %+v and %d others, want the one install %+v", got, others, whole)
		}
	}
	t.Run("the update follows it to its end", func(t *testing.T) {
		f := installing(t, taken, onItsWay)
		loc, state, _, _ := taskOf(t, f.push(pushURI, imgTwo))
		wantWhole(t, f)
		f.wantRun(t, "installing", update.RunRunning, update.PhaseApply)
		if state != "Running" {
			t.Errorf("as it installs the Task is %s, want it running", state)
		}
		if a := f.push(pushURI, imgTwo); a.Status == 202 {
			t.Error("another update as it installs was taken")
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(boardSlot),
			holding("board1.firmware.active", "b7"), dropped(gpuSlot), holding(gpuPend, "v3"))
		f.settles(t, update.RunRunning, update.PhaseActivate)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, dropped(gpuPend), holding(gpuAct, "v3"))
		f.settles(t, update.RunCompleted, update.PhaseDone)
		if st, _, _ := f.task(t, loc); st != `"Completed"` {
			t.Errorf("the Task is %s, want it completed", st)
		}
	})
	t.Run("one that the machine refuses ends the Task that runs", func(t *testing.T) {
		f := installing(t, machine.Result{Outcome: machine.Refused, Constraint: statekey.Installing}, nil)
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgTwo))
		f.wantRun(t, "refused", update.RunRefused, update.PhaseApply)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("the Task is %s, want its exception", st)
		}
	})
	t.Run("one that the machine takes and writes nothing of is abandoned", func(t *testing.T) {
		f := installing(t, taken, nil)
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgTwo))
		f.settles(t, update.RunAbandoned, update.PhaseApply)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("the Task is %s, want its exception", st)
		}
	})
	t.Run("a service of no phases follows it from its apply on, which no stall holds", func(t *testing.T) {
		f := installing(t, taken, onItsWay, func(u *update.Config) { u.Phases = nil })
		f.armed(t, update.Stalling{Phase: update.PhaseApply})
		loc, state, _, msgs := taskOf(t, f.push(pushURI, imgTwo))
		wantWhole(t, f)
		if r := f.wantRun(t, "installing", update.RunRunning, update.PhaseApply); r.SHA256 != hexOf(imgTwo) || len(r.Sets) != 2 {
			t.Errorf("the run is %+v, want it of the image and its two versions", r)
		}
		if state != "Running" || len(msgs) != 0 {
			t.Errorf("as it installs the Task is %s with %v, want it running with none", state, msgs)
		}
		if a := f.push(pushURI, imgTwo); a.Status == 202 {
			t.Error("another update as it installs was taken")
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(boardSlot),
			holding("board1.firmware.active", "b7"), dropped(gpuSlot), holding(gpuAct, "v3"))
		f.settles(t, update.RunCompleted, update.PhaseDone)
		if st, pc, _ := f.task(t, loc); st != `"Completed"` || pc != "100" {
			t.Errorf("the Task is %s at %s, want it completed", st, pc)
		}
		if a := f.push(pushURI, imgTwo); a.Status != 202 {
			t.Errorf("an update after it = %d, want it taken", a.Status)
		}
	})
	begun := func(t *testing.T) (*flashed, string) {
		f := installing(t, taken, onItsWay, func(u *update.Config) {
			u.Phases, u.Busy = nil, "busy"
			u.Refusals["busy"] = update.Refusal{Now: &busy.V}
		})
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgTwo))
		return f, loc
	}
	gone := func(t *testing.T, f *flashed, loc string) {
		t.Helper()
		if a := f.do("GET", loc, "", basicFor(admin)); a.Status != 404 {
			t.Errorf("the Task = %d, want gone", a.Status)
		}
	}
	t.Run("with no phases, a reset of the controller loses the Task and the install goes on", func(t *testing.T) {
		f, loc := begun(t)
		f.sim.Reset()
		f.after(bootPause)
		gone(t, f, loc)
		f.wantRun(t, "after the reset", update.RunRunning, update.PhaseApply)
		f.wantRefusal("an update as it installs", f.push(pushURI, imgTwo), busy)
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(boardSlot),
			holding("board1.firmware.active", "b7"), dropped(gpuSlot), holding(gpuAct, "v3"))
		f.settles(t, update.RunCompleted, update.PhaseDone)
		taskOf(t, f.push(pushURI, imgTwo))
	})
	t.Run("with no phases, a restore of the controller abandons it", func(t *testing.T) {
		f, loc := begun(t)
		testkit.Must(t, f.sim.Restore(f.sim.Save()))
		f.wantRun(t, "after the restore", update.RunAbandoned, update.PhaseApply)
		gone(t, f, loc)
		taskOf(t, f.push(pushURI, imgTwo))
	})
	t.Run("one fetched after the answer lets the controller go once it is installed", func(t *testing.T) {
		f := installing(t, taken, onItsWay, func(u *update.Config) {
			u.Phases, u.Fetch = nil, fetching(t, new(atomic.Int32))().Fetch
			u.Fetch.Background = true
		})
		srv := serve(t, true, plain(served(imgTwo)))
		loc, _, _, _ := taskOf(t, f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")))
		f.settles(t, update.RunRunning, update.PhaseApply)
		if st, pc, _ := f.task(t, loc); st != `"Running"` || pc != "50" {
			t.Errorf("as it installs the Task is %s at %s, want it running at 50", st, pc)
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Scheduler}}, dropped(boardSlot),
			holding("board1.firmware.active", "b7"), dropped(gpuSlot), holding(gpuPend, "v3"))
		f.settles(t, update.RunRunning, update.PhaseActivate)
		if a := f.push(pushURI, imgTwo); a.Status != 202 {
			t.Errorf("an update as it waits for its reset = %d, want it taken", a.Status)
		}
	})
	t.Run("an image for other parts alone is flashed", func(t *testing.T) {
		f := installing(t, taken, onItsWay)
		taskOf(t, f.push(pushURI, imgGood))
		if got, others := acts(f); len(got) != 0 || others != 1 {
			t.Errorf("the machine was given %+v and %d others, want one flash", got, others)
		}
	})
}

// A controller that another relays to, which knows no accounts and is handed what the other has read, holds an update to the
// same.
func TestRelayedUpdateInstalls(t *testing.T) {
	f := installing(t, machine.Result{Outcome: machine.Applied},
		[]machine.Change{holding(boardSlot, "b7"), holding(gpuSlot, "v3")})
	link := statekey.Key("card.link.active")
	cfg := f.cfg
	cfg.Phases.TaskAtTransfer = true
	cfg.Requires = []update.Requirement{{That: platform.Guard{Key: link, Equal: true, Word: "true"}, Refusal: "bad-image"}}
	ws := withReset(writesWith(f.f.forms, nil))
	ws.Update = &cfg
	relayed, err := controller.New(writeTree(), direct, f.m, f.clk, controller.WithWrites(ws),
		controller.WithBootTime("bmc", bootPause))
	testkit.Must(t, err)
	ask := func(method, path string, body []byte) controller.Answer {
		return relayed.Answer(context.Background(), &controller.Request{Method: method, Path: path, Body: body},
			controller.Live(f.m.View()))
	}
	if a := ask("POST", pushURI, imgTwo); a.Status != badImage.Now.Status {
		t.Errorf("a push while the link is off = %d, want it refused", a.Status)
	}
	f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(link, "true"))
	loc, state, _, _ := taskOf(t, ask("POST", pushURI, imgTwo))
	if state != "Completed" {
		t.Errorf("the Task is %s, want it completed", state)
	}
	if a := ask("GET", loc, nil); a.Status != 200 {
		t.Errorf("the Task read = %d, want it", a.Status)
	}
	if rs := f.cfg.Ledger.Report().Runs; len(rs) != 2 || rs[1].State != update.RunRunning || rs[1].Phase != update.PhaseApply {
		t.Errorf("the runs are %+v, want the second installing", rs)
	}
}
