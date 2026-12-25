// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// afterwards is the phased service, taking SimpleUpdates that it answers before it fetches their image.
func afterwards(t *testing.T, changes ...func(*update.Config)) update.Config {
	t.Helper()
	cfg := phased()
	cfg.Fetch = fetching(t, new(atomic.Int32))().Fetch
	cfg.Fetch.Background = true
	cfg.Busy = "busy"
	cfg.Refusals["busy"] = update.Refusal{Now: &busy.V}
	for _, c := range changes {
		c(&cfg)
	}
	return cfg
}

// begun is a rig of cfg whose SimpleUpdate has been answered while the server holds its image back, and the Task's path.
func begun(t *testing.T, cfg update.Config, then http.HandlerFunc, opts ...controller.Option) (*flashed, *site, string) {
	t.Helper()
	srv := serve(t, true, stalled(then))
	f := flashRigOf(t, cfg, opts...)
	a := f.simple(simpleBody(srv.uri("fw.bin"), "HTTPS"))
	loc, state, _, msgs := taskOf(t, a)
	percent, _ := valueAt(t, a, "/PercentComplete")
	if state != "Running" || percent != "0" || cfg.Phases != nil && !slices.Equal(msgs, []string{"T.1"}) {
		t.Fatalf("the Task answered is %s at %s with %v, want it running at 0", state, percent, msgs)
	}
	arrived(t, srv.entered)
	return f, srv, loc
}

// goes waits for the server to see the client of its image go.
func (s *site) goes(t *testing.T) {
	t.Helper()
	select {
	case <-s.gone:
	case <-time.After(failsafe):
		t.Fatal("the fetch went on")
	}
}

