// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

// limitTrace skips a test that runs under limits the release build does not let it set.
func limitTrace(t testing.TB, _ trace.Limits) func() {
	t.Helper()
	t.Skip("the limits of a run's trace are the test build's to set")
	return func() {}
}

// limitConns skips a test that runs under a connection cap the release build does not let it set.
func limitConns(t testing.TB, _ int) func() {
	t.Helper()
	t.Skip("the connection cap is the test build's to set")
	return func() {}
}
