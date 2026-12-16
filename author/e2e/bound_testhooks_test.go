// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/testing/hooks"
)

// bindable lowers the signals a scaffold binds for the test to a few, and returns how many, so that a capture of a few
// more shows measures no row binds.
func bindable(t *testing.T) int {
	t.Helper()
	const n = 16
	hooks.OnScaffoldSignals(n)
	t.Cleanup(func() { hooks.OnScaffoldSignals(0) })
	return n
}
