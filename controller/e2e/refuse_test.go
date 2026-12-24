// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// refusalOnly is a service whose images are refused only by the refusals an operator arms: the digests are stated, and a
// form is stated for each phase a Task may end in.
func refusalOnly() controller.Update {
	u := updated()
	for _, phase := range []string{"transfer", "verify", "apply", "activate"} {
		u.Refusals["in-"+phase] = controller.UpdateRefusal{Task: &controller.TaskEnd{Phase: phase,
			Messages: []string{"Armed.1.0." + phase}}}
	}
	return u
}

func arming(t *testing.T, w *wrig, l *controller.Ledger, a controller.Arming) int {
	t.Helper()
	id, err := l.Refuse(a, w.clk.Now())
	if err != nil {
		t.Fatalf("Refuse(%+v) = %v", a, err)
	}
	return id
}

func TestArmedRefusal(t *testing.T) {
	t.Run("T-MODEL-365", func(t *testing.T) {
		eachUpdate(t, refusalOnly, func(f family, w *wrig, l *controller.Ledger) {
			id := arming(t, w, l, controller.Arming{Form: "bad-image", Count: 1})
			a := w.push(pushURI, imgGood)
			w.wantRefusal("an update an armed refusal meets", a, refusalOf(422, profile.Redfish, "OperationNotAllowed"))
			w.wantNoCommand("an update an armed refusal meets")
			wantRun(t, f.name, l, controller.Run{Target: "push", State: "refused", Phase: "verify", SHA256: hexOf(imgGood)})
			if r := runs(t, l)[0]; r.By != "act" || len(r.Sets) != 0 {
				t.Errorf("%s: the run says it was refused by %q and set %v, want by act and no version", f.name, r.By, r.Sets)
			}
			if c := l.Counts(); c.Refused != 1 {
				t.Errorf("%s: status counts %+v, want one refused", f.name, c)
			}
			if got := l.Report().Armed; len(got) != 1 || got[0].ID != id || got[0].Applied != 1 || got[0].Form != "bad-image" {
				t.Errorf("%s: the armed list is %+v, want the entry once applied", f.name, got)
			}
			if b := w.push(pushURI, imgGood); b.Status != 202 {
				t.Errorf("%s: the update after the count ran out answered %d, want 202", f.name, b.Status)
			}
			w.wantCommands("the update after the count ran out", machine.WriteSlot{Component: "gpu1", Firmware: "firmware",
				Slot: machine.Pending, Version: "v2"})
		})
		t.Run("an update the catalogue would refuse by its own form meets the armed one first", func(t *testing.T) {
			cfg := refusalOnly()
			w := updateRig(t, families[0], cfg)
			arming(t, w, cfg.Ledger, controller.Arming{Form: "in-verify"})
			if _, state, _, msgs := taskOf(t, w.push(pushURI, imgBad)); state != "Exception" ||
				!slices.Equal(msgs, []string{"Armed.1.0.verify"}) {
				t.Errorf("the Task is %s with %v, want the armed form's", state, msgs)
			}
			if r := runs(t, cfg.Ledger)[0]; r.By != "act" {
				t.Errorf("the run says it was refused by %q, want act", r.By)
			}
		})
		t.Run("a refusal the digest names, or the mismatch of one it does not, says it was the image's", func(t *testing.T) {
			for name, image := range map[string][]byte{"a refused image": imgBad, "an unnamed image": imgOther} {
				cfg := refusalOnly()
				w := updateRig(t, families[0], cfg)
				w.push(pushURI, image)
				if r := runs(t, cfg.Ledger)[0]; r.State != "refused" || r.By != "image" {
					t.Errorf("%s: the run is %s by %q, want refused by image", name, r.State, r.By)
				}
			}
		})
		t.Run("an update taken says nothing of who refused it", func(t *testing.T) {
			cfg := refusalOnly()
			w := updateRig(t, families[0], cfg)
			w.push(pushURI, imgGood)
			if r := runs(t, cfg.Ledger)[0]; r.By != "" {
				t.Errorf("the run says it was refused by %q, want none", r.By)
			}
		})
		t.Run("a form the controller does not state is not applied, and keeps its count", func(t *testing.T) {
			cfg := refusalOnly()
			w := updateRig(t, families[0], cfg)
			id := arming(t, w, cfg.Ledger, controller.Arming{Form: "stated-elsewhere"})
			if a := w.push(pushURI, imgGood); a.Status != 202 {
				t.Errorf("an update answered %d, want 202", a.Status)
			}
			if got := cfg.Ledger.Report().Armed; len(got) != 1 || got[0].ID != id || got[0].Applied != 0 {
				t.Errorf("the armed list is %+v, want the entry unapplied", got)
			}
		})
	})

	t.Run("T-MODEL-366", func(t *testing.T) {
		for _, phase := range []string{"transfer", "verify", "apply", "activate"} {
			t.Run(phase, func(t *testing.T) {
				eachUpdate(t, refusalOnly, func(f family, w *wrig, l *controller.Ledger) {
					arming(t, w, l, controller.Arming{Form: "in-" + phase})
					loc, state, status, msgs := taskOf(t, w.push(pushURI, imgGood))
					if loc != tasks+"/1" || state != "Exception" || status != "Critical" ||
						!slices.Equal(msgs, []string{"Armed.1.0." + phase}) {
						t.Errorf("%s: the Task is %q %s %s %v, want an exception with the stated message", f.name, loc, state,
							status, msgs)
					}
					w.wantNoCommand(f.name)
					wantRun(t, f.name, l, controller.Run{Target: "push", State: "refused", Phase: phase, SHA256: hexOf(imgGood),
						Task: loc})
					if got, _ := valueAt(t, w.read(loc), "/TaskState"); got != `"Exception"` {
						t.Errorf("%s: the Task reads %s at its Location, want Exception", f.name, got)
					}
				})
			})
		}
	})

	t.Run("T-MODEL-368", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			arm   controller.Arming
			image []byte
			want  bool // refused
		}{
			{"the controller named", controller.Arming{Controller: "bmc"}, imgGood, true},
			{"another controller", controller.Arming{Controller: "other"}, imgGood, false},
			{"a component the image sets", controller.Arming{Component: "gpu1"}, imgGood, true},
			{"a component of another kind the image sets", controller.Arming{Component: "board1"}, imgTwo, true},
			{"a component the image does not set", controller.Arming{Component: "board1"}, imgGood, false},
			{"a component of an image that sets nothing", controller.Arming{Component: "gpu1"}, imgOther, false},
			{"both, matching", controller.Arming{Controller: "bmc", Component: "gpu1"}, imgGood, true},
			{"both, the component not matching", controller.Arming{Controller: "bmc", Component: "board1"}, imgGood, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := updated()
				cfg.Mismatch, cfg.Refusals["bad-image"] = "", badImage
				w := updateRig(t, families[0], cfg)
				c.arm.Form = "bad-image"
				id := arming(t, w, cfg.Ledger, c.arm)
				a := w.push(pushURI, c.image)
				applied := cfg.Ledger.Report().Armed[0].Applied
				switch {
				case c.want && (a.Status != 422 || applied != 1):
					t.Errorf("the update answered %d with the entry applied %d times, want a refusal", a.Status, applied)
				case !c.want && applied != 0:
					t.Errorf("the entry applied to an update it does not match, answered %d", a.Status)
				case !c.want && a.Status != 202 && string(c.image) != string(imgOther):
					t.Errorf("an update no entry matches answered %d, want 202", a.Status)
				}
				if got := cfg.Ledger.Report().Armed[0].ID; got != id {
					t.Errorf("the entry is %d, want %d", got, id)
				}
			})
		}
		t.Run("a component filter reads the slots this controller flashes, not every key the image sets", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			arming(t, w, cfg.Ledger, controller.Arming{Form: "bad-image", Component: "nic1"})
			if _, err := cfg.Ledger.Expect(controller.Expectation{SHA256: hexOf(imgGood),
				Sets: map[string]string{"gpu.firmware": "v9", "nic.firmware": "n1"}}); err != nil {
				t.Fatal(err)
			}
			if a := w.push(pushURI, imgGood); a.Status != 202 {
				t.Errorf("an update answered %d, want 202: no slot of this controller is the nic's", a.Status)
			}
		})
	})

	t.Run("entries meet an update in the order they were armed", func(t *testing.T) {
		cfg := refusalOnly()
		w := updateRig(t, families[0], cfg)
		first := arming(t, w, cfg.Ledger, controller.Arming{Form: "bad-image", Count: 1})
		second := arming(t, w, cfg.Ledger, controller.Arming{Form: "in-verify", Count: 1})
		w.wantRefusal("the first update", w.push(pushURI, imgGood), refusalOf(422, profile.Redfish, "OperationNotAllowed"))
		if _, state, _, msgs := taskOf(t, w.push(pushURI, imgGood)); state != "Exception" ||
			!slices.Equal(msgs, []string{"Armed.1.0.verify"}) {
			t.Errorf("the second update's Task is %s with %v, want the second entry's", state, msgs)
		}
		for _, a := range cfg.Ledger.Report().Armed {
			if (a.ID == first || a.ID == second) && a.Applied != 1 {
				t.Errorf("entry %d applied %d times, want once", a.ID, a.Applied)
			}
		}
	})
	t.Run("an armed refusal meets a multipart push as it does a bare one", func(t *testing.T) {
		cfg := refusalOnly()
		w := updateRig(t, families[0], cfg)
		arming(t, w, cfg.Ledger, controller.Arming{Form: "bad-image", Component: "gpu1"})
		body, ct := mpart(filePart(imgGood))
		w.wantRefusal("a multipart push", w.push(multiURI, body, ct), refusalOf(422, profile.Redfish, "OperationNotAllowed"))
		w.wantNoCommand("a refused multipart push")
		if r := runs(t, cfg.Ledger)[0]; r.Target != "multipart" || r.By != controller.ByAct {
			t.Errorf("the run is %s by %q, want a multipart one refused by act", r.Target, r.By)
		}
	})
	t.Run("a window is judged when the image has been read, not when its request began", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			window controller.Arming
			want   int
		}{
			{"a window that opens while the image is read", controller.Arming{After: time.Minute}, 422},
			{"a window that shuts while the image is read", controller.Arming{For: time.Minute}, 202},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := refusalOnly()
				w := updateRig(t, families[0], cfg)
				c.window.Form = "bad-image"
				arming(t, w, cfg.Ledger, c.window)
				slow := io.MultiReader(bytes.NewReader(imgGood[:1]), readThen(func() { w.after(time.Minute) }),
					bytes.NewReader(imgGood[1:]))
				if a := w.stream(pushURI, slow, int64(len(imgGood))); a.Status != c.want {
					t.Errorf("the update answered %d, want %d", a.Status, c.want)
				}
			})
		}
	})

	t.Run("the table the node holds", func(t *testing.T) {
		l := controller.NewLedger()
		now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, bad := range []controller.Arming{{}, {Form: "x", Count: -1}, {Form: "x", After: -1},
			{Form: "x", For: -time.Second}, {Form: "bad name"}, {Form: "x", Controller: string(make([]byte, 300))}} {
			if _, err := l.Refuse(bad, now); err == nil {
				t.Errorf("Refuse(%+v) took an entry it cannot hold", bad)
			}
		}
		var ids []int
		for range 64 {
			id, err := l.Refuse(controller.Arming{Form: "x", Count: 1}, now)
			if err != nil {
				t.Fatalf("an entry within the bound: %v", err)
			}
			ids = append(ids, id)
		}
		if _, err := l.Refuse(controller.Arming{Form: "x"}, now); err == nil {
			t.Error("a 65th entry was taken")
		}
		if err := l.ClearRefuse(ids[3]); err != nil || l.ClearRefuse(ids[3]) == nil {
			t.Errorf("clearing an entry twice: want it cleared once, then refused")
		}
		if got := len(l.Report().Armed); got != 63 {
			t.Errorf("the ledger holds %d entries, want 63", got)
		}
		l.ClearRefuses()
		if got := l.Report().Armed; got == nil || len(got) != 0 {
			t.Errorf("after the clear the armed list is %#v, want an empty list", got)
		}
		if id, err := l.Refuse(controller.Arming{Form: "x"}, now); err != nil || slices.Contains(ids, id) {
			t.Errorf("an entry after the clear got id %d (%v), want one never given", id, err)
		}
	})
}

