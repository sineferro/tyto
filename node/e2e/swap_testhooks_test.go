// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/update"
)

// A BMC that is exchanged while it writes images leaves them cut, and the new one knows no task of it. The run tells what the
// BIOS, which stays, was left as.
func TestBMCExchangedWhileFlashing(t *testing.T) {
	for _, act := range []string{"replace", "remove"} {
		t.Run(act, func(t *testing.T) {
			r := phasedNode(t, "", ", applyFor: 1m, interrupted: dark")
			pushed := pushImage(t, r, imageGood)
			task, _ := wire.Get(pushed.Headers, "Location")
			if pushed.Status != 202 || task == "" {
				t.Fatalf("the push = %d at %q, want a task", pushed.Status, task)
			}
			r.clk.Advance(verifyTime)
			runOf(t, r, update.RunRunning, update.PhaseApply)
			r.clk.Advance(10 * time.Second)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/"+act, `{"component":"bmc"}`)
			run := runOf(t, r, update.RunInterrupted, update.PhaseApply)
			if want := (update.Outcome{Component: "bios", Firmware: "fw", Result: "fallback"}); run.Outcome == nil ||
				*run.Outcome != want {
				t.Errorf("the run's outcome is %+v, want %+v", run.Outcome, want)
			}
			if act == "remove" {
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"bmc"}`)
			}
			r.clk.Advance(time.Hour)
			if got := r.StatusOf("GET", "/redfish/v1"); got != 200 {
				t.Errorf("the new one answers %d", got)
			}
			if got := r.StatusOf("GET", task); got != 404 {
				t.Errorf("the old one's task reads %d on the new one, want 404", got)
			}
		})
	}
}

// What a BMC put off, and what an operator had it put off next, go with it: neither comes with the computer's next power cycle.
func TestBMCReplacedBelieves(t *testing.T) {
	t.Parallel()
	m := machines.CraftedNamed(t, "desync", machines.Replace("platforms/desync/hardware.yaml", "power:\n",
		"components:\n  bmc: {kind: bmc}\npower:\n"))
	r := firstModelled(t, m)
	held, other := swapped(t, r, m)
	for range 2 {
		if code := armDesync(t, r, "boot-order"); code != 200 {
			t.Fatalf("arm = %d", code)
		}
	}
	reordered(t, r, m, other)
	if got := desyncOf(t, r.n)[0]; len(got.Armed) != 2 || len(got.Deferred) != 1 {
		t.Fatalf("before it is replaced it has %+v, want two armed and one deferred", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"bmc"}`)
	r.clk.Advance(time.Hour)
	if got := desyncOf(t, r.n)[0]; len(got.Armed) != 0 || len(got.Deferred) != 0 {
		t.Errorf("the new one has %+v", got)
	}
	powerCycled(t, r, m)
	if got := orderOf(t, r, m); got != held {
		t.Errorf("the old one's write came to be %s, want the order held, %s", got, held)
	}
	reordered(t, r, m, other)
	if got := orderOf(t, r, m); got != other {
		t.Errorf("the new one shows the order %s, want the one written, %s", got, other)
	}
}

// What the load on a controller left goes with it, whatever acts the ladder says end it.
func TestControllerReplacedUnderLoad(t *testing.T) {
	t.Parallel()
	const ladder = "{refusing: {when: {requests: 2, within: 1h}}, clears: [manager-reset]}"
	for id, c := range map[string]struct{ part, path string }{
		"bmc":       {"bmc", root},
		"satellite": {"relayctl", "/redfish/v1/Systems/Board_0/Processors/Accel_1"},
	} {
		t.Run(id, func(t *testing.T) {
			_, cfg := laddered(t, map[string]string{id: ladder})
			r := modelServed(t, cfg)
			for range 3 {
				r.Fetch(t, "GET", c.path)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"`+c.part+`"}`)
			r.clk.Advance(time.Minute)
			wantLoad(t, r, id, "refusing", "put in again")
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"`+c.part+`"}`)
			if id == "bmc" {
				adminWant(t, r.n, 409, "POST", "/admin/v1/surface/set",
					`{"controller":"bmc","surface":"redfish","state":"crashed"}`, "absent")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"`+c.part+`"}`)
			r.clk.Advance(time.Minute)
			wantLoad(t, r, id, "up", "replaced")
			answeredAtOnce(t, r, c.path, 200)
		})
	}
}
