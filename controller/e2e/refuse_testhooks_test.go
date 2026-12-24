// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
)

// lockedRefusals is the phased service with every write locked while busy, and a refusal stated for each phase a Task may
// end in.
func lockedRefusals() controller.Update {
	cfg := phased()
	cfg.Busy = "busy"
	cfg.Refusals["busy"] = controller.UpdateRefusal{Now: &profile.Refusal{Status: 409, Form: profile.Redfish,
		Message: "ResourceInUse"}}
	cfg.Phases.LockWrites = true
	for _, phase := range []string{"transfer", "verify", "apply", "activate"} {
		cfg.Refusals["in-"+phase] = controller.UpdateRefusal{Task: &controller.TaskEnd{Phase: phase,
			Messages: []string{"R." + phase}}}
	}
	return cfg
}

func TestArmedRefusalPhased(t *testing.T) {
	for _, c := range []struct {
		phase string
		ends  time.Duration // from the answer
		ran   []string      // the phases' messages the Task shows when it ends
	}{
		{"verify", verifyFor, []string{"T.1", "V.1"}},
		{"apply", verifyFor, []string{"T.1", "V.1"}},
		{"activate", verifyFor + applyFor, []string{"T.1", "V.1", "A.1"}},
	} {
		for _, steps := range []int{1, 7} {
			t.Run(fmt.Sprintf("a refusal in %s runs until its instant, in %d steps", c.phase, steps), func(t *testing.T) {
				cfg := lockedRefusals()
				f := flashRigOn(t, tagged(), cfg)
				arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-" + c.phase})
				began := f.clk.Now()
				loc, state, _, msgs := taskOf(t, f.push(pushURI, imgGood))
				if state != "Running" || !slices.Equal(msgs, []string{"T.1", "V.1"}) {
					t.Fatalf("at the answer the Task is %s with %v, want running in its verify", state, msgs)
				}
				f.wantRun(t, "at the answer", controller.RunRunning, controller.PhaseVerify)
				if a := f.write("PATCH", sys1, `{"AssetTag":"x"}`); a.Status != 409 {
					t.Errorf("a PATCH while the refused update runs = %d, want the lock's busy form", a.Status)
				}
				if a := f.push(pushURI, imgGood); a.Status != 409 {
					t.Errorf("a second update while the refused one runs = %d, want busy", a.Status)
				}
				step := (c.ends - time.Second) / time.Duration(steps)
				for range steps {
					f.after(step)
				}
				f.after(c.ends - time.Second - step*time.Duration(steps))
				if st, _, _ := f.task(t, loc); st != `"Running"` {
					t.Fatalf("a second before its instant the Task is %s, want running", st)
				}
				f.after(time.Hour)
				st, _, msgs := f.task(t, loc)
				if want := append(slices.Clone(c.ran), "R."+c.phase); st != `"Exception"` || !slices.Equal(msgs, want) {
					t.Errorf("after its instant the Task is %s with %v, want an exception with %v", st, msgs, want)
				}
				r := f.wantRun(t, "after its instant", controller.RunRefused, c.phase)
				if r.By != controller.ByAct || r.Ended == nil || !r.Ended.Equal(began.Add(c.ends)) {
					t.Errorf("the run is by %q and ended %v, want by act at %v", r.By, r.Ended, began.Add(c.ends))
				}
				if got, _ := valueAt(t, f.read(loc), "/EndTime"); got != `"`+began.Add(c.ends).UTC().Format(time.RFC3339)+`"` {
					t.Errorf("the Task ended at %s, want its instant", got)
				}
				if got := f.flashes(); len(got) != 0 {
					t.Errorf("a refused update flashed %+v", got)
				}
				if a := f.write("PATCH", sys1, `{"AssetTag":"x"}`); a.Status == 409 {
					t.Error("a PATCH once the refusal ended is still locked")
				}
				if _, state, _, _ := taskOf(t, f.push(pushURI, imgGood)); state != "Running" {
					t.Errorf("an update after the refusal ended is %s, want running", state)
				}
			})
		}
	}
	t.Run("an activate refusal shows the apply from the verify's end, flashing nothing", func(t *testing.T) {
		cfg := lockedRefusals()
		f := flashRigOn(t, tagged(), cfg)
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-activate"})
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
		f.after(verifyFor)
		if st, pc, msgs := f.task(t, loc); st != `"Running"` || pc != "50" ||
			!slices.Equal(msgs, []string{"T.1", "V.1", "A.1"}) {
			t.Errorf("in the apply the Task is %s at %s with %v, want running in its apply", st, pc, msgs)
		}
		f.wantRun(t, "in the apply", controller.RunRunning, controller.PhaseApply)
		if len(f.flashes()) != 0 {
			t.Error("a refused update flashed")
		}
	})
	t.Run("an activate refusal waits out the longest apply of the firmware its image sets", func(t *testing.T) {
		cfg := lockedRefusals()
		cfg.Rule = func(string, string) controller.FlashRule { return controller.FlashRule{Apply: 5 * time.Minute} }
		f := flashRigOn(t, tagged(), cfg)
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-activate"})
		loc, _, _, _ := taskOf(t, f.push(pushURI, imgGood))
		f.after(verifyFor + 5*time.Minute - time.Second)
		if st, _, _ := f.task(t, loc); st != `"Running"` {
			t.Errorf("a second before the rule's apply ends the Task is %s, want running", st)
		}
		f.after(time.Second)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("as the rule's apply ends the Task is %s, want an exception", st)
		}
	})
	t.Run("a transfer refusal ends at once, holding nothing", func(t *testing.T) {
		cfg := lockedRefusals()
		f := flashRigOn(t, tagged(), cfg)
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-transfer"})
		if _, state, _, msgs := taskOf(t, f.push(pushURI, imgGood)); state != "Exception" ||
			!slices.Equal(msgs, []string{"T.1", "R.transfer"}) {
			t.Errorf("the Task is %s with %v, want an exception at once after the transfer", state, msgs)
		}
		f.wantRun(t, "at the answer", controller.RunRefused, controller.PhaseTransfer)
		if a := f.write("PATCH", sys1, `{"AssetTag":"x"}`); a.Status == 409 {
			t.Error("a PATCH after a transfer refusal is locked")
		}
	})
	t.Run("the image's own task refusal runs to its instant too", func(t *testing.T) {
		cfg := lockedRefusals()
		f := flashRigOn(t, tagged(), cfg)
		if _, err := cfg.Ledger.Expect(controller.Expectation{SHA256: hexOf(imgGood), Refuse: "in-apply"}); err != nil {
			t.Fatal(err)
		}
		loc, state, _, _ := taskOf(t, f.push(pushURI, imgGood))
		if state != "Running" {
			t.Fatalf("at the answer the Task is %s, want running", state)
		}
		f.after(verifyFor)
		if st, _, _ := f.task(t, loc); st != `"Exception"` {
			t.Errorf("at the verify's end the Task is %s, want an exception", st)
		}
		if r := f.wantRun(t, "at its instant", controller.RunRefused, controller.PhaseApply); r.By != controller.ByImage {
			t.Errorf("the run is by %q, want image", r.By)
		}
	})
	t.Run("a reset in the verify of a refusal abandons it, and nothing ends it later", func(t *testing.T) {
		cfg := lockedRefusals()
		f := flashRigOn(t, tagged(), cfg)
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-verify"})
		f.push(pushURI, imgGood)
		f.sim.Reset()
		f.after(time.Hour)
		if r := f.wantRun(t, "after the reset", controller.RunAbandoned, controller.PhaseVerify); r.By != "" {
			t.Errorf("an abandoned run says it was refused by %q", r.By)
		}
		if c := cfg.Ledger.Counts(); c.Refused != 0 {
			t.Errorf("counts %+v, want the abandoned refusal not counted as refused", c)
		}
	})
	t.Run("a reset while an activate refusal shows its apply abandons it there, which flashed nothing", func(t *testing.T) {
		cfg := lockedRefusals()
		f := flashRigOn(t, tagged(), cfg)
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "in-activate"})
		f.push(pushURI, imgGood)
		f.after(verifyFor)
		f.sim.Reset()
		f.after(time.Hour)
		f.wantRun(t, "after the reset", controller.RunAbandoned, controller.PhaseApply)
	})
}

