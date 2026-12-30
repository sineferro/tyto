// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/null"
)

// A controller keeps its sessions on the clock it was given, whatever clock its machine runs on.
func TestControllerClock(t *testing.T) {
	const idle = 420 * time.Second // what treeWith(420) captures, and what the profile's timeout is set to
	rules := rulesA
	rules.Timeout = idle
	clocks := func(t *testing.T) (*rig, *clock.Driven, string) {
		t.Helper()
		machineClk, ctlClk := clock.NewDriven(epoch), clock.NewDriven(epoch)
		sim, err := controller.New(treeWith(420), direct, machinetest.New(machineClk, nil), ctlClk,
			controller.WithSessions(sessionsFrom([]byte("seed-clock"), []controller.Account{admin}, rules)))
		if err != nil {
			t.Fatal(err)
		}
		r := &rig{t: t, sim: sim, clk: ctlClk}
		tok, _ := r.login(admin)
		return r, machineClk, tok
	}
	t.Run("a session idles out when the controller's clock has moved on, and not before", func(t *testing.T) {
		r, _, tok := clocks(t)
		r.clk.Advance(idle - time.Second)
		r.wantReads("the session a second short of its timeout", tok)
		r.clk.Advance(idle)
		r.wantForm("the session past its timeout", r.do("GET", systemsPath, "", bearing(tok)), rules.Unauthorized)
	})
	t.Run("the machine's clock moving on ends no session", func(t *testing.T) {
		r, machineClk, tok := clocks(t)
		machineClk.Advance(2 * idle)
		r.wantReads("the session after the machine's clock moved", tok)
	})
	t.Run("a controller built with no clock is refused, and with one is not", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		if _, err := controller.New(treeWith(420), direct, null.New(clk), clk); err != nil {
			t.Errorf("New with a clock = %v", err)
		}
		if s, err := controller.New(treeWith(420), direct, null.New(clk), nil); err == nil || s != nil {
			t.Errorf("New with no clock = %v; want a refusal", err)
		}
	})
}
