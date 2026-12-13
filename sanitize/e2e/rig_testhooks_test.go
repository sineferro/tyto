// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/hooks"
)

// limitTraceCost sets the decoded cost a trace is read under, and returns what puts it back.
func limitTraceCost(_ testing.TB, n int64) func() {
	hooks.OnSanitizeTraceCost(n)
	return func() { hooks.OnSanitizeTraceCost(0) }
}

// lowerVolatile reads volatile.json under n bytes in every capture directory a run opens, each of which the run must
// have given the default bound.
func lowerVolatile(t testing.TB, n int64) {
	t.Helper()
	t.Cleanup(func() { hooks.OnSanitizeBounds(nil) })
	hooks.OnSanitizeBounds(func(at, _ string, b *capdir.Bounds) {
		if b.Volatile != volatileCap {
			t.Errorf("the %s is read with volatile.json bounded to %d bytes, want %d", at, b.Volatile, volatileCap)
		}
		b.Volatile = n
	})
}
