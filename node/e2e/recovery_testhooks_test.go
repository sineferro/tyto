// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/operator"
)

// recoveryTree is the phased update machine over a tree of two bundles of one controller level. The first states the BIOS
// at 1.0, the second at the version a flash cut short leaves its part in, or at another where no flash comes to it.
func recoveryTree(second string) []machines.Change {
	return []machines.Change{
		machines.Replace("platforms/update/bundles/b1.yaml", "controllers: {bmc: L1}\n",
			"controllers: {bmc: L1}\ncomponents: {bios.fw: \"1.0\"}\n"),
		machines.Write("platforms/update/bundles/b2.yaml",
			"apiVersion: roost/v1\nkind: Bundle\ncontrollers: {bmc: L1}\ncomponents: {bios.fw: "+second+"}\n"),
	}
}

// moves are the bundles a node asked its roost for, past the first, in order.
type moved struct {
	mu sync.Mutex
	to []string
}

func (m *moved) through(to leveller) leveller {
	return func(bundle string) (*admission.Resolved, error) {
		m.mu.Lock()
		m.to = append(m.to, bundle)
		m.mu.Unlock()
		return to(bundle)
	}
}

func (m *moved) bundles() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.to)
}

// moveFailed is why a node whose own move failed is not at the bundle that states its firmware.
const moveFailed = "the move to the bundle that states this combination failed"

// uncovered are the rows of status that say the node's bundle does not cover the machine's combination of firmware.
func uncovered(t *testing.T, r *replay) []operator.Unvalidated {
	t.Helper()
	var out []operator.Unvalidated
	for _, u := range r.status(t).Unvalidated {
		if u.Why == moveFailed || strings.Contains(u.Why, "no capture was taken in this combination") {
			out = append(out, u)
		}
	}
	return out
}

func TestRecoveryLevel(t *testing.T) {
	// The flash of the BIOS is cut short by the operator's reset of the BMC, which leaves the part answering as its
	// recovery does.
	// by cuts the flash as the operator's act, path and body, does.
	byReset := [2]string{"/admin/v1/controller/reset", `{"controller":"bmc"}`}
	cutBy := func(t *testing.T, second string, by [2]string) (*replay, *moved) {
		t.Helper()
		m := phasedMachine(t, ", interrupted: recovery, recovery: BOOT-1", "", recoveryTree(second)...)
		var asked moved
		r := levelledIn(t, m.Roost, m.Machine.Platform, asked.through)
		pushImage(t, r, imageGood)
		r.clk.Advance(verifyTime)
		runOf(t, r, update.RunRunning, update.PhaseApply)
		adminWant(t, r.n, 204, "POST", by[0], by[1])
		run := runOf(t, r, update.RunInterrupted, update.PhaseApply)
		if run.Outcome == nil || run.Outcome.Result != "recovery" {
			t.Fatalf("the run's outcome is %+v, want recovery", run.Outcome)
		}
		r.clk.Advance(5 * time.Minute)
		return r, &asked
	}
	cut := func(t *testing.T, second string) (*replay, *moved) { t.Helper(); return cutBy(t, second, byReset) }
	t.Run("T-MODEL-374", func(t *testing.T) {
		t.Run("a recovery outcome lands on the bundle that states the recovery version", func(t *testing.T) {
			r, asked := cut(t, "BOOT-1")
			if got := asked.bundles(); !slices.Equal(got, []string{"b2"}) {
				t.Errorf("the node moved to %v after the recovery, want b2, the recovery bundle", got)
			}
			if rows := uncovered(t, r); len(rows) != 0 {
				t.Errorf("status holds %+v at the bundle that covers the machine, want no row", rows)
			}
		})
		t.Run("a tree with no bundle at the recovery version leaves the node where it was", func(t *testing.T) {
			r, asked := cut(t, "OTHER-1")
			if got := asked.bundles(); len(got) != 0 {
				t.Errorf("the node moved to %v after the recovery, want no move: no bundle states it", got)
			}
			if rows := uncovered(t, r); len(rows) == 0 {
				t.Error("status holds no row for the combination no bundle covers")
			}
		})
	})
	t.Run("an AC loss in the flash, as a reset does, lands on the bundle that states the recovery version", func(t *testing.T) {
		r, asked := cutBy(t, "BOOT-1", [2]string{"/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`})
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", `{"feed":"feed-a"}`)
		r.clk.Advance(5 * time.Minute)
		if got := asked.bundles(); !slices.Equal(got, []string{"b2"}) {
			t.Errorf("the node moved to %v after the recovery, want b2, the recovery bundle", got)
		}
		// The host stays off after the restore, which no capture covers; only a row naming the firmware held would say
		// the node stayed.
		for _, row := range uncovered(t, r) {
			if strings.Contains(row.Key, "bios.fw") {
				t.Errorf("status holds %+v, want no row of the firmware the machine holds", row)
			}
		}
	})
}
