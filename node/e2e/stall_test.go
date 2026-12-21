// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/machines"
)

// stalledRun is the first run of the node's ledger once it is stalled in phase, waiting for the controller's moves.
func stalledRun(t *testing.T, r *replay, phase string) controller.Run {
	t.Helper()
	for {
		if rs := updatesOf(t, r).Runs; len(rs) > 0 && rs[0].Stalled && rs[0].Phase == phase {
			return rs[0]
		}
		select {
		case <-moves:
		case <-time.After(30 * time.Second):
			t.Fatalf("no run came to stall in %s, the ledger holds %+v", phase, updatesOf(t, r).Runs)
		}
	}
}

// armStall arms the stall body names, and gives the id it is cleared by.
func armStall(t *testing.T, r *replay, body string) int {
	t.Helper()
	var got struct{ ID int }
	if err := json.Unmarshal([]byte(adminWant(t, r.n, 200, "POST", "/admin/v1/update/stall", body)), &got); err != nil ||
		got.ID == 0 {
		t.Fatalf("the stall armed answered no id (%v)", err)
	}
	return got.ID
}

// taskRead is the Task at loc as a client reads it: its state, its percent complete, and whether it states an end.
func taskRead(t *testing.T, r *replay, loc string) (state string, percent int, ended bool) {
	t.Helper()
	got := r.fetch(t, "GET", loc)
	var tk struct {
		TaskState       string
		PercentComplete int
		EndTime         *string
	}
	if err := json.Unmarshal(got.Body, &tk); got.Status != 200 || err != nil {
		t.Fatalf("the Task = %d %s (%v), want it read", got.Status, got.Body, err)
	}
	return tk.TaskState, tk.PercentComplete, tk.EndTime != nil
}

// The slots of the BIOS, which the good image sets, as the machine holds them.
var (
	biosApplying = machine.Slot("bios", "fw", machine.Applying)
	biosPending  = machine.Slot("bios", "fw", machine.Pending)
	biosActive   = machine.Slot("bios", "fw", machine.Active)
)

// stallPhases are the phases a stall may hold an update in, the percent its Task shows there, the time the update
// takes to reach it, and whether the update's lock of writes holds there.
var stallPhases = []struct {
	phase   string
	percent int
	reach   []time.Duration
	locked  bool
}{
	{controller.PhaseTransfer, 0, nil, false},
	{controller.PhaseVerify, 25, nil, true},
	{controller.PhaseApply, 50, []time.Duration{verifyTime}, true},
	{controller.PhaseActivate, 75, []time.Duration{verifyTime, applyTime}, false},
}

// stalledIn is a phased node, changed as more says, whose first update, of the good image, a stall armed as body holds
// in phase, and the Task's Location.
func stalledIn(t *testing.T, phase string, reach []time.Duration, body string, more ...machines.Change) (*replay, string,
	int) {
	t.Helper()
	r := phasedNode(t, "", "", more...)
	id := armStall(t, r, body)
	got := pushImage(t, r, imageGood)
	loc, _ := wire.Get(got.Headers, "Location")
	if got.Status != 202 || loc == "" {
		t.Fatalf("push = %d, want 202 and a Location", got.Status)
	}
	for _, d := range reach {
		r.clk.Advance(d)
	}
	stalledRun(t, r, phase)
	return r, loc, id
}

// crashedStalled is a phased node whose update a stall holds in its verify, served again after a panic in a request
// crashed it, its restart panicking in torn where that is set; and the stall's id.
func crashedStalled(t *testing.T, torn string) (*replay, int) {
	t.Helper()
	m := phasedMachine(t, "", "")
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Index = 5
	r := modelServed(t, cfg)
	id := armStall(t, r, `{"phase":"verify"}`)
	pushImage(t, r, imageGood)
	stalledRun(t, r, controller.PhaseVerify)
	var armed atomic.Bool
	armed.Store(true)
	faulting(t, func(node int, unit string) {
		switch {
		case node != 5:
		case unit == "redfish" && armed.CompareAndSwap(true, false):
			panic("a view, mid-request")
		case unit == torn:
			panic("a controller torn by the crash")
		}
	})
	addr := r.n.RedfishAddr().String()
	tried(t, addr, systemsAt)
	servingAgain(t, addr)
	return r, id
}

