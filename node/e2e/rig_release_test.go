// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"testing"
)

// needsHooks skips a test whose node is served on families the test changed.
func needsHooks(t testing.TB) {
	t.Helper()
	t.Skip("a start on families a test changed needs the test hooks")
}

// takes skips a test that must know when the node has seen a destination take an event: only the hooks tell it.
func takes(t *testing.T, _ *sink) <-chan struct{} {
	t.Helper()
	t.Skip("when the node has seen a push taken is told by the test hooks")
	return nil
}
