// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/testing/authortest"
	"github.com/sineferro/roost/testing/machines"
)

// pastRows lowers the stated rows a binding reads for the test to a few more than a scaffold writes, and returns measures
// past them: propose has room for some of those the scaffold leaves, and not for all.
func pastRows(t *testing.T) int {
	t.Helper()
	n := bindable(t)
	quantity.OnRowBound(n + 16)
	t.Cleanup(func() { quantity.OnRowBound(0) })
	return n + 40
}

// What propose writes past the stated rows a bundle holds, roost check takes, and what it withholds there is counted in
// one judgement: of measures the BMC answers, and of measures a relay answers.
func TestProposeAtRowBound(t *testing.T) {
	t.Run("T-ROOST-116", func(t *testing.T) {
		for _, c := range []struct {
			name, machine string
			measures      func(int) []machines.Change
		}{
			{"more measures than the rows of a bundle hold", "plain", authortest.Sensors},
			{"more of a relay's measures than the rows of its bundle hold", "relay", authortest.RelaySensors},
		} {
			t.Run(c.name, func(t *testing.T) {
				settles(t, scaffoldProbed(t, c.machine, c.measures(pastRows(t))...), "cap")
			})
		}
	})
	t.Run("T-ROOST-117", func(t *testing.T) {
		for _, c := range []struct {
			name, machine, set string
			measures           func(int) []machines.Change
		}{
			{"measures past the rows a bundle holds are counted in one judgement, the rest proposed", "plain",
				"platforms/scaf/controllers/bmc/L1.yaml", authortest.Sensors},
			{"a relay's measures past the rows its bundle holds, counting the BMC set's, are counted in one judgement",
				"relay", "platforms/scaf/controllers/satellite/L1.yaml", authortest.RelaySensors},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := scaffoldProbed(t, c.machine, c.measures(pastRows(t))...)
				gaps := len(quantities(t, dir))
				count, rows := judged(t, proposalsFor(t, dir, "cap"), c.set, overRows)
				if count == 0 || rows == 0 || count+rows > gaps {
					t.Errorf("%d judged past the rows and %d proposed in %s, want both, of %d", count, rows, c.set, gaps)
				}
			})
		}
	})
}
