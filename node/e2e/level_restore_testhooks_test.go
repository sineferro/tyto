// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
)

func TestRestoreAcrossBundles(t *testing.T) {
	t.Parallel()
	image := func(t *testing.T, r *replay, version string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, version))
	}
	// startedDark is the pair machine at the bundle that has its far controller dark, which this node never served.
	startedDark := func(t *testing.T) *replay {
		t.Helper()
		cfg := modelledCfg(t, machines.Named(t, "pair"), "b2", "dark-far")
		cfg.Level = levelRig(t, "pair").Level
		return modelServed(t, cfg)
	}
	t.Run("a snapshot taken before the firmware changed puts back all that it holds, at its own bundle", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "uplevels"))
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1m"}`)
		snap := snapshotOf(t, r.n)
		image(t, r, "IMG-BETA-STD-L1.bin")
		if at := r.n.Bundle(); at != "b3" {
			t.Fatalf("the node is at %s after its firmware changed, want b3", at)
		}
		moved := snapshotOf(t, r.n)
		broken := withHeld(t, snap, "bmc", `{"store":[{"path":"/redfish/v1/NoSuchThing","pointer":"/A","value":1}],`+
			`"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore/check", snap)
		adminWant(t, r.n, 400, "POST", "/admin/v1/restore/check", broken, "not-snapshot")
		adminWant(t, r.n, 400, "POST", "/admin/v1/restore", broken, "not-snapshot")
		if at, got := r.n.Bundle(), snapshotOf(t, r.n); at != "b3" || got != moved {
			t.Errorf("two checks and a refused restore left the node at %s with\n%s\nwant b3 and\n%s", at, got, moved)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		if at := r.n.Bundle(); at != "b1" {
			t.Errorf("the node is at %s after the restore, want b1", at)
		}
		if got := snapshotOf(t, r.n); got != snap {
			t.Errorf("after the restore the node holds\n%s\nwant what was saved\n%s", got, snap)
		}
	})
	t.Run("a check ends no session and clears no pin, of a snapshot of the node's bundle or of another", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "uplevels"))
		other := snapshotOf(t, r.n)
		image(t, r, "IMG-BETA-STD-L1.bin")
		own, token := snapshotOf(t, r.n), tokenOf(t, r)
		adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
			`{"controller":"bmc","path":"/redfish/v1","pointer":"/Name","value":"P"}`)
		held := func() string {
			return fmt.Sprintf("session %d, root %s", readWith(t, r, "/redfish/v1/SessionService/Sessions", token),
				r.Fetch(t, "GET", "/redfish/v1").Body)
		}
		was := held()
		for bundle, snap := range map[string]string{"b1": other, "b3": own} {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore/check", snap)
			if now := held(); now != was {
				t.Errorf("a check of a snapshot of %s left the node with\n%s\nwant\n%s", bundle, now, was)
			}
		}
		if !strings.Contains(was, `"P"`) || !strings.HasPrefix(was, "session 200") {
			t.Fatalf("before the checks the node had %s, want a session and the pinned name", was)
		}
	})
	t.Run("a stored value where the level takes no write is refused by the restore and by the check", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "uplevels"))
		snap := snapshotOf(t, r.n)
		stored := withHeld(t, snap, "bmc", `{"store":[{"path":"/redfish/v1","pointer":"/Name","value":"S"}],`+
			`"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}`)
		for _, call := range []string{"restore/check", "restore"} {
			adminWant(t, r.n, 400, "POST", "/admin/v1/"+call, stored, "not-snapshot")
		}
		if got := snapshotOf(t, r.n); got != snap {
			t.Errorf("after both refusals the node holds\n%s\nwant\n%s", got, snap)
		}
	})
	t.Run("a controller that the snapshot's node had not held aside yet is let go of", func(t *testing.T) {
		r := startedDark(t)
		snap := snapshotOf(t, r.n)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got := darkOf(t, r.n); len(got) != 1 {
			t.Fatalf("status shows %v dark, want the far controller", got)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		if got := darkOf(t, r.n); len(got) != 0 {
			t.Errorf("after the restore status shows %v dark, want none", got)
		}
	})
	t.Run("a node that never served a controller takes a snapshot that holds it aside", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "pair"))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		snap := snapshotOf(t, r.n)
		fresh := startedDark(t)
		adminWant(t, fresh.n, 204, "POST", "/admin/v1/restore", snap)
		if got, want := heldOf(t, snapshotOf(t, fresh.n))["far"], heldOf(t, snap)["far"]; got != want {
			t.Errorf("the far controller is held as %s, want %s", got, want)
		}
	})
}

// A check composes the level that the snapshot is of, and leaves nothing of it running. No other test runs meanwhile, whose
// goroutines would be counted.
func TestRestoreCheckLeavesNothing(t *testing.T) {
	r := modelServed(t, levelRig(t, "uplevels"))
	snap := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
		`{"component":"bmc","firmware":"image","slot":"active","version":"IMG-BETA-STD-L1.bin"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore/check", snap)
	timers, running := r.clk.Waiters(), runtime.NumGoroutine()
	for range 20 {
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore/check", snap)
	}
	if n := r.clk.Waiters(); n != timers {
		t.Errorf("20 checks took the timers of the node's clock from %d to %d", timers, n)
	}
	for late := time.Now().Add(failsafe); runtime.NumGoroutine() > running+5; runtime.Gosched() {
		if time.Now().After(late) {
			t.Fatalf("20 checks took the goroutines from %d to %d", running, runtime.NumGoroutine())
		}
	}
}
