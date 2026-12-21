// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/machines"
)

const (
	verifyTime = 10 * time.Second
	applyTime  = 90 * time.Second
	phasedSet  = "platforms/update/controllers/bmc/L1.yaml"
	phasedHW   = "platforms/update/hardware.yaml"
)

// phasedNode serves the update machine with its update run in phases, the firmware rules say, and more changes made.
func phasedNode(t *testing.T, bios, bmc string, more ...machines.Change) *replay {
	t.Helper()
	return firstModelled(t, phasedMachine(t, bios, bmc, more...))
}

// phasedMachine is the update machine, its roost changed so that its update runs in phases, and as more says.
func phasedMachine(t *testing.T, bios, bmc string, more ...machines.Change) *machines.M {
	t.Helper()
	for len(moves) > 0 {
		<-moves
	}
	t.Cleanup(controller.OnMove(func() {
		select {
		case moves <- struct{}{}:
		default:
		}
	}))
	dir := machines.Crafted(t,
		machines.Replace(phasedSet, "      bad-image: {now:", "      busy: {now: {status: 409, form: redfish, messageId: "+
			"ResourceInUse}}\n      bad-image: {now:"),
		// A part a flash may leave dark needs a serial bound, which a replace then changes.
		machines.Replace("machines/update.yaml", "      Name: System\n", "      Name: System\n      SerialNumber: SN-0001\n"),
		machines.Replace(phasedSet, "  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n",
			"  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n"+
				"  - {at: \"/redfish/v1/Systems/1#/SerialNumber\", source: \"q:bmc.serial\"}\n"),
		machines.Replace(phasedSet, "    mismatch: unknown-image\n",
			"    mismatch: unknown-image\n    busy: busy\n    lock: [manager-reset, writes]\n"+
				"    phases:\n      transfer: {messages: [Transfer]}\n"+
				"      verify: {for: 10s, messages: [Verify]}\n      apply: {for: 90s, messages: [Apply]}\n"+
				"      activate: {messages: [Activate]}\n"),
		machines.Replace(phasedHW, "  bios.fw: {realisedBy: host-reset}", "  bios.fw: {realisedBy: host-reset"+bios+"}"),
		machines.Replace(phasedHW, "  bmc.image: {realisedBy: controller-reset}",
			"  bmc.image: {realisedBy: controller-reset"+bmc+"}"))
	for _, c := range more {
		if err := c(dir); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := machines.Of(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == "update" {
			return m
		}
	}
	t.Fatal("no update machine")
	return nil
}

// moves is how many times the controller moved an update on, as a channel to wait on; one rig at a time holds it.
var moves = make(chan struct{}, 1024)

// runOf is the first run of the node's ledger once it is in state and phase, waiting for the controller's moves.
func runOf(t *testing.T, r *replay, state, phase string) controller.Run {
	t.Helper()
	for {
		if rs := updatesOf(t, r).Runs; len(rs) > 0 && rs[0].State == state && rs[0].Phase == phase {
			return rs[0]
		}
		select {
		case <-moves:
		case <-time.After(30 * time.Second):
			t.Fatalf("no run came to be %s in %s, the ledger holds %+v", state, phase, updatesOf(t, r).Runs)
		}
	}
}

func TestPhasedUpdateNode(t *testing.T) {
	t.Run("the phases run on the node clock", func(t *testing.T) {
		r := phasedNode(t, "", "")
		got := pushImage(t, r, imageGood)
		loc, _ := wire.Get(got.Headers, "Location")
		if got.Status != 202 || loc == "" {
			t.Fatalf("push = %d, want 202 and a Location", got.Status)
		}
		runOf(t, r, controller.RunRunning, controller.PhaseVerify)
		r.clk.Advance(verifyTime)
		runOf(t, r, controller.RunRunning, controller.PhaseApply)
		if c := updateCounts(t, r); c == nil || c.Running != 1 {
			t.Errorf("status counts %+v in the apply, want one running", c)
		}
		if again := pushImage(t, r, imageGood); again.Status == 202 {
			t.Error("an update while one applies was taken")
		}
		r.clk.Advance(applyTime)
		runOf(t, r, controller.RunRunning, controller.PhaseActivate)
		if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`); code != 204 {
			t.Fatalf("ac-cycle = %d, want 204", code)
		}
		runOf(t, r, controller.RunCompleted, controller.PhaseDone)
	})
	t.Run("a reset in the verify abandons the update", func(t *testing.T) {
		r := phasedNode(t, "", "")
		pushImage(t, r, imageGood)
		adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		runOf(t, r, controller.RunAbandoned, controller.PhaseVerify)
		r.clk.Advance(verifyTime + bootTimeOf(t))
		if rs := updatesOf(t, r).Runs; len(rs) != 1 || rs[0].State != controller.RunAbandoned {
			t.Errorf("the ledger holds %+v, want the one abandoned run", rs)
		}
	})
	t.Run("T-MODEL-360", func(t *testing.T) {
		// The verify ends at 10s and the apply at 100s; the cut is scheduled, and the clock advanced in one step or in many.
		for _, c := range []struct {
			name, cut, state, phase string
		}{
			{"a cut before the apply abandons the update", "5s", controller.RunAbandoned, controller.PhaseVerify},
			{"a cut inside the apply gives its outcome", "1m", controller.RunInterrupted, controller.PhaseApply},
			{"a cut after the apply leaves the image to its activation", "2m", controller.RunRunning,
				controller.PhaseActivate},
		} {
			for _, steps := range []int{1, 30} {
				t.Run(fmt.Sprintf("%s, the clock advanced in %d steps", c.name, steps), func(t *testing.T) {
					r := phasedNode(t, ", interrupted: recovery, recovery: BOOT-1", "")
					adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
						fmt.Sprintf(`{"after":%q,"act":"machine-ac-loss","body":{"feed":"feed-a"}}`, c.cut))
					pushImage(t, r, imageGood)
					for range steps {
						adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance",
							fmt.Sprintf(`{"by":%q}`, (5*time.Minute/time.Duration(steps)).String()))
					}
					run := runOf(t, r, c.state, c.phase)
					if c.state != controller.RunInterrupted {
						return
					}
					want := controller.RunOutcome{Component: "bios", Firmware: "fw", Result: "recovery"}
					if run.Outcome == nil || *run.Outcome != want {
						t.Errorf("the run's outcome is %+v, want the first firmware's %+v", run.Outcome, want)
					}
					if c := updateCounts(t, r); c == nil || c.Interrupted != 1 || c.Running != 0 {
						t.Errorf("status counts %+v, want one interrupted", c)
					}
				})
			}
		}
	})
	t.Run("a power-off asked for in the verify that ends inside the apply ends it, however the clock moves", func(t *testing.T) {
		// The host takes 30s to power off, from the outset; the verify ends at 10s and the apply at 100s. A second
		// computer, where pressed, changes its power at 5s, so the machine has moved on before the verify ends.
		slow := machines.Replace(phasedHW, "statechart:\n", "hosts:\n  host: {powerTime: 30s}\n  aux: {powerTime: 5s}\n"+
			"statechart:\n  bios: {parent: host, parentEvents: {power-off: propagate}}\n"+
			"  aux: {regions: [power, boot-progress]}\n")
		aux := machines.Replace(phasedHW, "  host: {}\n", "  host: {}\n  aux: {}\n")
		for _, pressed := range []bool{false, true} {
			for _, steps := range []int{1, 30} {
				t.Run(fmt.Sprintf("the other pressed: %v, in %d steps", pressed, steps), func(t *testing.T) {
					r := phasedNode(t, ", interrupted: recovery, recovery: BOOT-1", "", slow, aux)
					pushImage(t, r, imageGood)
					adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
					if pressed {
						adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"aux"}`)
					}
					for range steps {
						adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance",
							fmt.Sprintf(`{"by":%q}`, (5*time.Minute/time.Duration(steps)).String()))
					}
					run := runOf(t, r, controller.RunInterrupted, controller.PhaseApply)
					want := controller.RunOutcome{Component: "bios", Firmware: "fw", Result: "recovery"}
					if run.Outcome == nil || *run.Outcome != want {
						t.Errorf("the run's outcome is %+v, want the first firmware's %+v", run.Outcome, want)
					}
				})
			}
		}
	})
	t.Run("a lock of writes refuses a write while the update applies, answers a read, and lifts at its end", func(t *testing.T) {
		r := phasedNode(t, "", "")
		pushImage(t, r, imageGood)
		r.clk.Advance(verifyTime)
		runOf(t, r, controller.RunRunning, controller.PhaseApply)
		patch := func() int {
			return r.send(t, r.request("PATCH", "/redfish/v1/Systems/1", r.extra, `{"AssetTag":"x"}`)).Status
		}
		if got := patch(); got != 409 {
			t.Errorf("a PATCH in the apply = %d, want the busy form's 409", got)
		}
		if got := r.send(t, r.request("GET", "/redfish/v1/Systems/1", r.extra)).Status; got != 200 {
			t.Errorf("a GET in the apply = %d, want 200", got)
		}
		r.clk.Advance(2 * time.Minute)
		runOf(t, r, controller.RunRunning, controller.PhaseActivate)
		if got := patch(); got == 409 {
			t.Error("a PATCH once the apply ended was refused as busy")
		}
	})
	t.Run("the operator's reset of the BMC, which no request may refuse, ends its flash", func(t *testing.T) {
		r := phasedNode(t, ", interrupted: recovery, recovery: BOOT-1", "")
		pushImage(t, r, imageGood)
		r.clk.Advance(verifyTime)
		runOf(t, r, controller.RunRunning, controller.PhaseApply)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		run := runOf(t, r, controller.RunInterrupted, controller.PhaseApply)
		want := controller.RunOutcome{Component: "bios", Firmware: "fw", Result: "recovery"}
		if run.Outcome == nil || *run.Outcome != want {
			t.Errorf("the run's outcome is %+v, want %+v", run.Outcome, want)
		}
	})
	t.Run("a power-off or a reset of the host takes no power from the BMC, whose flash lands", func(t *testing.T) {
		for _, act := range []string{"button-hold", "ac-cycle"} {
			t.Run(act, func(t *testing.T) {
				r := phasedNode(t, "", ", interrupted: dark")
				pushImage(t, r, imageGood)
				r.clk.Advance(verifyTime)
				runOf(t, r, controller.RunRunning, controller.PhaseApply)
				code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/"+act, `{"computer":"host"}`)
				r.clk.Advance(2 * time.Minute)
				switch act {
				case "button-hold":
					if code != 204 {
						t.Fatalf("%s = %d, want 204", act, code)
					}
					runOf(t, r, controller.RunRunning, controller.PhaseActivate)
				default:
					// An AC cycle takes the power of the whole node, the BMC with it.
					runOf(t, r, controller.RunInterrupted, controller.PhaseApply)
				}
			})
		}
	})
	t.Run("a controller with its own image dark answers nothing until a replace, which a reseat is not", func(t *testing.T) {
		r := phasedNode(t, ", applyFor: 1s", ", interrupted: dark")
		pushImage(t, r, imageGood)
		r.clk.Advance(verifyTime)
		r.clk.Advance(10 * time.Second)
		answers := func() bool {
			_, _, err := r.client.Do(context.Background(), r.request("GET", "/redfish/v1", r.extra), func(_ *wire.Response,
				b io.Reader) error {
				_, err := io.Copy(io.Discard, b)
				return err
			})
			return err == nil
		}
		adminSend(t, r.n, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
		adminSend(t, r.n, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
		r.clk.Advance(time.Hour)
		if answers() {
			t.Fatal("a controller whose own image is dark answers")
		}
		adminSend(t, r.n, "POST", "/admin/v1/machine/reseat", `{"component":"bmc"}`)
		r.clk.Advance(time.Hour)
		if answers() {
			t.Error("a reseat brought a dark part back")
		}
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snapshotOf(t, r.n)); code != 204 {
			t.Fatalf("restore of the dark machine's snapshot = %d %s", code, body)
		}
		r.clk.Advance(time.Hour)
		if answers() {
			t.Error("a restore brought a dark part back")
		}
		replaced := `{"component":"bmc","serial":"SN-0002"}`
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/machine/replace", replaced); code != 204 {
			t.Fatalf("replace = %d %s, want 204", code, body)
		}
		run := runOf(t, r, controller.RunInterrupted, controller.PhaseApply)
		if want := (controller.RunOutcome{Component: "bmc", Firmware: "image", Result: "dark"}); run.Outcome == nil ||
			*run.Outcome != want {
			t.Errorf("the run's outcome is %+v, want %+v, though a replace followed the cut", run.Outcome, want)
		}
		r.clk.Advance(time.Hour)
		if !answers() {
			t.Error("a controller whose dark image was replaced answers nothing")
		}
	})
}

func bootTimeOf(t *testing.T) time.Duration { return time.Minute }
