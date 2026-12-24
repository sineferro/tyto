// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

func TestScheduleFires(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-393", func(t *testing.T) {
		t.Run("entries fire in due order, equal ones by id, each at its due instant, under one advance", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			// Each sets the scale, so the last to fire leaves its own: 4 only for due order with ties by id (id order
			// would leave 5, and the reverse of a tie 2).
			after := map[int]string{}
			for _, e := range []struct{ after, scale string }{{"5m", "2"}, {"2m", "3"}, {"5m", "4"}, {"2m", "5"}} {
				id := scheduled(t, n, e.after, "clock-scale", `{"scale":`+e.scale+`}`)
				after[id] = e.after
			}
			var order []int
			for _, e := range scheduleOf(t, n).Entries {
				order = append(order, e.ID)
				if e.State != "pending" || e.Status != 0 || e.At != nil {
					t.Errorf("entry %d before its time is %+v, want pending with no status and no instant", e.ID, e)
				}
			}
			if fmt.Sprint(order) != "[2 4 1 3]" {
				t.Errorf("the schedule lists entries %v, want them by due, then id: [2 4 1 3]", order)
			}
			advancedBy(t, n, "10m")
			if got := scaleOf(t, n); got != 4 {
				t.Errorf("the scale after the advance is %v, want 4: the last entry due", got)
			}
			for _, e := range scheduleOf(t, n).Entries {
				d, _ := time.ParseDuration(after[e.ID])
				if e.State != "fired" || e.Status != 200 || e.At == nil || !e.At.Equal(epoch.Add(d)) ||
					!e.Due.Equal(epoch.Add(d)) {
					t.Errorf("entry %d is %+v, want fired, answered 200, at its due instant %v", e.ID, e, epoch.Add(d))
				}
			}
		})
		t.Run("an entry due when the advance ends fires in it, and one a nanosecond later waits", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			on := scheduled(t, n, "10m", "clock-scale", scaleAct(2))
			past := scheduled(t, n, "10m1ns", "clock-scale", scaleAct(3))
			advancedBy(t, n, "10m")
			if e := slotOf(t, n, on); e.State != "fired" {
				t.Errorf("the entry due at the end of the advance is %s, want fired", e.State)
			}
			if e := slotOf(t, n, past); e.State != "pending" || scaleOf(t, n) != 2 {
				t.Errorf("the entry a nanosecond past it is %s and the scale %v, want pending and 2", e.State, scaleOf(t, n))
			}
			advancedBy(t, n, "1s")
			if e := slotOf(t, n, past); e.State != "fired" || !e.At.Equal(epoch.Add(10*time.Minute+1)) {
				t.Errorf("the entry a nanosecond past is %+v, want fired at its own instant", e)
			}
		})
		t.Run("an entry is due its wait from the clock as it reads when it is added", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			advancedBy(t, n, "3m")
			id := scheduled(t, n, "2m", "clock-scale", scaleAct(2))
			if e := slotOf(t, n, id); !e.Due.Equal(epoch.Add(5 * time.Minute)) {
				t.Errorf("the entry is due %v, want %v: its wait from when it was added", e.Due, epoch.Add(5*time.Minute))
			}
		})
	})
}

func TestScheduleFailed(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-394", func(t *testing.T) {
		log := &guardedBuffer{}
		cfg := rootCfg(t, testkit.Loopback())
		cfg.Log = log
		n := serving(t, cfg)
		if _, ok := statusBlock(t, n)["scheduleFailed"]; ok {
			t.Fatal("status counts failed entries before any failed")
		}
		bad := scheduled(t, n, "1m", "protocol-faults-clear", `{"id":999}`)
		after := scheduled(t, n, "2m", "clock-scale", scaleAct(7))
		advancedBy(t, n, "5m")
		if e := slotOf(t, n, bad); e.State != "failed" || e.Status != 400 || e.Reason != "no-entry" || e.At == nil ||
			!e.At.Equal(epoch.Add(time.Minute)) {
			t.Errorf("the entry the node refused is %+v, want failed with its 400 no-entry at its due instant", e)
		}
		if e := slotOf(t, n, after); e.State != "fired" || scaleOf(t, n) != 7 {
			t.Errorf("the entry after the failed one is %s and the scale %v, want it fired and 7", e.State, scaleOf(t, n))
		}
		if got := string(statusBlock(t, n)["scheduleFailed"]); got != "1" {
			t.Errorf("status counts %q failed entries, want 1", got)
		}
		if line := log.String(); !strings.Contains(line, "schedule entry "+fmt.Sprint(bad)) ||
			!strings.Contains(line, "protocol-faults-clear") || !strings.Contains(line, "400") ||
			strings.Contains(line, "999") {
			t.Errorf("the log says %q, want a line with the entry, its act and its status, and none of its body", line)
		}
		t.Run("the failed entry is not tried again", func(t *testing.T) {
			advancedBy(t, n, "10m")
			if got := string(statusBlock(t, n)["scheduleFailed"]); got != "1" {
				t.Errorf("status counts %q failed entries after more time, want 1", got)
			}
		})
	})
}

