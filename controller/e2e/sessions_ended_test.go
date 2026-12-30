// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

// losing is a login that its process read when it had lost its sessions lost times.
func (r *rig) losing(lost int) controller.Answer {
	r.t.Helper()
	return r.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: sessionsPath,
		Body: []byte(loginBody(admin)), Lost: lost})
}

func TestEndSessions(t *testing.T) {
	r := rigged(t, rulesA, treeWith(420), "seed-ended")
	var tokens, locations []string
	for range rulesA.Cap {
		token, location := r.login(viewer)
		tokens, locations = append(tokens, token), append(locations, location)
	}
	r.wantForm("a login to the full table", r.losing(0), rulesA.Refused)
	r.sim.EndSessions(1)
	for i, token := range tokens {
		r.wantForm("a token of an ended session", r.do("GET", systemsPath, "", bearing(token)), rulesA.Unauthorized)
		r.wantForm("an ended session", r.do("GET", locations[i], "", basicFor(admin)), rulesA.NotFound)
	}
	if members, count := r.listed(basicFor(admin)); count != 0 || len(members) != 0 || r.sim.Sessions() != 0 {
		t.Errorf("the collection lists %q of %d, the table counting %d; want none", members, count, r.sim.Sessions())
	}
	if got := r.losing(0); !got.Unanswered || r.sim.Sessions() != 0 {
		t.Errorf("a login the process before read = %d with %d sessions live, want it unanswered and none", got.Status,
			r.sim.Sessions())
	}
	for range rulesA.Cap {
		if got := r.losing(1); got.Status != 201 {
			t.Fatalf("a login after the end = %d, want the table's room given back", got.Status)
		}
	}
	r.sim.EndSessions(1)
	if got := r.sim.Sessions(); got != rulesA.Cap {
		t.Errorf("%d sessions after an end told again, want the %d made since it", got, rulesA.Cap)
	}
	r.sim.EndSessions(2)
	if got := r.sim.Sessions(); got != 0 {
		t.Errorf("%d sessions after the next end, want none", got)
	}
}

func TestEndSessionsOfNone(t *testing.T) {
	clk := clock.NewDriven(epoch)
	sim, err := controller.New(treeWith(420), direct, null.New(clk), clk)
	if err != nil {
		t.Fatal(err)
	}
	sim.EndSessions(1)
	if got := sim.Do(context.Background(), &controller.Request{Method: "GET", Path: systemsPath}); got.Status != 200 {
		t.Errorf("a read of a controller that keeps no sessions = %d after their end, want 200", got.Status)
	}
}

// A controller whose sessions survive its reset keeps them where the reset is clean, and no other does.
func TestSessionsAcrossReset(t *testing.T) {
	managed := func(kind string) func(*wrig) {
		return func(w *wrig) {
			w.wantDone("the manager reset", w.write("POST", managerResetAt, `{"ResetType":"`+kind+`"}`))
		}
	}
	held := func(by string) func(*wrig) { return func(w *wrig) { w.sim.Hold()(by) } }
	for name, c := range map[string]struct {
		do    func(*wrig)
		clean bool
	}{
		"an operator's reset":         {func(w *wrig) { w.sim.Reset() }, true},
		"a graceful manager restart":  {managed("GracefulRestart"), true},
		"a forced manager restart":    {managed("ForceRestart"), false},
		"a factory default":           {func(w *wrig) { w.sim.FactoryDefault() }, false},
		"a recovery from a load":      {func(w *wrig) { w.sim.Recover() }, false},
		"a loss of AC":                {held(controller.ByAC), false},
		"an image part replaced":      {held(controller.ByRecovery), false},
		"a hold that boots nothing":   {held(""), true},
		"a reset and then an AC loss": {func(w *wrig) { w.sim.Reset(); held(controller.ByAC)(w) }, false},
	} {
		for _, keeps := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, keeping %v", name, keeps), func(t *testing.T) {
				f := families[0]
				ws := withReset(writesWith(f.forms, nil))
				ws.Manager, ws.ResetKeepsSessions = managerAt, keeps
				w := writeRigOn(t, f, tagged(), controller.WithWrites(ws))
				token, _ := w.login(admin)
				c.do(w)
				want, live := 401, 0
				if c.clean && (keeps || name == "a hold that boots nothing") {
					want, live = 200, 1
				}
				if got := w.sim.Sessions(); got != live {
					t.Errorf("keeping %v: %d sessions live, want %d", keeps, got, live)
				}
				w.clk.Advance(bootPause)
				wantStatus(t, w.do("GET", systemsPath, "", bearing(token)), want, "keeping %v: a read after it", keeps)
			})
		}
	}
	t.Run("a controller that judges no writes ends them", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-unwritten")
		r.login(admin)
		r.sim.Reset()
		if got := r.sim.Sessions(); got != 0 {
			t.Errorf("%d sessions after the reset, want none", got)
		}
	})
	t.Run("a session kept idles out from its last use before the reset", func(t *testing.T) {
		f := families[0]
		ws := withReset(writesWith(f.forms, nil))
		ws.ResetKeepsSessions = true
		w := writeRigOn(t, f, tagged(), controller.WithWrites(ws))
		w.login(admin)
		w.sim.Reset()
		w.clk.Advance(f.rules.Timeout - 1)
		if got := w.sim.Sessions(); got != 1 {
			t.Errorf("%d sessions just short of the timeout, want the one kept", got)
		}
		w.clk.Advance(1)
		if got := w.sim.Sessions(); got != 0 {
			t.Errorf("%d sessions at the timeout, want none", got)
		}
	})
}
