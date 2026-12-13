// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import "testing"

// limitTraceCost skips a test that lowers the cost a trace is read under: only the hooks can.
func limitTraceCost(t testing.TB, _ int64) func() {
	t.Helper()
	t.Skip("lowering the cost a trace is read under needs the test hooks")
	return func() {}
}

// lowerVolatile skips a test that lowers the bound volatile.json is read under: only the hooks can.
func lowerVolatile(t testing.TB, _ int64) {
	t.Helper()
	t.Skip("lowering the bound volatile.json is read under needs the test hooks")
}
