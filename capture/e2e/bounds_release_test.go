// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import "testing"

// lowerBodies skips a test that needs the total of a capture's bodies lowered: only the hooks can.
func lowerBodies(t *testing.T, _ int64) {
	t.Helper()
	t.Skip("lowering the bound on a capture's bodies needs the test hooks")
}