func TestArmedRefusalUnjudged(t *testing.T) {
	unapplied := func(t *testing.T, what string, l *controller.Ledger) {
		t.Helper()
		if got := l.Report().Armed; len(got) != 1 || got[0].Applied != 0 {
			t.Errorf("%s: the armed list is %+v, want the entry unapplied", what, got)
		}
	}
	t.Run("an update refused before its image is judged uses none of the count", func(t *testing.T) {
		cfg := refusalOnly()
		w := updateRig(t, families[0], cfg)
		arming(t, w, cfg.Ledger, controller.Arming{Form: "bad-image", Count: 0})
		if a := w.stream(pushURI, bytes.NewReader(nil), cfg.MaxImage+1); a.Status == 202 || a.Status == 422 {
			t.Errorf("an image declared over the bound answered %d, want the too-large form", a.Status)
		}
		if a := w.stream(pushURI, bytes.NewReader(make([]byte, 2<<20)), 2<<20-1); a.Status == 202 || a.Status == 422 {
			t.Errorf("an image read past the bound answered %d, want the too-large form", a.Status)
		}
		if a := w.push(pushURI, nil); a.Status == 202 || a.Status == 422 {
			t.Errorf("an empty image answered %d, want the malformed form", a.Status)
		}
		unapplied(t, "after too-large and malformed updates", cfg.Ledger)
	})
	t.Run("a busy update uses none of the count", func(t *testing.T) {
		cfg := phased()
		f := flashRigOf(t, cfg)
		if _, state, _, _ := taskOf(t, f.push(pushURI, imgGood)); state != "Running" {
			t.Fatalf("the first update is %s, want running", state)
		}
		arming(t, f.wrig, cfg.Ledger, controller.Arming{Form: "bad-image", Count: 0})
		if a := f.push(pushURI, imgGood); a.Status == 202 || a.Status == 422 {
			t.Errorf("an update while one verifies answered %d, want busy", a.Status)
		}
		unapplied(t, "after a busy update", cfg.Ledger)
	})
	t.Run("a fetch that failed uses none of the count, and a fetched image meets the entry", func(t *testing.T) {
		var dials atomic.Int32
		dead := serve(t, true, plain(http.NotFound))
		dead.Close()
		cfg := fetching(t, &dials)()
		w := updateRig(t, families[0], cfg)
		arming(t, w, cfg.Ledger, controller.Arming{Form: "bad-image", Count: 0})
		wantFailed(t, "a fetch from a server gone", w.simple(simpleBody(dead.uri("fw.bin"), "HTTPS")), cfg.Ledger)
		unapplied(t, "after a failed fetch", cfg.Ledger)
		srv := serve(t, true, plain(served(imgGood)))
		w.wantRefusal("a fetched image", w.simple(simpleBody(srv.uri("fw.bin"), "HTTPS")),
			refusalOf(422, profile.Redfish, "OperationNotAllowed"))
		if r := runs(t, cfg.Ledger)[1]; r.Target != "simple-update" || r.By != controller.ByAct {
			t.Errorf("the run is %s by %q, want a SimpleUpdate refused by act", r.Target, r.By)
		}
	})
}
