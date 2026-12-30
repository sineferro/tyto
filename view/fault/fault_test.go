// SPDX-License-Identifier: BSD-3-Clause

package fault_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/view/fault"
)

// near and far are the faults of two surfaces.
type near struct {
	rule fault.Rule
	mark *string
}

func (f near) When() fault.Rule { return f.rule }
func (f near) Valid() bool      { return f.rule.Valid() && f.mark != nil }
func (f near) Clone() fault.Fault {
	f.mark = new(*f.mark)
	return f
}

type far struct{ near }

func (f far) Clone() fault.Fault { return far{f.near.Clone().(near)} }

func tableOf(t *testing.T, fs ...fault.Fault) (*fault.Table, *clock.Driven) {
	t.Helper()
	clk := clock.NewDriven(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	table, err := fault.New(clk, []byte("seed"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if _, err := table.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	return table, clk
}

func every[F fault.Fault](F) bool { return true }

// The surfaces share the ids and the bound of one table, and a fault of one neither applies to the other's requests nor has a
// draw or a count used by them.
func TestTableOfTwoSurfaces(t *testing.T) {
	once := near{fault.Rule{Probability: 1, Count: 1}, new("near")}
	half := fault.Rule{Probability: 0.5}
	t.Run("a fault applies to its own surface alone", func(t *testing.T) {
		table, _ := tableOf(t, once, far{near{fault.Rule{Probability: 1}, new("far")}})
		if f, id, ok := fault.Match(table, every[far]); !ok || id != 2 || *f.mark != "far" {
			t.Errorf("the far surface meets %d, %v, want its own, 2", id, ok)
		}
		if _, id, ok := fault.Match(table, every[near]); !ok || id != 1 {
			t.Errorf("the near surface meets %d, %v, want its own, 1", id, ok)
		}
		if _, id, ok := fault.Match(table, every[near]); ok {
			t.Errorf("past the count it meets %d", id)
		}
		table.Unapply(1)
		if _, _, ok := fault.Match(table, every[near]); !ok {
			t.Error("a count given back is not there to use")
		}
	})
	t.Run("the draws of one surface are not moved by the other", func(t *testing.T) {
		drawn := func(between int) (out [64]bool) {
			table, _ := tableOf(t, near{half, new("")}, far{near{half, new("")}})
			for i := range out {
				for range between {
					fault.Match(table, every[far])
				}
				_, _, out[i] = fault.Match(table, every[near])
			}
			return out
		}
		if drawn(0) != drawn(3) {
			t.Error("matches of the far surface moved the draws of the near")
		}
	})
	t.Run("the bound is of both", func(t *testing.T) {
		table, _ := tableOf(t)
		for i := range fault.MaxFaults {
			var f fault.Fault = once
			if i%2 == 1 {
				f = far{once}
			}
			if l, err := table.Add(f); err != nil || l.ID != i+1 {
				t.Fatalf("fault %d: id %d, %v", i+1, l.ID, err)
			}
		}
		if _, err := table.Add(far{once}); err == nil {
			t.Error("one past the bound is taken")
		}
	})
	t.Run("a fault its surface cannot apply is not taken", func(t *testing.T) {
		table, _ := tableOf(t)
		if _, err := table.Add(near{rule: fault.Rule{Probability: 1}}); err == nil || len(table.List()) != 0 {
			t.Errorf("taken: %v, with %d listed", err, len(table.List()))
		}
	})
	t.Run("what applies is the table's own no more", func(t *testing.T) {
		table, _ := tableOf(t, near{fault.Rule{Probability: 1}, new("kept")})
		f, _, _ := fault.Match(table, every[near])
		*f.mark = "changed"
		if got := *table.List()[0].Fault.(near).mark; got != "kept" {
			t.Errorf("the table holds %q", got)
		}
	})
}
