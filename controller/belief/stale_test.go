// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

// fixed is an instant of fixed values.
type fixed map[machine.Key]machine.Value

func (fixed) Now() time.Time { return time.Time{} }
func (fixed) Seq() uint64    { return 7 }
func (h fixed) Value(k machine.Key) (machine.Value, bool) {
	v, ok := h[k]
	return v, ok
}

func TestFrozen(t *testing.T) {
	t.Run("a frozen view is dated by the clock, holds its samples, and keeps the beliefs under Truth", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		w.arm("boot-order", 1)
		w.write("b", "a")
		view := w.b.View()
		if v, _ := view.Value(hostOrder); v.Text != orderBA {
			t.Fatalf("the controller sees %s, want the order it believes", v.Text)
		}
		samples := map[string]belief.Sample{"e": {Value: valid("5"), At: epoch}}
		f := belief.Frozen(view, w.clk, samples, nil)
		w.clk.Advance(time.Hour)
		if got := f.Now(); !got.Equal(w.clk.Now()) {
			t.Errorf("a frozen view is dated %s, want the clock's %s", got, w.clk.Now())
		}
		if v, _ := f.Value(hostOrder); v.Text != orderBA {
			t.Errorf("a frozen view shows %s, want the belief it held", v.Text)
		}
		s, ok := f.(controller.Sampled)
		if !ok {
			t.Fatal("a frozen view holds no samples")
		}
		if v, at, known := s.Sample("e"); !known || v.Text != "5" || !at.Equal(epoch) {
			t.Errorf("sample e = %+v %s %v, want the 5 it held", v, at, known)
		}
		if _, _, known := s.Sample("other"); known {
			t.Error("a frozen view knows an entry it holds none of")
		}
		truth := belief.Truth(f)
		if v, _ := truth.Value(hostOrder); v.Text != orderAB {
			t.Errorf("the truth under a frozen view shows %s, want the machine's %s", v.Text, orderAB)
		}
		if !truth.Now().Equal(w.clk.Now()) {
			t.Error("the truth under a frozen view is not dated by the clock")
		}
		if _, ok := truth.(controller.Sampled); !ok {
			t.Error("the truth under a frozen view lost its samples")
		}
	})
}

func TestStaleReport(t *testing.T) {
	since := epoch.Add(time.Minute)
	key := func(n int) machine.Key { return machine.Region("c"+strconv.Itoa(n), machine.PowerRegion) }
	t.Run("a controller with no belief lists what the copy shows otherwise, each by stale", func(t *testing.T) {
		copy := fixed{hostPower: valid("on"), hostOrder: valid("x"), key(1): valid("1")}
		truth := fixed{hostPower: valid("off"), hostOrder: valid("x"), key(2): valid("2")}
		got := belief.StaleReport("bmc", copy, truth, []machine.Key{hostPower, hostOrder, key(1), key(2), key(3)}, since)
		if got.Controller != "bmc" || len(got.Differs) != 3 || got.Unlisted != 0 {
			t.Fatalf("report %+v, want three rows", got)
		}
		for i, want := range []struct {
			key           machine.Key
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
		var keys []machine.Key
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
		keys := []machine.Key{hostOrder}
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
		gone := w.b.Stale(held, []machine.Key{hostPower}, since)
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