// FuzzRefuse holds that the ledger takes an armed refusal only if it is well formed, and then lists it as it was armed.
func FuzzRefuse(f *testing.F) {
	f.Add("bad-image", "bmc", "gpu1", 1, int64(0), int64(0))
	f.Add("x", "", "", 0, int64(time.Minute), int64(time.Hour))
	f.Add("bad name", "", "", 0, int64(0), int64(0))
	f.Add("x", "", "", -1, int64(0), int64(0))
	f.Add("x", "", "", 0, int64(-1), int64(0))
	f.Add("", "", "", 0, int64(0), int64(-1))
	f.Add("x", string(make([]byte, 129)), "", 0, int64(0), int64(0))
	f.Fuzz(func(t *testing.T, form, ctl, component string, count int, after, span int64) {
		l := controller.NewLedger()
		now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		a := controller.Arming{Form: form, Controller: ctl, Component: component, Count: count, After: time.Duration(after),
			For: time.Duration(span)}
		id, err := l.Refuse(a, now)
		got := l.Report().Armed
		if err != nil {
			if len(got) != 0 {
				t.Fatalf("Refuse(%+v) = %v and left %+v armed", a, err, got)
			}
			return
		}
		if len(got) != 1 || got[0].ID != id || got[0].Form != form || got[0].Controller != ctl || got[0].Component != component ||
			count < 0 || after < 0 || span < 0 {
			t.Fatalf("Refuse(%+v) = %d and listed %+v", a, id, got)
		}
		if err := l.ClearRefuse(id); err != nil || len(l.Report().Armed) != 0 {
			t.Fatalf("clearing %d: %v", id, err)
		}
	})
}

// readThen is a reader that does f on its first read and then reads as empty.
type readThen func()

func (f readThen) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}