func TestFetchInBackground(t *testing.T) {
	t.Run("the image arrives after the answer, the controller held until it is applied", func(t *testing.T) {
		f, srv, loc := begun(t, afterwards(t), served(imgGood))
		f.wantRun(t, "as it is fetched", update.RunRunning, update.PhaseTransfer)
		f.wantRefusal("a push meanwhile", f.push(pushURI, imgGood), busy)
		f.wantRefusal("a SimpleUpdate meanwhile", f.simple(simpleBody(srv.uri("x"), "HTTPS")), busy)
		f.wantDone("a reset of the computer meanwhile", f.write("POST", reset1, resetBody("On")))
		srv.release()
		f.settles(t, update.RunRunning, update.PhaseVerify)
		if st, pc, msgs := f.task(t, loc); st != `"Running"` || pc != "25" || !slices.Equal(msgs, []string{"T.1", "V.1"}) {
			t.Errorf("once the image has arrived the Task is %s at %s with %v, want its verify", st, pc, msgs)
		}
		f.wantRefusal("a push as it verifies", f.push(pushURI, imgGood), busy)
		f.after(verifyFor)
		if got := f.flashes(); len(got) != 1 || got[0].Version != "v2" {
			t.Fatalf("flashes %+v, want the image's", got)
		}
		f.applyDone("v2")
		f.settles(t, update.RunRunning, update.PhaseActivate)
		taskOf(t, f.push(pushURI, imgGood)) // the claim is let go
	})
	t.Run("the client's going does not end it", func(t *testing.T) {
		srv := serve(t, true, stalled(served(imgGood)))
		f := flashRigOf(t, afterwards(t))
		ctx, cancel := context.WithCancel(context.Background())
		taskOf(t, f.simpleBy(ctx, simpleBody(srv.uri("fw.bin"), "HTTPS")))
		arrived(t, srv.entered)
		cancel()
		srv.release()
		f.settles(t, update.RunRunning, update.PhaseVerify)
	})
	t.Run("an image that nothing names sets nothing, and has no phase", func(t *testing.T) {
		f, srv, loc := begun(t, afterwards(t, func(u *update.Config) { u.Catalogue = nil }), served(imgOther))
		srv.release()
		f.settles(t, update.RunCompleted, update.PhaseDone)
		f.wantNoCommand("an image that sets nothing")
		if r := f.run(t); !r.Unmapped || len(r.Sets) != 0 {
			t.Errorf("the run is %+v, want it unmapped", r)
		}
		if st, pc, _ := f.task(t, loc); st != `"Completed"` || pc != "100" {
			t.Errorf("the Task is %s at %s, want it completed", st, pc)
		}
	})
	t.Run("nor does one that is pushed", func(t *testing.T) {
		f := flashRigOf(t, afterwards(t, func(u *update.Config) { u.Catalogue = nil }))
		if _, state, _, _ := taskOf(t, f.push(pushURI, imgOther)); state != "Completed" {
			t.Errorf("the Task is %s, want it completed", state)
		}
		f.wantNoCommand("a pushed image that sets nothing")
	})
	t.Run("a service of no phases writes the slots and ends the Task as the image arrives", func(t *testing.T) {
		for _, c := range []struct {
			name          string
			image         []byte
			refuse        bool
			state, phase  string
			task, percent string
			unmapped      bool
		}{
			{"taken", imgGood, false, update.RunCompleted, update.PhaseDone, `"Completed"`, "100", false},
			{"refused by the machine", imgGood, true, update.RunRefused, update.PhaseApply, `"Exception"`, "0", false},
			{"of no version", imgOther, false, update.RunCompleted, update.PhaseDone, `"Completed"`, "100", true},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := afterwards(t, func(u *update.Config) {
					u.Phases = nil
					if c.unmapped {
						u.Catalogue = nil
					}
				})
				f, srv, loc := begun(t, cfg, served(c.image))
				if c.refuse {
					f.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
						return machine.Result{Outcome: machine.Refused, Constraint: "dark"}, nil
					})
				}
				srv.release()
				f.settles(t, c.state, c.phase)
				st, pc, msgs := f.task(t, loc)
				says := slices.Equal(msgs, []string{direct.MessageID.V + "ResourceInUse"})
				if st != c.task || pc != c.percent || says != c.refuse {
					t.Errorf("the Task is %s at %s with %v, want %s at %s", st, pc, msgs, c.task, c.percent)
				}
				wrote := slices.ContainsFunc(f.m.Commands(), func(m machine.Command) bool {
					return m.Act == slotsOf(map[string]string{"gpu.firmware": "v2"})[0]
				})
				if r := f.run(t); r.Unmapped != c.unmapped || wrote == c.unmapped || r.SHA256 != hexOf(c.image) {
					t.Errorf("the run is %+v and wrote a slot %v", r, wrote)
				}
				f.m.Script(f.script)
				if a := f.push(pushURI, c.image); a.Status != 202 {
					t.Errorf("an update after it = %d, want it taken", a.Status)
				}
			})
		}
	})
}

