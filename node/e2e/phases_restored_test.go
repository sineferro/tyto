// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller/update"
)

// A restore gives the snapshot: an update begun since is abandoned with its Task and never flashed, and a flash that the
// machine was at as the snapshot was taken goes on.
func TestPhasedUpdateRestored(t *testing.T) {
	t.Run("an update begun after the snapshot", func(t *testing.T) {
		r := phasedNode(t, "", "")
		snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		loc, _ := wire.Get(pushImage(t, r, imageGood).Headers, "Location")
		runOf(t, r, update.RunRunning, update.PhaseVerify)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		runOf(t, r, update.RunAbandoned, update.PhaseVerify)
		if got := r.Fetch(t, "GET", loc); got.Status != 404 {
			t.Errorf("restored, the Task = %d, want gone", got.Status)
		}
		r.clk.Advance(verifyTime)
		if v, held := r.n.Machine().View().Value(biosApplying); held {
			t.Errorf("past the verify the restored machine is flashed with %s, want nothing", v.Text)
		}
		if got := pushImage(t, r, imageGood); got.Status != 202 {
			t.Errorf("an update after the restore = %d, want the controller free", got.Status)
		}
	})
	t.Run("a flash under way at the snapshot", func(t *testing.T) {
		r := phasedNode(t, "", "")
		pushImage(t, r, imageGood)
		r.clk.Advance(verifyTime)
		runOf(t, r, update.RunRunning, update.PhaseApply)
		snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		runOf(t, r, update.RunAbandoned, update.PhaseApply)
		r.clk.Advance(applyTime)
		if _, held := r.n.Machine().View().Value(biosPending); !held {
			t.Error("the restored machine did not go on with the flash its snapshot holds")
		}
	})
}
