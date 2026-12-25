// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// judged is what a steps judge was asked: the slots each update it judged would write.
type judged struct {
	mu    sync.Mutex
	asked [][]machine.WriteSlot
}

func (j *judged) times() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.asked)
}

// steppedBy is the update service whose firmware steps let an update through when allow says so, and the record of what it
// was asked. Its blocked form answers 405, which no other refusal of the rig does.
func steppedBy(allow bool) (update.Config, *judged) {
	u, j := updated(), &judged{}
	u.Refusals["blocked"] = update.Refusal{Now: &profile.Refusal{Status: 405, Form: profile.Redfish,
		Message: "ActionNotSupported"}}
	u.Blocked = "blocked"
	u.Follows = func(_ machine.Instant, writes []machine.WriteSlot) bool {
		j.mu.Lock()
		defer j.mu.Unlock()
		j.asked = append(j.asked, slices.Clone(writes))
		return allow
	}
	return u, j
}

var (
	blocked = refusalOf(405, profile.Redfish, "ActionNotSupported")
	armed   = refusalOf(422, profile.Redfish, "OperationNotAllowed")
)

var gpuV2 = machine.WriteSlot{Component: "gpu1", Firmware: "firmware", Slot: statekey.Pending, Version: "v2"}

func TestFirmwareSteps(t *testing.T) {
	t.Run("T-MODEL-449", func(t *testing.T) {
		for _, f := range families {
			t.Run(f.name+": an update the steps refuse is answered in the stated form, and writes no slot", func(t *testing.T) {
				cfg, j := steppedBy(false)
				w := updateRig(t, f, cfg)
				a := w.push(pushURI, imgGood)
				w.wantRefusal("an update the steps refuse", a, blocked)
				w.wantNoCommand("an update the steps refuse")
				want := update.Run{Target: "push", State: "refused", Phase: "verify", SHA256: hexOf(imgGood)}
				wantRun(t, f.name, cfg.Ledger, want)
				if r := runs(t, cfg.Ledger)[0]; r.By != "steps" || len(r.Sets) != 0 {
					t.Errorf("the run says it was refused by %q and set %v, want by steps and no version", r.By, r.Sets)
				}
				if c := cfg.Ledger.Counts(); c.Refused != 1 {
					t.Errorf("status counts %+v, want one refused", c)
				}
				if j.times() != 1 || !slices.Equal(j.asked[0], []machine.WriteSlot{gpuV2}) {
					t.Errorf("the steps were asked %v, want once, of the slot the image writes", j.asked)
				}
			})
			t.Run(f.name+": an update the steps allow is taken", func(t *testing.T) {
				cfg, _ := steppedBy(true)
				w := updateRig(t, f, cfg)
				if a := w.push(pushURI, imgGood); a.Status != 202 {
					t.Errorf("an update the steps allow answered %d, want 202", a.Status)
				}
				w.wantCommands("an update the steps allow", gpuV2)
				if r := runs(t, cfg.Ledger)[0]; r.By != "" || r.State != "completed" {
					t.Errorf("the run is %s by %q, want completed and by none", r.State, r.By)
				}
			})
		}
		t.Run("a Task refusal ends at once with its messages where the update runs in no phases", func(t *testing.T) {
			cfg, _ := steppedBy(false)
			end := update.TaskEnd{Phase: "verify", Messages: []string{"Steps.1.0.No"}}
			cfg.Refusals["blocked"] = update.Refusal{Task: &end}
			w := updateRig(t, families[0], cfg)
			if _, state, _, msgs := taskOf(t, w.push(pushURI, imgGood)); state != "Exception" ||
				!slices.Equal(msgs, end.Messages) {
				t.Errorf("the Task is %s with %v, want an exception with the form's messages", state, msgs)
			}
			w.wantNoCommand("a Task refusal by the steps")
			if r := runs(t, cfg.Ledger)[0]; r.By != "steps" || r.State != "refused" || r.Phase != "verify" {
				t.Errorf("the run is %s in %s by %q, want refused in verify by steps", r.State, r.Phase, r.By)
			}
		})
		t.Run("the same update is taken where the service has no steps", func(t *testing.T) {
			cfg, _ := steppedBy(false)
			cfg.Follows = nil
			w := updateRig(t, families[0], cfg)
			if a := w.push(pushURI, imgGood); a.Status != 202 {
				t.Errorf("an update with no steps to judge it answered %d, want 202", a.Status)
			}
		})
	})

	t.Run("T-MODEL-454", func(t *testing.T) {
		t.Run("an armed refusal answers before the steps, and its count falls", func(t *testing.T) {
			cfg, j := steppedBy(false)
			w := updateRig(t, families[0], cfg)
			arming(t, w, cfg.Ledger, update.Arming{Form: "bad-image", Count: 1})
			a := w.push(pushURI, imgGood)
			w.wantRefusal("the update the armed refusal meets", a, armed)
			if r := runs(t, cfg.Ledger)[0]; r.By != "act" || j.times() != 0 {
				t.Errorf("the run is by %q with the steps asked %d times, want by act and never asked", r.By, j.times())
			}
			if got := cfg.Ledger.Report().Armed; len(got) != 1 || got[0].Applied != 1 {
				t.Errorf("the armed list is %+v, want the entry applied once", got)
			}
			b := w.push(pushURI, imgGood)
			w.wantRefusal("the update after the count ran out", b, blocked)
			if r := runs(t, cfg.Ledger); len(r) != 2 || r[1].By != "steps" || j.times() != 1 {
				t.Errorf("the runs are %+v with the steps asked %d times, want the second by steps, asked once", r, j.times())
			}
		})
		t.Run("a refusal the catalogue names answers before the steps", func(t *testing.T) {
			cfg, j := steppedBy(false)
			w := updateRig(t, families[0], cfg)
			a := w.push(pushURI, imgBad)
			w.wantRefusal("an image the catalogue refuses", a, armed)
			if r := runs(t, cfg.Ledger)[0]; r.By != "image" || j.times() != 0 {
				t.Errorf("the run is by %q with the steps asked %d times, want by image and never asked", r.By, j.times())
			}
		})
		t.Run("the mismatch of an image no digest names answers before the steps", func(t *testing.T) {
			cfg, j := steppedBy(false)
			w := updateRig(t, families[0], cfg)
			a := w.push(pushURI, imgOther)
			w.wantRefusal("an image no digest names", a, w.f.forms.Unsupported)
			if r := runs(t, cfg.Ledger)[0]; r.By != "image" || j.times() != 0 {
				t.Errorf("the run is by %q with the steps asked %d times, want by image and never asked", r.By, j.times())
			}
		})
		t.Run("an image that sets no version is not judged", func(t *testing.T) {
			cfg, j := steppedBy(false)
			cfg.Catalogue = nil
			w := updateRig(t, families[0], cfg)
			if a := w.push(pushURI, imgOther); a.Status != 202 {
				t.Errorf("an image no digest names, where none is stated, answered %d, want 202", a.Status)
			}
			if r := runs(t, cfg.Ledger)[0]; !r.Unmapped || r.By != "" || j.times() != 0 {
				t.Errorf("the run is %+v with the steps asked %d times, want it unmapped, by none and never asked", r, j.times())
			}
		})
	})
}
