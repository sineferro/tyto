// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// fed publishes the node's power region at state, as the machine does when its feed is lost or comes back.
func (w *wrig) fed(state string) {
	cause := machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.Feed{Feed: "feed-a", On: state != statekey.ACOff}}
	w.m.Publish(cause, machine.Change{Key: statekey.UnitPower, Value: ok(state)})
}

func TestUnpowered(t *testing.T) {
	for _, f := range families {
		t.Run("with no AC the controller answers nothing, a write and a login included, and with AC it answers "+f.name,
			func(t *testing.T) {
				w := writeRigOn(t, f, tagged(), managing(t, managerAt))
				token, _ := w.login(admin)
				w.fed(statekey.ACOff)
				if !w.sim.Down() {
					t.Error("Down is false with no AC")
				}
				w.wantDown("a read", w.do("GET", sys1, "", basicFor(admin)))
				w.wantDown("a read in a session", w.do("GET", sys1, "", bearing(token)))
				w.wantDown("a write", w.write("PATCH", sys1, `{"AssetTag":"dark"}`))
				w.wantDown("a reset of the manager", w.write("POST", managerResetAt, `{"ResetType":"ForceRestart"}`))
				w.wantDown("a login", w.do("POST", sessionsPath, loginBody(admin)))
				w.wantNoCommand("after the requests with no AC")
				w.wantStore("after the write with no AC")
				w.wantUnmodelled("after the requests with no AC")
				w.fed(statekey.Standby)
				if w.sim.Down() {
					t.Error("Down is true with AC back")
				}
				w.wantReads("with AC back", token)
				if got := w.write("PATCH", sys1, `{"AssetTag":"lit"}`); got.Status != f.forms.Done.V.Status {
					t.Errorf("a write with AC back = %d %s, want applied", got.Status, got.Body)
				}
			})
	}
}

func TestReportsUnpowered(t *testing.T) {
	t.Run("an entry takes no refresh due while the machine has no AC, and takes the first due once it is back",
		func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			f.tick(1)
			f.clk.Advance(tickAt(3).Sub(f.clk.Now()))
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
				machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
			for n := 4; n <= 12; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(1)) || v != f.seen[1][temp] {
				t.Errorf("with no AC since tick 3 the entry holds %+v at %v, want the refresh of tick 1", v, at)
			}
			f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator},
				Act: machine.Feed{Feed: "feed-a", On: true}}, machine.Change{Key: statekey.UnitPower,
				Value: ok(statekey.Standby)})
			if v, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(1)) || v != f.seen[1][temp] {
				t.Errorf("as AC comes back the entry holds %+v at %v, want the refresh of tick 1", v, at)
			}
			f.tick(16)
			if v, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(16)) || v != f.seen[16][temp] {
				t.Errorf("with AC back the entry holds %+v at %v, want the refresh of tick 16", v, at)
			}
		})
	t.Run("entries made while the machine has no AC take no refresh until it is back", func(t *testing.T) {
		f := newFeed()
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
			machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
		r := f.reports(t)
		_, made, _ := r.Read("rpt.temp")
		for n := 1; n <= 12; n++ {
			f.tick(n)
		}
		if _, at, _ := r.Read("rpt.temp"); !at.Equal(made) {
			t.Errorf("with no AC the entry refreshed at %v, want it held at %v", at, made)
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: machine.Feed{Feed: "feed-a", On: true}}, machine.Change{Key: statekey.UnitPower, Value: ok(statekey.Standby)})
		f.tick(16)
		if v, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(16)) || v != f.seen[16][temp] {
			t.Errorf("with AC back the entry holds %+v at %v, want the refresh of tick 16", v, at)
		}
	})
	t.Run("AC that came back in history the machine dropped is a start all the same", func(t *testing.T) {
		f := newFeed()
		r := f.reports(t)
		f.tick(1)
		f.clk.Advance(tickAt(3).Sub(f.clk.Now()))
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
			machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
		r.Read("rpt.temp")
		for n := 4; n <= 12; n++ {
			f.tick(n)
		}
		f.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: machine.Feed{Feed: "feed-a", On: true}}, machine.Change{Key: statekey.UnitPower, Value: ok(statekey.Standby)})
		f.m.Forget(f.m.View().Seq())
		if v, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(1)) || v != f.seen[1][temp] {
			t.Errorf("as AC comes back the entry holds %+v at %v, want the refresh of tick 1", v, at)
		}
	})
}

func TestDelayedReadUnpowered(t *testing.T) {
	t.Run("a query that waited out a level's delay into an AC loss is answered as dark", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, nil)
		const query = "$select=Id"
		r := reader{bodies: map[string]string{slotted: slottedBody},
			asked: map[string]string{slotted + "?" + query: `{"Id":"1"}`}}
		rd := controller.Reads{From: r, Queries: profile.Queries{
			All:      profile.Value[profile.Refusal]{V: profile.Refusal{Status: 301, Form: profile.Empty, Location: "https://"}},
			AllAfter: profile.Value[time.Duration]{V: failsafe}}}
		sim, err := controller.New(held{answers: map[string]controller.Resource{slotted: {Status: 200,
			Body: []byte(slottedBody)}}}, wrapped, m, clk, controller.WithQueries(rd))
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan controller.Answer, 1)
		go func() {
			got <- sim.Do(context.Background(), &controller.Request{Method: "GET", Path: slotted, RawQuery: query})
		}()
		testkit.Must(t, clk.BlockUntil(1, failsafe))
		clk.Advance(failsafe)
		if a := <-got; a.Unanswered || a.Status != 200 {
			t.Fatalf("a delayed query with AC = %d unanswered %v, want the captured answer", a.Status, a.Unanswered)
		}
		go func() {
			got <- sim.Do(context.Background(), &controller.Request{Method: "GET", Path: slotted, RawQuery: query})
		}()
		testkit.Must(t, clk.BlockUntil(1, failsafe))
		m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
			machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
		clk.Advance(failsafe)
		if a := <-got; !a.Unanswered {
			t.Errorf("a delayed query that waited into an AC loss = %d, want no answer", a.Status)
		}
	})
	t.Run("a query that waited for a token into an AC loss is answered as dark", func(t *testing.T) {
		r := slotRigged(t, 1, 1<<20)
		held := r.get("$select=Name")
		got := make(chan controller.Answer, 1)
		go func() { got <- r.get("$select=Status") }()
		testkit.Must(t, r.wall.BlockUntil(1, failsafe))
		r.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Feed{Feed: "feed-a"}},
			machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
		held.Done()
		if a := <-got; !a.Unanswered {
			t.Errorf("a query that waited for its token into an AC loss = %d, want no answer", a.Status)
		}
	})
}