// What is wrong with the fetch or with the image ends the one Task that was answered, in the transfer.
func TestFetchInBackgroundRefused(t *testing.T) {
	missing := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }
	failing := func(r update.Refusal) func(*update.Config) {
		return func(u *update.Config) { u.FetchFailed, u.Refusals["failed"] = "failed", r }
	}
	for _, c := range []struct {
		name  string
		serve http.HandlerFunc
		cfg   func(*update.Config)
		msgs  []string
		by    string
	}{
		{"a fetch that failed", missing, func(*update.Config) {}, []string{"T.1", "Update.1.0.TransferFailed"}, ""},
		{"a fetch that failed, by a Task of the set's", missing,
			failing(update.Refusal{Task: &update.TaskEnd{Phase: update.PhaseVerify, Messages: []string{"F.1"}}}),
			[]string{"T.1", "F.1"}, ""},
		{"a fetch that failed, by an answer", missing, failing(badImage), []string{"T.1"}, ""},
		{"an image refused by an answer", served(imgBad), func(*update.Config) {}, []string{"T.1"}, update.ByImage},
		{"an image refused by a Task that ends in a later phase", served(imgOther),
			func(u *update.Config) { u.Mismatch = "verify-fail" }, []string{"T.1", "Update.1.0.VerificationFailed"},
			update.ByImage},
		{"an image that nothing names, by no form", served(imgOther), func(*update.Config) {}, []string{"T.1"}, update.ByImage},
		{"an image that the steps do not allow", served(imgGood), func(u *update.Config) {
			u.Blocked = "bad-image"
			u.Follows = func(machine.Instant, []machine.WriteSlot) bool { return false }
		}, []string{"T.1"}, update.ByStep},
		{"an image too large", served(imgGood), func(u *update.Config) { u.MaxImage = 3 },
			[]string{"T.1", "Update.1.0.TransferFailed"}, ""},
		{"an image too large for a fetch", served(imgGood), func(u *update.Config) { u.Fetch.MaxImage = 3 },
			[]string{"T.1", "Update.1.0.TransferFailed"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, srv, loc := begun(t, afterwards(t, c.cfg), c.serve)
			srv.release()
			f.settles(t, update.RunRefused, update.PhaseTransfer)
			if r := f.run(t); r.By != c.by || r.Ended == nil {
				t.Errorf("the run is %+v, want it ended by %q", r, c.by)
			}
			if st, pc, msgs := f.task(t, loc); st != `"Exception"` || pc != "0" || !slices.Equal(msgs, c.msgs) {
				t.Errorf("the Task is %s at %s with %v, want an exception at 0 with %v", st, pc, msgs, c.msgs)
			}
			if n, _ := valueAt(t, f.read(tasks), "/Members@odata.count"); n != "1" {
				t.Errorf("the collection counts %s Tasks, want the one", n)
			}
			f.after(verifyFor)
			f.wantNoCommand("a refused image")
			if a := f.push(pushURI, imgGood); a.Status == busy.V.Status {
				t.Error("the controller is still busy")
			}
		})
	}
	t.Run("an armed refusal meets it as its image arrives", func(t *testing.T) {
		f, srv, _ := begun(t, afterwards(t), served(imgGood))
		_, err := f.cfg.Ledger.Refuse(update.Arming{Form: "bad-image", Component: "gpu1"}, f.clk.Now())
		testkit.Must(t, err)
		srv.release()
		f.settles(t, update.RunRefused, update.PhaseTransfer)
		if r := f.run(t); r.By != update.ByAct {
			t.Errorf("the run was refused by %q, want the act", r.By)
		}
	})
}

// A server that answers nothing, or never ends its image, holds the controller no longer than the fetch's limit.
func TestFetchInBackgroundLimit(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"answers nothing": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"drips": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(1<<19))
			for r.Context().Err() == nil {
				_, _ = w.Write([]byte{0})
				_ = http.NewResponseController(w).Flush()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, false, plain(h))
			f := flashRigOf(t, afterwards(t, func(u *update.Config) { u.Fetch.Limit = 20 * time.Millisecond }))
			loc, _, _, _ := taskOf(t, f.simple(simpleBody(srv.uri("fw.bin"), "HTTP")))
			f.settles(t, update.RunRefused, update.PhaseTransfer)
			if st, _, msgs := f.task(t, loc); st != `"Exception"` || !slices.Contains(msgs, "Update.1.0.TransferFailed") {
				t.Errorf("the Task is %s with %v, want a failed transfer", st, msgs)
			}
			if a := f.push(pushURI, imgGood); a.Status != 202 {
				t.Errorf("an update after it = %d, want it taken", a.Status)
			}
		})
	}
}

