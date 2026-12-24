// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller/update"
)

// A client that waits for the Task before it resets anything sees it completed with the image applied, where the set says
// that it is, and the reset after that activates the image.
func TestTaskCompletedAtApplyNode(t *testing.T) {
	r := phasedNode(t, "", "", machines.Replace(phasedSet, "    phases:\n", "    task: {completes: applied}\n    phases:\n"))
	got := pushImage(t, r, imageGood)
	loc, _ := wire.Get(got.Headers, "Location")
	r.clk.Advance(verifyTime)
	runOf(t, r, update.RunRunning, update.PhaseApply)
	r.clk.Advance(applyTime)
	runOf(t, r, update.RunRunning, update.PhaseActivate)
	if state, percent, ended := taskRead(t, r, loc); state != "Completed" || percent != 100 || !ended {
		t.Errorf("once applied the Task is %s at %d, ended %v, want it completed", state, percent, ended)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
	runOf(t, r, update.RunCompleted, update.PhaseDone)
}
