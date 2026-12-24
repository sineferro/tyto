// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/characterize"
)

// bindable lowers the signals a scaffold binds for the test to a few, and returns how many, so that a capture of a few
// more shows measures no row binds. The bound is the process's, so a test that lowers it does not run in parallel.
func bindable(t *testing.T) int {
	t.Helper()
	const n = 16
	characterize.OnSignalBound(n)
	t.Cleanup(func() { characterize.OnSignalBound(0) })
	return n
}