func TestScheduleClear(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-395", func(t *testing.T) {
		t.Run("a cleared entry never fires, and the others still do", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			a := scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			b := scheduled(t, n, "2m", "clock-scale", scaleAct(3))
			c := scheduled(t, n, "3m", "clock-scale", scaleAct(4))
			adminWant(t, n, 204, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, c))
			if e := slotOf(t, n, c); e.State != "cancelled" || e.At != nil {
				t.Errorf("the cleared entry is %+v, want cancelled", e)
			}
			advancedBy(t, n, "10m")
			if scaleOf(t, n) != 3 || slotOf(t, n, a).State != "fired" || slotOf(t, n, b).State != "fired" ||
				slotOf(t, n, c).State != "cancelled" {
				t.Errorf("after the advance the scale is %v and the entries are %v, want 3, fired, fired, cancelled",
					scaleOf(t, n), scheduleOf(t, n).Entries)
			}
		})
		t.Run("all clears every pending entry and no finished one", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			done := scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			later := []int{scheduled(t, n, "5m", "clock-scale", scaleAct(3)), scheduled(t, n, "6m", "clock-scale", scaleAct(4))}
			advancedBy(t, n, "2m")
			adminWant(t, n, 204, "POST", "/admin/v1/schedule/clear", `{"all":true}`)
			if e := slotOf(t, n, done); e.State != "fired" {
				t.Errorf("an entry fired before the clear is %s, want fired", e.State)
			}
			for _, id := range later {
				if e := slotOf(t, n, id); e.State != "cancelled" {
					t.Errorf("entry %d is %s, want cancelled", id, e.State)
				}
			}
			advancedBy(t, n, "20m")
			if scaleOf(t, n) != 2 {
				t.Errorf("the scale is %v after the cleared entries' time, want 2: none fired", scaleOf(t, n))
			}
		})
		t.Run("an entry that is finished or unknown cannot be cleared", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			fired := scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			cleared := scheduled(t, n, "9m", "clock-scale", scaleAct(3))
			adminWant(t, n, 204, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, cleared))
			advancedBy(t, n, "2m")
			adminWant(t, n, 409, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, fired), "not-pending")
			adminWant(t, n, 409, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, cleared), "not-pending")
			adminWant(t, n, 400, "POST", "/admin/v1/schedule/clear", `{"id":999}`, "no-entry")
			adminWant(t, n, 204, "POST", "/admin/v1/schedule/clear", `{"all":true}`)
		})
	})
}

func TestScheduleRefused(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-398", func(t *testing.T) {
		t.Run("an entry may not be an advance of the clock, a change to the schedule, or the restore", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			inner := `{"after":"1m","act":"clock-scale","body":{"scale":2}}`
			refused := map[string]string{"clock-advance": `{"by":"1m"}`, "schedule-add": inner,
				"schedule-clear": `{"all":true}`, "restore": `{"format":1}`, "snapshot": `{}`, "no-such-act": `{}`}
			for act, body := range refused {
				scheduledAs(t, r.n, 400, "1m", act, body, "no-act")
			}
			if got := len(scheduleOf(t, r.n).Entries); got != 0 {
				t.Errorf("the schedule holds %d entries after the refusals, want none", got)
			}
		})
		t.Run("an entry whose body the act refuses is refused when it is added, not when it falls due", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			scheduledAs(t, n, 400, "1m", "clock-scale", `{"scale":-1}`, "bad-body")
			scheduledAs(t, n, 400, "1m", "clock-scale", `{"scale":2,"x":1}`, "bad-body")
			scheduledAs(t, n, 400, "1m", "clock-scale", `{}`, "bad-body")
		})
		t.Run("a node that replays holds only the acts it has", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			scheduledAs(t, n, 400, "1m", "machine-ac-loss", `{"feed":"feed-a"}`, "no-act")
			scheduledAs(t, n, 400, "1m", "level", `{"bundle":"b2"}`, "no-act")
			scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			scheduled(t, n, "1m", "protocol-faults-add", `{"kind":"reset"}`)
		})
		t.Run("an entry that sets the clock's scale fires and the entries after it still do", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			scheduled(t, n, "1m", "clock-scale", scaleAct(10))
			later := scheduled(t, n, "2m", "protocol-faults-add", `{"kind":"reset"}`)
			advancedBy(t, n, "5m")
			if e := slotOf(t, n, later); e.State != "fired" || scaleOf(t, n) != 10 {
				t.Errorf("the entry after the scale change is %s and the scale %v, want fired and 10", e.State, scaleOf(t, n))
			}
		})
	})
}

