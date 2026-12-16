// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/machines"
)

// rowBound lowers the stated rows a binding reads to 4096 for the test, so that thousands of measures pass it.
func rowBound(t *testing.T) {
	t.Helper()
	hooks.OnStatedRows(1 << 12)
	t.Cleanup(func() { hooks.OnStatedRows(0) })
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
				rowBound(t)
				settles(t, scaffoldProbed(t, c.machine, c.measures(4500)...), "cap")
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
				rowBound(t)
				dir := scaffoldProbed(t, c.machine, c.measures(4500)...)
				gaps := len(quantities(t, dir))
				count, rows := judged(t, proposalsFor(t, dir, "cap"), c.set, overRows)
				if count == 0 || rows == 0 || count+rows > gaps {
					t.Errorf("%d judged past the rows and %d proposed in %s, want both, of %d", count, rows, c.set, gaps)
				}
			})
		}
	})
}
