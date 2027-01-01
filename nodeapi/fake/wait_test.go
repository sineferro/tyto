// SPDX-License-Identifier: BSD-3-Clause

package fake_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/fake"
)

const held = 59 * time.Second // of no other timer

func TestWaitEnds(t *testing.T) {
	// waiting is a fake that holds a call for its changes after what it has.
	waiting := func(t *testing.T) (*fake.Node, *clocktest.ByHand, <-chan nodeapi.Changes, <-chan error) {
		t.Helper()
		clk := clocktest.NewByHand(epoch)
		n := fake.New(clk, tray())
		m, err := n.Machine(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got, failed := make(chan nodeapi.Changes, 1), make(chan error, 1)
		ctx := context.WithoutCancel(t.Context())
		go func() {
			if c, err := n.ChangesWait(ctx, m.Seq, "", held); err != nil {
				failed <- err
			} else {
				got <- c
			}
		}()
		clk.AwaitArms(t, held, 1)
		return n, clk, got, failed
	}
	t.Run("with a change, which it tells", func(t *testing.T) {
		n, _, got, _ := waiting(t)
		n.Set("node.power", nodeapi.Value{Text: "ac-off"})
		if c := <-got; len(c.Changes) != 1 {
			t.Errorf("it answers %+v, want the change", c)
		}
	})
	t.Run("with a new life", func(t *testing.T) {
		n, _, got, _ := waiting(t)
		n.NewLife()
		if c := <-got; c.Life != 1 {
			t.Errorf("it answers %+v, want life 1", c)
		}
	})
	t.Run("with a restore that changes nothing", func(t *testing.T) {
		n, _, got, _ := waiting(t)
		saved, err := n.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Restore(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		if c := <-got; len(c.Changes) != 0 || !c.Whole {
			t.Errorf("it answers %+v, want nothing", c)
		}
	})
	t.Run("with an entry that failed, which it tells", func(t *testing.T) {
		n, _, got, _ := waiting(t)
		m, err := n.Machine(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		bad := nodeapi.Act{Name: "machine-link", Body: map[string]any{"component": "none", "width": 0}}
		if _, err := n.Schedule(t.Context(), m.Now.Add(-time.Second), bad); err != nil {
			t.Fatal(err)
		}
		if c := <-got; c.Wrong[nodeapi.ScheduleFailed] != 1 {
			t.Errorf("it answers %+v, want one failed entry", c)
		}
	})
	t.Run("with the node's process, with no answer", func(t *testing.T) {
		n, _, _, failed := waiting(t)
		n.Restart()
		if err := <-failed; !errors.Is(err, nodeapi.ErrNoAnswer) {
			t.Errorf("it is %v", err)
		}
	})
	t.Run("as it falls silent, with no answer", func(t *testing.T) {
		n, _, _, failed := waiting(t)
		n.Silence()
		if err := <-failed; !errors.Is(err, nodeapi.ErrNoAnswer) {
			t.Errorf("it is %v", err)
		}
	})
}

// What came between two calls ends the wait of the second at once, where that gives the mark of the first.
func TestWaitMark(t *testing.T) {
	fresh := func(t *testing.T) (*fake.Node, *clocktest.ByHand, nodeapi.Changes) {
		t.Helper()
		clk := clocktest.NewByHand(epoch)
		cfg := tray()
		cfg.Seed = "one seed for every run"
		n := fake.New(clk, cfg)
		m, err := n.Machine(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		first, err := n.Changes(t.Context(), m.Seq)
		if err != nil {
			t.Fatal(err)
		}
		return n, clk, first
	}
	for _, c := range []struct {
		name string
		then func(*testing.T, *fake.Node)
	}{
		{"a failure", func(t *testing.T, n *fake.Node) {
			bad := nodeapi.Act{Name: "machine-link", Body: map[string]any{"component": "none", "width": 0}}
			if _, err := n.Schedule(t.Context(), epoch.Add(-time.Second), bad); err != nil {
				t.Fatal(err)
			}
		}},
		{"a new life", func(_ *testing.T, n *fake.Node) { n.NewLife() }},
		{"another run of the program", func(_ *testing.T, n *fake.Node) { n.Restart() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, clk, first := fresh(t)
			c.then(t, n)
			m, err := n.Machine(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			rung := make(chan struct{})
			go func() {
				clk.Ring(t, held)
				close(rung)
			}()
			got, err := n.ChangesWait(t.Context(), m.Seq, first.Mark, held)
			if err != nil || got.Mark == first.Mark || got.Mark == "" || len(got.Changes) != 0 {
				t.Errorf("it answers %+v, %v, want nothing but another mark than %q", got, err, first.Mark)
			}
			mine := clk.NewTimer(held) // which takes the ring where the call did not wait
			select {
			case <-mine.C():
				<-rung
			case <-rung:
				mine.Stop()
				t.Error("the call was held")
			}
		})
	}
	t.Run("the mark of the last answer waits as none does", func(t *testing.T) {
		n, clk, first := fresh(t)
		got := make(chan nodeapi.Changes, 1)
		ctx := context.WithoutCancel(t.Context())
		go func() {
			c, err := n.ChangesWait(ctx, first.Seq, first.Mark, held)
			if err != nil {
				t.Error(err)
			}
			got <- c
		}()
		clk.Ring(t, held)
		if c := <-got; c.Mark != first.Mark {
			t.Errorf("the mark became %q from %q with nothing between", c.Mark, first.Mark)
		}
	})
}

func TestOldDoesNotWait(t *testing.T) {
	cfg := tray()
	cfg.Old = true
	n := fake.New(clocktest.NewByHand(epoch), cfg)
	if _, err := n.ChangesWait(t.Context(), 0, "", time.Second); !errors.Is(err, nodeapi.ErrTooOld) {
		t.Errorf("it is %v", err)
	}
}