func TestScheduleSurvives(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-399", func(t *testing.T) {
		t.Run("a restore of a snapshot leaves the schedule as it is", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			snap := snapshotOf(t, r.n)
			id := scheduled(t, r.n, "5m", "clock-scale", scaleAct(6))
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			if e := slotOf(t, r.n, id); e.State != "pending" {
				t.Fatalf("the entry after a restore is %s, want pending", e.State)
			}
			advancedBy(t, r.n, "5m")
			if e := slotOf(t, r.n, id); e.State != "fired" || scaleOf(t, r.n) != 6 {
				t.Errorf("the entry after a restore is %s and the scale %v, want fired and 6", e.State, scaleOf(t, r.n))
			}
		})
		t.Run("a move to another level leaves the schedule as it is, and an entry may make the move", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			scale := scheduled(t, r.n, "5m", "clock-scale", scaleAct(6))
			move := scheduled(t, r.n, "2m", "level", `{"bundle":"b2"}`)
			bad := scheduled(t, r.n, "3m", "level", `{"bundle":"no-such-bundle"}`)
			advancedBy(t, r.n, "1m")
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L1.bin" {
				t.Fatalf("the image before the move is %s, want L1", got)
			}
			advancedBy(t, r.n, "1m")
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("the image after the scheduled move is %s, want L2", got)
			}
			if e := slotOf(t, r.n, move); e.State != "fired" || e.Status != 204 {
				t.Errorf("the entry that moved the node is %+v, want fired, answered 204", e)
			}
			if e := slotOf(t, r.n, scale); e.State != "pending" {
				t.Fatalf("the entry waiting across the move is %s, want pending", e.State)
			}
			advancedBy(t, r.n, "10m")
			if e := slotOf(t, r.n, scale); e.State != "fired" || scaleOf(t, r.n) != 6 {
				t.Errorf("the entry that waited across the move is %s and the scale %v, want fired and 6", e.State,
					scaleOf(t, r.n))
			}
			if e := slotOf(t, r.n, bad); e.State != "failed" || e.Status != 400 || e.Reason != "no-bundle" {
				t.Errorf("the move to no bundle is %+v, want failed with 400 no-bundle", e)
			}
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("after the failed move the image is %s, want the level it was at, L2", got)
			}
		})
	})
}

func TestScheduleNotSaved(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-400", func(t *testing.T) {
		m := machines.Named(t, "levels")
		r := modelServed(t, levelsRig(t))
		before := snapshotOf(t, r.n)
		id := scheduled(t, r.n, "5m", "machine-ac-loss", feedBody(t, m))
		scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
		if got := snapshotOf(t, r.n); got != before {
			t.Errorf("a schedule changed the snapshot:\n%s\nwas\n%s", got, before)
		}
		held := snapshotOf(t, r.n)
		other := modelServed(t, levelsRig(t))
		if code, body := adminSend(t, other.n, "POST", "/admin/v1/restore", held); code != 204 {
			t.Fatalf("restore = %d %s", code, body)
		}
		if got := scheduleOf(t, other.n); len(got.Entries) != 0 {
			t.Errorf("a node restored from the snapshot of one with a schedule lists %+v, want none", got.Entries)
		}
		if e := slotOf(t, r.n, id); e.State != "pending" {
			t.Errorf("the entry is %s, want pending", e.State)
		}
	})
}

const takeAct, takenAt = `{"name":"first"}`, "/admin/v1/snapshot/taken?name=first"

func TestScheduleTakesSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-465", func(t *testing.T) {
		m := machines.Named(t, "levels")
		feed := feedBody(t, m)
		t.Run("one taken in its turn at an instant is what a snapshot asked for then is", func(t *testing.T) {
			r, twin := modelServed(t, levelsRig(t)), modelServed(t, levelsRig(t))
			scheduled(t, r.n, "1m", "machine-ac-loss", feed)
			take := scheduled(t, r.n, "1m", "snapshot-take", takeAct)
			scheduled(t, r.n, "1m", "machine-ac-restore", feed)
			scheduled(t, r.n, "2m", "clock-scale", scaleAct(2))
			advancedBy(t, r.n, "90s")
			if e := slotOf(t, r.n, take); e.State != "fired" || e.Status != 204 || !e.At.Equal(epoch.Add(time.Minute)) {
				t.Errorf("the entry is %+v, want fired, answered 204, at its due instant", e)
			}
			if acOff(t, r.n) {
				t.Error("the machine has no AC, though its restore came after the snapshot at that instant")
			}
			advancedBy(t, twin.n, "1m")
			adminWant(t, twin.n, 204, "POST", "/admin/v1/machine/ac-loss", feed)
			got := adminWant(t, r.n, 200, "GET", takenAt, "")
			if want := snapshotOf(t, twin.n); got != want {
				t.Errorf("the snapshot kept is\n%s\nwant what a node with no schedule gives then,\n%s", got, want)
			}
			var of struct{ Machine struct{ Now time.Time } }
			testkit.Must(t, json.Unmarshal([]byte(got), &of))
			if !of.Machine.Now.Equal(epoch.Add(time.Minute)) {
				t.Errorf("the snapshot says that it was taken at %v, want its entry's instant", of.Machine.Now)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", got)
			if !acOff(t, r.n) {
				t.Error("the machine restored has AC, want the state of the instant")
			}
		})
		t.Run("a restore and a move to another level leave the one kept as it was", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			before := snapshotOf(t, r.n)
			adminWant(t, r.n, 204, "POST", "/admin/v1/snapshot/take", takeAct)
			advancedBy(t, r.n, "1m")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", before)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := adminWant(t, r.n, 200, "GET", takenAt, ""); got != before {
				t.Errorf("the snapshot kept is\n%s\nwant it as it was taken,\n%s", got, before)
			}
		})
	})
}

func TestScheduleAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-444", func(t *testing.T) {
		t.Run("an entry due at once has been made when its add answers", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			id := scheduled(t, n, "0s", "clock-scale", scaleAct(4))
			if e := slotOf(t, n, id); e.State != operator.StateFired || e.Status != 200 || scaleOf(t, n) != 4 {
				t.Errorf("the entry as its add answered is %+v and the scale %v, want fired, answered 200, and 4", e,
					scaleOf(t, n))
			}
		})
		t.Run("an entry with a wait has not been made when its add answers", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			id := scheduled(t, n, "1ns", "clock-scale", scaleAct(4))
			if e := slotOf(t, n, id); e.State != operator.StatePending || scaleOf(t, n) != 1 {
				t.Errorf("the entry as its add answered is %+v and the scale %v, want pending, and 1", e, scaleOf(t, n))
			}
		})
	})
}

func TestScheduleACRestore(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-397", func(t *testing.T) {
		{
			m := machines.Named(t, "levels")
			r := modelServed(t, levelsRig(t))
			feed, boot := feedBody(t, m), bootOf(t, m, answerer.BMC)
			scheduled(t, r.n, "1m", "machine-ac-loss", feed)
			restore := scheduled(t, r.n, "2m", "machine-ac-restore", feed)
			advancedBy(t, r.n, "90s")
			if !acOff(t, r.n) {
				t.Fatal("the machine has AC after its loss was due")
			}
			wantDark(t, r, m)
			// The restore falls due while the controllers are dark, as AC is off, and what it starts counts from its own
			// instant, not from the end of the advance: the controllers boot as the advance ends.
			advancedBy(t, r.n, (boot + 30*time.Second - time.Nanosecond).String())
			if e := slotOf(t, r.n, restore); e.State != "fired" || e.Status != 204 || !e.At.Equal(epoch.Add(2*time.Minute)) {
				t.Errorf("the restore is %+v, want fired, answered 204, at its due instant", e)
			}
			if acOff(t, r.n) {
				t.Error("the machine has no AC after the restore fired")
			}
			r.wantDropped(t, "GET", "/redfish/v1")
			advancedBy(t, r.n, "1ns")
			if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("a read as the boot after the restore ends = %d, want 200", got.Status)
			}
		}
	})
}

// acOff says whether the node's machine has lost AC, which takes the power of its controllers.
func acOff(t *testing.T, n served) bool {
	t.Helper()
	return machineAt(t, n, statekey.UnitPower).Text == statekey.ACOff
}
