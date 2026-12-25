// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/node/nodetest"
)

// A client's update has the BMC restart by itself, with no reset of anyone's: it answers nothing for as long as it boots, and
// comes back at the level of its new image, with the BIOS image active too by the reset it made of the computer.
func TestUpdateRestartsBMC(t *testing.T) {
	watchMoves(t)
	w, s, release := watched(t, "", "itself")
	defer release()
	defer s.LetAll()
	r := modelServed(t, levelRig(t, "uplevels", bootStated,
		machines.Replace("platforms/uplevels/controllers/bmc/L1.yaml", "    mismatch: unknown-image\n",
			"    mismatch: unknown-image\n    phases:\n      verify: {for: 10s}\n      apply: {for: 90s}\n"+
				"      activate: {resets: [host-reset, controller-reset]}\n")))
	if got := r.version(t); got != imageL1 {
		t.Fatalf("the BMC starts at %s, want L1", got)
	}
	pushed := pushImage(t, r, imageGood)
	if loc, _ := wire.Get(pushed.Headers, "Location"); pushed.Status != 202 || loc == "" {
		t.Fatalf("push = %d at %q, want 202 and a Task", pushed.Status, loc)
	}
	r.clk.Advance(verifyTime)
	runOf(t, r, update.RunRunning, update.PhaseApply)
	if got := r.version(t); got != imageL1 {
		t.Errorf("as it applies the BMC shows %s, want L1", got)
	}
	r.clk.Advance(applyTime)
	nodetest.Within(t, s.At["itself"])
	s.LetAll()
	runOf(t, r, update.RunCompleted, update.PhaseDone)
	for r.n.Bundle() != "b2" {
		nodetest.Within(t, w.decided)
	}
	r.wantDropped(t, "GET", activeAt)
	r.clk.Advance(bmcBoot)
	if got := r.version(t); got != imageL2 {
		t.Errorf("once back the BMC shows %s, want L2", got)
	}
	if got := activeOf(r.n, "bios", "fw"); got != "3.1" {
		t.Errorf("the BIOS runs %s, want the image's 3.1", got)
	}
}
