// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/update"
)

var completesApplied = machines.Replace(phasedSet, "    task: {", "    task: {completes: applied, ")

// A client that waits for the Task before it resets anything sees it completed with the image applied, where the set says
// that it is, and the reset after that activates the image.
func TestTaskCompletedAtApplyNode(t *testing.T) {
	r := phasedNode(t, "", "", completesApplied)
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

// The Task tells the end of the flash for its own, however far past it the clock is advanced in one act.
func TestTaskEndsWithFlash(t *testing.T) {
	r := phasedNode(t, "", "", completesApplied)
	got := pushImage(t, r, imageGood)
	loc, _ := wire.Get(got.Headers, "Location")
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
	var task struct{ StartTime, EndTime time.Time }
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", loc).Body, &task))
	if took := task.EndTime.Sub(task.StartTime); took != verifyTime+applyTime {
		t.Errorf("the Task took %v, want the %v of its verify and its apply", took, verifyTime+applyTime)
	}
}
