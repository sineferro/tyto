// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

func scaleTo(f string) Entry {
	return Entry{Act: "clock-scale", Body: []byte(`{"scale":` + f + `}`)}
}

func TestPreload(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-440", func(t *testing.T) {
		t.Run("entries due at once have answered when it returns, in file order, and the rest wait", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			later := scaleTo("9")
			later.After = time.Minute
			// The last of the two sets the scale, so 3 is file order and 2 its reverse.
			testkit.Must(t, Preload(n, []Entry{scaleTo("2"), later, scaleTo("3")}))
			if got := scaleOf(t, n); got != 3 {
				t.Errorf("the scale after the load is %v, want 3: the second entry due at once fired last", got)
			}
			got := scheduleOf(t, n).Entries
			if len(got) != 3 {
				t.Fatalf("the schedule holds %d entries, want 3", len(got))
			}
			for _, e := range got {
				fired := e.ID != 2
				if fired != (e.State == operator.StateFired) || fired && (e.Status != 200 || !e.At.Equal(epoch)) ||
					!fired && (e.State != operator.StatePending || !e.Due.Equal(epoch.Add(time.Minute))) {
					t.Errorf("entry %d is %+v, want the first and third fired at the load and the second pending", e.ID, e)
				}
			}
			advancedBy(t, n, "1m")
			if got := scaleOf(t, n); got != 9 {
				t.Errorf("the scale after the minute is %v, want 9: the waiting entry fired", got)
			}
		})
		t.Run("a node not yet serving has them answered too, and goes on to serve them", func(t *testing.T) {
			n, err := rootCfg(t, testkit.Loopback()).New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			t.Cleanup(n.Close)
			testkit.Must(t, Preload(n, []Entry{scaleTo("4")}))
			if got := n.clk.Scale(); got != 4 {
				t.Errorf("the scale after the load is %v, want 4", got)
			}
			if e := n.sched.List().Entries; len(e) != 1 || e[0].State != operator.StateFired {
				t.Errorf("the schedule is %+v, want the one entry fired", e)
			}
		})
		t.Run("an entry the node's schedule refuses ends the load, and the ones after it are not loaded", func(t *testing.T) {
			advance := Entry{After: time.Minute, Act: "clock-advance", Body: []byte(`{"by":"1s"}`)}
			past := Entry{After: 721 * time.Hour, Act: "clock-scale", Body: []byte(`{"scale":2}`)}
			for name, bad := range map[string]Entry{"an act it may not name": advance, "a wait past its bound": past} {
				n := serving(t, rootCfg(t, testkit.Loopback()))
				err := Preload(n, []Entry{scaleTo("2"), bad, scaleTo("5")})
				if !errors.Is(err, ErrPreload) {
					t.Errorf("%s: Preload = %v, want ErrPreload", name, err)
				}
				if got := scaleOf(t, n); got != 2 {
					t.Errorf("%s: the scale is %v, want 2: the entry before the refused fired, the one after not", name, got)
				}
				if got := len(scheduleOf(t, n).Entries); got != 1 {
					t.Errorf("%s: the schedule holds %d entries, want the one before the refused", name, got)
				}
			}
		})
		t.Run("a node closed before it serves fires nothing, and takes no entry", func(t *testing.T) {
			n, err := rootCfg(t, testkit.Loopback()).New(t, clock.NewDriven(epoch))
			testkit.Must(t, err)
			waits := scaleTo("6")
			waits.After = time.Minute
			testkit.Must(t, Preload(n, []Entry{waits}))
			n.Close()
			testkit.Must(t, n.clk.Advance(time.Hour))
			n.sched.fire() // what a timer that fired would have begun
			if e := n.sched.List().Entries; len(e) != 1 || e[0].State != operator.StatePending || e[0].At != nil {
				t.Errorf("the schedule after the close is %+v, want the one entry still pending", e)
			}
			if got := n.clk.Scale(); got != 1 {
				t.Errorf("the scale after the close is %v, want 1: nothing fired", got)
			}
			if err := Preload(n, []Entry{scaleTo("7")}); !errors.Is(err, ErrPreload) {
				t.Errorf("Preload after the close = %v, want ErrPreload", err)
			}
		})
	})
}
