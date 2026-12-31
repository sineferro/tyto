// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

// fixed is an instant of fixed values.
type fixed map[statekey.Key]machine.Value

func (fixed) Now() time.Time           { return time.Time{} }
func (fixed) Seq() uint64              { return 7 }
func (fixed) Alarms() []machine.Alarm  { return nil }
func (fixed) Standing() []statekey.Key { return nil }
func (h fixed) Value(k statekey.Key) (machine.Value, bool) {
	v, ok := h[k]
	return v, ok
}

func TestTruthOfACopy(t *testing.T) {
	t.Run("a view over a truth that goes on is dated by the clock, and keeps the beliefs apart from it", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		w.arm("boot-order", 1)
		w.write("b", "a")
		view := w.b.Beliefs().Over(controller.Ongoing(w.core.View(), w.clk))
		w.clk.Advance(time.Hour)
		for what, c := range map[string]struct {
			snap machine.Instant
			want string
		}{"the view": {view, orderBA}, "the truth beneath it": {belief.Truth(view), orderAB}} {
			if v, _ := c.snap.Value(hostOrder); v.Text != c.want {
				t.Errorf("%s shows %s, want %s", what, v.Text, c.want)
			}
			if got := c.snap.Now(); !got.Equal(w.clk.Now()) {
				t.Errorf("%s is dated %s, want the clock's %s", what, got, w.clk.Now())
			}
		}
	})
}

func TestStaleReport(t *testing.T) {
	since := epoch.Add(time.Minute)
	key := func(n int) statekey.Key { return statekey.Region("c"+strconv.Itoa(n), statekey.PowerRegion) }
	t.Run("a controller with no belief lists what the copy shows otherwise, each by stale", func(t *testing.T) {
		copy := fixed{hostPower: valid("on"), hostOrder: valid("x"), key(1): valid("1")}
		truth := fixed{hostPower: valid("off"), hostOrder: valid("x"), key(2): valid("2")}
		got := belief.StaleReport("bmc", copy, truth, []statekey.Key{hostPower, hostOrder, key(1), key(2), key(3)}, since)
		if got.Controller != "bmc" || len(got.Differs) != 3 || got.Unlisted != 0 {
			t.Fatalf("report %+v, want three rows", got)
		}
		for i, want := range []struct {
			key           statekey.Key
			truth, belief *string
		}{{key(1), nil, text("1")}, {key(2), text("2"), nil}, {hostPower, text("off"), text("on")}} {
			d := got.Differs[i]
			if d.Key != want.key.String() || d.Surface != "redfish" || d.Cause.By != belief.ByStale || !d.Cause.At.Equal(since) ||
				d.Cause.Effect != "" || d.Cause.Outcome != "" || !same(d.Truth, want.truth) || !same(d.Belief, want.belief) {
				t.Errorf("row %d is %+v, want %s by stale with truth %v and belief %v", i, d, want.key, want.truth, want.belief)
			}
		}
		if got.Armed == nil || got.Deferred == nil || got.Refused == nil {
			t.Errorf("report %+v, want its lists empty and not null", got)
		}
	})
	t.Run("rows past the most listed are counted, and a copy that is the truth lists none", func(t *testing.T) {
		copy, truth := fixed{}, fixed{}
		var keys []statekey.Key
		for i := range 300 {
			keys = append(keys, key(i))
			truth[key(i)] = valid("1")
		}
		got := belief.StaleReport("bmc", copy, truth, keys, since)
		if len(got.Differs) != 256 || got.Unlisted != 44 {
			t.Errorf("%d rows and %d unlisted, want 256 and 44", len(got.Differs), got.Unlisted)
		}
		if got := belief.StaleReport("bmc", truth, truth, keys, since); len(got.Differs) != 0 || got.Unlisted != 0 {
			t.Errorf("report %+v, want none where the copy is the truth", got)
		}
	})
	t.Run("a belief the copy holds keeps its cause, and a key the copy and the truth differ at is by stale", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		id := w.arm("boot-order", 1)
		w.write("b", "a")
		own := w.b.Report().Differs
		if len(own) != 1 {
			t.Fatalf("report %+v, want the one belief", own)
		}
		held := w.b.View()
		keys := []statekey.Key{hostOrder}
		rep := w.b.Stale(held, keys, since)
		if len(rep.Differs) != 1 || rep.Differs[0].Cause.By == belief.ByStale || rep.Differs[0].Cause.ID != id ||
			len(rep.Armed) != 1 {
			t.Errorf("a copy that holds the belief lists %+v, want the belief's own row and the armed entry kept", rep)
		}
		if got := w.b.Stale(w.core.View(), keys, since); len(got.Differs) != 0 {
			t.Errorf("a copy that is the truth lists %+v, want none: the surface shows what the machine holds", got.Differs)
		}
		if got := w.b.Stale(fixed{hostOrder: valid(`["z"]`)}, keys, since); len(got.Differs) != 1 ||
			got.Differs[0].Cause.By != belief.ByStale {
			t.Errorf("a copy that holds another value than the belief lists %+v, want it by stale", got.Differs)
		}
		w.operate(machine.Power{Computer: "host", Op: machine.Off})
		w.clk.Advance(time.Minute)
		gone := w.b.Stale(held, []statekey.Key{hostPower}, since)
		var power *belief.Differ
		for i := range gone.Differs {
			if gone.Differs[i].Key == hostPower.String() {
				power = &gone.Differs[i]
			}
		}
		if power == nil || power.Cause.By != belief.ByStale || len(gone.Differs) != 2 {
			t.Errorf("rows %+v, want the belief's key kept and the power by stale", gone.Differs)
		}
	})
}

func same(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func TestBeliefsOver(t *testing.T) {
	t.Run("beliefs read once lie over whatever truth is read after them, and none leave the truth as it is", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		if v := w.b.Beliefs().Over(w.core.View()); v != w.core.View() {
			t.Error("no belief wraps the truth")
		}
		w.arm("boot-order", 1)
		w.write("b", "a")
		held := w.b.Beliefs()
		w.operate(machine.Power{Computer: "host", Op: machine.Off})
		truth := w.core.View()
		v := held.Over(truth)
		if got, _ := v.Value(hostOrder); got.Text != orderBA {
			t.Errorf("the beliefs over the truth show the order %s, want the %s believed", got.Text, orderBA)
		}
		if got, _ := v.Value(hostPower); got.Text != "off" {
			t.Errorf("the beliefs over the truth show the power %s, want the truth's off", got.Text)
		}
		if belief.Truth(v) != truth {
			t.Error("the truth beneath the beliefs is not the one they were laid over")
		}
	})
}