// Whatever takes an update from its controller ends the fetch at once: no goroutine of it is left, and its image sets nothing.
func TestFetchInBackgroundEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(*testing.T, *flashed)
		// listed is the Tasks that the controller holds after it, -1 where it answers no more.
		listed int
	}{
		{"a reset of the controller", func(_ *testing.T, f *flashed) { f.sim.Reset(); f.clk.Advance(bootPause) }, 0},
		{"a crash", func(_ *testing.T, f *flashed) { f.sim.Crashed() }, 0},
		{"a restore", func(t *testing.T, f *flashed) { testkit.Must(t, f.sim.Restore(f.sim.Save())) }, 0},
		{"another controller in its place", func(t *testing.T, f *flashed) {
			next := f.successorOn(t, f.m, &f.cfg)
			next.sim.Continue(f.sim)
			f.wrig = next
		}, 0},
		{"the end of the machine", func(t *testing.T, f *flashed) {
			f.m.Stop()
			f.settles(t, update.RunAbandoned, update.PhaseTransfer)
		}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, srv, loc := begun(t, afterwards(t), served(imgGood))
			c.end(t, f)
			srv.goes(t)
			update.Unwatched()
			if r := f.wantRun(t, "ended", update.RunAbandoned, update.PhaseTransfer); r.Ended == nil {
				t.Error("the run has no end")
			}
			if n, _ := valueAt(t, f.read(tasks), "/Members@odata.count"); n != strconv.Itoa(c.listed) {
				t.Errorf("the controller lists %s Tasks, want %d", n, c.listed)
			}
			if c.listed > 0 {
				if st, _, _ := f.task(t, loc); st != `"Exception"` {
					t.Errorf("the Task is %s, want its exception", st)
				}
			}
			if got := f.flashes(); len(got) != 0 {
				t.Errorf("flashes %+v, want none", got)
			}
			if a := f.push(pushURI, imgGood); a.Status != 202 {
				t.Errorf("an update after it = %d, want the controller free", a.Status)
			}
		})
	}
	t.Run("an image that comes to a controller with no power sets nothing", func(t *testing.T) {
		f, srv, loc := begun(t, afterwards(t), served(imgGood))
		feed := func(state string) {
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}}, holding(statekey.UnitPower, state))
		}
		feed(statekey.ACOff)
		srv.release()
		f.settles(t, update.RunAbandoned, update.PhaseTransfer)
		feed(statekey.Standby)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("the Task is %s, want its exception", st)
		}
	})
	for name, up := range map[string]bool{"a controller that is up again": true, "one that is down": false} {
		t.Run("a reset as the image waits for the turn of "+name, func(t *testing.T) {
			var f *flashed
			reset := make(chan time.Time, 1)
			f, srv, _ := begun(t, afterwards(t), served(imgGood), controller.WithItself(func(do func()) {
				f.sim.Reset()
				reset <- f.clk.Now()
				f.clk.Advance(bootPause)
				if up {
					do()
				}
			}))
			srv.release()
			at := <-reset
			update.Unwatched()
			if r := f.wantRun(t, "reset", update.RunAbandoned, update.PhaseTransfer); !r.Ended.Equal(at) {
				t.Errorf("the run ended at %v, want the reset's %v", r.Ended, at)
			}
			if got := f.flashes(); len(got) != 0 {
				t.Errorf("flashes %+v, want none", got)
			}
		})
	}
}

// A stall in the transfer holds an update whose image has arrived there, as it does one that was pushed.
func TestFetchInBackgroundStalled(t *testing.T) {
	held := func(t *testing.T) (*flashed, int, string) {
		t.Helper()
		f, srv, loc := begun(t, afterwards(t), served(imgGood))
		id := f.armed(t, update.Stalling{Phase: update.PhaseTransfer, Component: "gpu1"})
		srv.release()
		f.stalledAt(t, update.PhaseTransfer)
		update.Unwatched()
		if st, pc, _ := f.task(t, loc); st != `"Running"` || pc != "0" {
			t.Fatalf("stalled the Task is %s at %s, want it running at 0", st, pc)
		}
		f.wantRefusal("another update", f.push(pushURI, imgGood), busy)
		return f, id, loc
	}
	t.Run("cleared, it goes on", func(t *testing.T) {
		f, id, _ := held(t)
		testkit.Must(t, f.cfg.Ledger.ClearStall(id))
		f.wantRun(t, "cleared", update.RunRunning, update.PhaseVerify)
	})
	t.Run("a reset abandons it", func(t *testing.T) {
		f, _, _ := held(t)
		f.sim.Reset()
		f.wantRun(t, "reset", update.RunAbandoned, update.PhaseTransfer)
	})
}