func TestUpdateStall(t *testing.T) {
	t.Run("T-UPDATE-001", func(t *testing.T) {
		t.Run("a stall holds the update in its phase however far the clock goes, the controller busy", func(t *testing.T) {
			for _, c := range stallPhases {
				t.Run(c.phase, func(t *testing.T) {
					r, loc, _ := stalledIn(t, c.phase, c.reach, fmt.Sprintf(`{"phase":%q}`, c.phase))
					was := machineAt(t, r.n, biosPending)
					for range 6 {
						r.clk.Advance(time.Hour)
					}
					if st, pc, ended := taskRead(t, r, loc); st != "Running" || pc != c.percent || ended {
						t.Errorf("the Task is %s at %d%%, ended %v, want running at %d%% with no end", st, pc, ended,
							c.percent)
					}
					if run := stalledRun(t, r, c.phase); run.State != controller.RunRunning || run.Ended != nil {
						t.Errorf("the run is %+v, want it running", run)
					}
					if v := machineAt(t, r.n, biosApplying); v.Text != "" {
						t.Errorf("the BIOS applies %+v in a stall, want nothing applying", v)
					}
					if v := machineAt(t, r.n, biosPending); v != was {
						t.Errorf("the BIOS's pending slot moved from %+v to %+v in a stall", was, v)
					}
					if again := pushImage(t, r, imageGood); again.Status == 202 {
						t.Error("an update while one is stalled was taken")
					}
					patch := r.send(t, r.request("PATCH", "/redfish/v1/Systems/1", r.extra, `{"AssetTag":"x"}`)).Status
					if (patch == 409) != c.locked {
						t.Errorf("a PATCH in the stall = %d, want the lock of writes held %v, as in the phase unstalled",
							patch, c.locked)
					}
				})
			}
		})
		t.Run("a stall holds nothing in the machine before its phase", func(t *testing.T) {
			for _, c := range stallPhases[:3] {
				t.Run(c.phase, func(t *testing.T) {
					r, _, _ := stalledIn(t, c.phase, c.reach, fmt.Sprintf(`{"phase":%q}`, c.phase))
					r.clk.Advance(time.Hour)
					if v := machineAt(t, r.n, biosPending); v.Text != "" {
						t.Errorf("the BIOS's pending slot holds %+v, want no image landed", v)
					}
				})
			}
			r, _, _ := stalledIn(t, controller.PhaseActivate, stallPhases[3].reach, `{"phase":"activate"}`)
			if v := machineAt(t, r.n, biosPending); v.Text != "3.1" {
				t.Errorf("stalled in its activation the BIOS's pending slot holds %+v, want the image landed", v)
			}
		})
		t.Run("a realising reset in an activation stall leaves the Task running and the controller busy", func(t *testing.T) {
			r, loc, _ := stalledIn(t, controller.PhaseActivate, stallPhases[3].reach, `{"phase":"activate"}`)
			reset := r.fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`)
			if reset.Status/100 != 2 {
				t.Fatalf("a host reset = %d, want it taken", reset.Status)
			}
			r.clk.Advance(time.Hour)
			if v := machineAt(t, r.n, biosActive); v.Text != "3.1" {
				t.Fatalf("the BIOS holds %+v after its realising reset, want the image active", v)
			}
			if st, pc, _ := taskRead(t, r, loc); st != "Running" || pc != 75 {
				t.Errorf("the Task is %s at %d%%, want it running at 75%%", st, pc)
			}
			if again := pushImage(t, r, imageGood); again.Status == 202 {
				t.Error("an update while one is stalled was taken")
			}
		})
		t.Run("a clear lets the update go on from its phase, which runs its whole time from the clear", func(t *testing.T) {
			for _, c := range stallPhases[:3] {
				t.Run(c.phase, func(t *testing.T) {
					r, _, id := stalledIn(t, c.phase, c.reach, fmt.Sprintf(`{"phase":%q}`, c.phase))
					r.clk.Advance(time.Hour)
					adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", fmt.Sprintf(`{"id":%d}`, id))
					next := controller.PhaseApply
					switch c.phase {
					case controller.PhaseTransfer:
						runOf(t, r, controller.RunRunning, controller.PhaseVerify)
						r.clk.Advance(verifyTime - time.Second)
						runOf(t, r, controller.RunRunning, controller.PhaseVerify)
						r.clk.Advance(time.Second)
					case controller.PhaseVerify:
						r.clk.Advance(verifyTime - time.Second)
						runOf(t, r, controller.RunRunning, controller.PhaseVerify)
						r.clk.Advance(time.Second)
					case controller.PhaseApply:
						if v := machineAt(t, r.n, biosApplying); v.Text != "3.1" {
							t.Errorf("the BIOS applies %+v at the clear, want the image", v)
						}
						r.clk.Advance(applyTime)
						next = controller.PhaseActivate
					}
					if run := runOf(t, r, controller.RunRunning, next); run.Stalled {
						t.Errorf("the run is %+v after the clear, want it no longer stalled", run)
					}
				})
			}
			t.Run("activate", func(t *testing.T) {
				r, _, id := stalledIn(t, controller.PhaseActivate, stallPhases[3].reach, `{"phase":"activate"}`)
				adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", fmt.Sprintf(`{"id":%d}`, id))
				for {
					if run := runOf(t, r, controller.RunRunning, controller.PhaseActivate); !run.Stalled {
						break
					}
					<-moves
				}
				if again := pushImage(t, r, imageGood); again.Status != 202 {
					t.Errorf("an update once the stall cleared, awaiting its activation = %d, want it taken", again.Status)
				}
			})
			t.Run("all", func(t *testing.T) {
				r, _, _ := stalledIn(t, controller.PhaseVerify, nil, `{"phase":"verify"}`)
				adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", `{"all":true}`)
				r.clk.Advance(verifyTime)
				runOf(t, r, controller.RunRunning, controller.PhaseApply)
			})
		})
		t.Run("a controller reset abandons a stalled update as a reset in that phase does", func(t *testing.T) {
			for _, c := range stallPhases[:3] {
				t.Run(c.phase, func(t *testing.T) {
					r, loc, _ := stalledIn(t, c.phase, c.reach, fmt.Sprintf(`{"phase":%q}`, c.phase))
					adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
					run := runOf(t, r, controller.RunAbandoned, c.phase)
					if run.Ended == nil || run.Stalled {
						t.Errorf("the run is %+v, want it ended and no longer stalled", run)
					}
					r.clk.Advance(bootTimeOf(t) + verifyTime + applyTime)
					if v, p := machineAt(t, r.n, biosApplying), machineAt(t, r.n, biosPending); v.Text != "" || p.Text != "" {
						t.Errorf("the BIOS holds %+v applying and %+v pending after the reset, want no image", v, p)
					}
					if got := r.fetch(t, "GET", loc); got.Status != 404 {
						t.Errorf("the Task after the reset = %d, want gone", got.Status)
					}
					if again := pushImage(t, r, imageGood); again.Status != 202 {
						t.Errorf("an update after the reset = %d, want the controller free", again.Status)
					}
				})
			}
			t.Run("activate", func(t *testing.T) {
				r, _, _ := stalledIn(t, controller.PhaseActivate, stallPhases[3].reach, `{"phase":"activate"}`)
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
				for {
					if run := runOf(t, r, controller.RunRunning, controller.PhaseActivate); !run.Stalled {
						break
					}
					<-moves
				}
				r.clk.Advance(bootTimeOf(t))
				if again := pushImage(t, r, imageGood); again.Status != 202 {
					t.Errorf("an update after the reset = %d, want the controller free", again.Status)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
				r.clk.Advance(bootTimeOf(t))
				runOf(t, r, controller.RunCompleted, controller.PhaseDone)
			})
			t.Run("activate, its images all realised in the stall", func(t *testing.T) {
				hostOnly := machines.Replace(phasedHW, "  bmc.image: {realisedBy: controller-reset",
					"  bmc.image: {realisedBy: host-reset")
				r, loc, _ := stalledIn(t, controller.PhaseActivate, stallPhases[3].reach, `{"phase":"activate"}`, hostOnly)
				reset := r.fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`)
				if reset.Status/100 != 2 {
					t.Fatalf("a host reset = %d, want it taken", reset.Status)
				}
				r.clk.Advance(time.Hour)
				stalledRun(t, r, controller.PhaseActivate)
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
				if run := runOf(t, r, controller.RunCompleted, controller.PhaseDone); run.Stalled || run.Ended == nil {
					t.Errorf("the run is %+v, want it ended and no longer stalled", run)
				}
				r.clk.Advance(bootTimeOf(t))
				if got := r.fetch(t, "GET", loc); got.Status != 404 {
					t.Errorf("the Task after the reset = %d, want gone", got.Status)
				}
			})
		})
		t.Run("a count of one stalls the first update alone", func(t *testing.T) {
			r, _, _ := stalledIn(t, controller.PhaseVerify, nil, `{"phase":"verify","count":1}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			runOf(t, r, controller.RunAbandoned, controller.PhaseVerify)
			r.clk.Advance(bootTimeOf(t))
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Fatalf("the second update = %d, want it taken", got.Status)
			}
			r.clk.Advance(verifyTime)
			for {
				rs := updatesOf(t, r).Runs
				if len(rs) == 2 && rs[1].Phase == controller.PhaseApply && !rs[1].Stalled {
					break
				}
				select {
				case <-moves:
				case <-time.After(30 * time.Second):
					t.Fatalf("the second update did not pass its verify, the ledger holds %+v", rs)
				}
			}
			if st := updatesOf(t, r).Stalls; len(st) != 1 || st[0].Applied != 1 || st[0].Phase != controller.PhaseVerify {
				t.Errorf("the stalls armed are %+v, want the one applied once", st)
			}
		})
		t.Run("a count is spent only by an update that reaches the stalled phase", func(t *testing.T) {
			r := phasedNode(t, "", "")
			armStall(t, r, `{"phase":"apply","count":1}`)
			pushImage(t, r, imageGood)
			runOf(t, r, controller.RunRunning, controller.PhaseVerify)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			runOf(t, r, controller.RunAbandoned, controller.PhaseVerify)
			r.clk.Advance(bootTimeOf(t))
			if st := updatesOf(t, r).Stalls; len(st) != 1 || st[0].Applied != 0 {
				t.Errorf("the stalls armed are %+v after an update abandoned before its apply, want the one unspent", st)
			}
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Fatalf("the second update = %d, want it taken", got.Status)
			}
			r.clk.Advance(verifyTime)
			for {
				rs := updatesOf(t, r).Runs
				if len(rs) == 2 && rs[1].Phase == controller.PhaseApply && rs[1].Stalled {
					break
				}
				select {
				case <-moves:
				case <-time.After(30 * time.Second):
					t.Fatalf("the second update did not stall in its apply, the ledger holds %+v", rs)
				}
			}
			if st := updatesOf(t, r).Stalls; len(st) != 1 || st[0].Applied != 1 {
				t.Errorf("the stalls armed are %+v, want the one spent once", st)
			}
		})
		t.Run("a crash ends the stall of the update its controllers held, which a clear then wakes nowhere", func(t *testing.T) {
			// keeping is the restart taking the controller's durable state.
			for _, c := range []struct{ name, torn string }{{"its state taken", ""}, {"a panic taking its state", "keeping"}} {
				t.Run(c.name, func(t *testing.T) {
					r, id := crashedStalled(t, c.torn)
					if run := updatesOf(t, r).Runs[0]; run.Stalled || run.State != controller.RunAbandoned || run.Ended == nil {
						t.Errorf("the run after the crash is %+v, want it abandoned as a reset abandons it, no longer stalled",
							run)
					}
					adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", fmt.Sprintf(`{"id":%d}`, id))
					r.clk.Advance(verifyTime + applyTime)
					if v, p := machineAt(t, r.n, biosApplying), machineAt(t, r.n, biosPending); v.Text != "" || p.Text != "" {
						t.Errorf("the BIOS holds %+v applying and %+v pending after the clear, want no image", v, p)
					}
				})
			}
		})
		t.Run("a restart that panics ending a controller's updates lists it and serves on", func(t *testing.T) {
			r, _ := crashedStalled(t, "ending")
			var units []string
			for _, f := range r.n.Validity().Failures {
				units = append(units, f.Unit)
			}
			if slices.Sort(units); !slices.Equal(units, []string{"bmc", "redfish"}) {
				t.Errorf("failures in %v, want the view's panic and the controller's", units)
			}
		})
		t.Run("an update a crash panicked partway through ending is never resumed by a clear", func(t *testing.T) {
			var armed atomic.Bool
			armed.Store(true)
			t.Cleanup(controller.OnUnland(func() {
				if armed.CompareAndSwap(true, false) {
					panic("a controller torn by the crash")
				}
			}))
			r, id := crashedStalled(t, "")
			if armed.Load() {
				t.Fatal("the crash took no update from the controller")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/update/stall/clear", fmt.Sprintf(`{"id":%d}`, id))
			r.clk.Advance(verifyTime + applyTime)
			if v, p := machineAt(t, r.n, biosApplying), machineAt(t, r.n, biosPending); v.Text != "" || p.Text != "" {
				t.Errorf("the BIOS holds %+v applying and %+v pending after the clear, want no image", v, p)
			}
			if run := updatesOf(t, r).Runs[0]; run.State != controller.RunAbandoned && run.Phase != controller.PhaseVerify {
				t.Errorf("the run after the clear is %+v, want it abandoned or still in its verify", run)
			}
		})
		t.Run("a node whose updates run in no phases refuses a stall as a conflict, and arms nothing", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				for _, c := range [][2]string{{"update/stall", `{"phase":"verify"}`}, {"update/stall/clear", `{"id":1}`},
					{"update/stall/clear", `{"all":true}`}} {
					adminWant(t, r.n, 409, "POST", "/admin/v1/"+c[0], c[1], "no-phases")
				}
				if rep := updatesOf(t, r); len(rep.Stalls) != 0 {
					t.Errorf("the updates report %+v armed, want no stall", rep.Stalls)
				}
			})
		})
		t.Run("a stall not well formed is a bad request, and arms nothing", func(t *testing.T) {
			r := phasedNode(t, "", "")
			for name, c := range map[string][3]string{
				"a phase there is not":           {"update/stall", `{"phase":"later"}`, "bad-body"},
				"no phase":                       {"update/stall", `{}`, "bad-body"},
				"a controller the node lacks":    {"update/stall", `{"phase":"verify","controller":"nowhere"}`, "no-controller"},
				"a component nothing flashes":    {"update/stall", `{"phase":"verify","component":"board"}`, "no-component"},
				"a count below none":             {"update/stall", `{"phase":"verify","count":-1}`, "bad-body"},
				"a window that is none":          {"update/stall", `{"phase":"verify","window":{"after":"soon"}}`, "bad-body"},
				"a clear of an entry not held":   {"update/stall/clear", `{"id":7}`, "no-entry"},
				"a clear with neither id or all": {"update/stall/clear", `{}`, "bad-body"},
			} {
				if code, got := adminSend(t, r.n, "POST", "/admin/v1/"+c[0], c[1]); code != 400 || got != nodetest.Refused(c[2]) {
					t.Errorf("%s = %d %q, want 400 %s", name, code, got, c[2])
				}
			}
			if got := updatesOf(t, r).Stalls; len(got) != 0 {
				t.Errorf("a refused stall left %+v armed", got)
			}
			for range 64 {
				armStall(t, r, `{"phase":"verify"}`)
			}
			adminWant(t, r.n, 409, "POST", "/admin/v1/update/stall", `{"phase":"verify"}`, "arms-full")
		})
		t.Run("a stall is an act the schedule can fire", func(t *testing.T) {
			r := phasedNode(t, "", "")
			adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
				`{"after":"1m","act":"update-stall","body":{"phase":"verify"}}`)
			r.clk.Advance(time.Minute)
			pushImage(t, r, imageGood)
			stalledRun(t, r, controller.PhaseVerify)
		})
	})
}
