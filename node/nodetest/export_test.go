// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"testing"
	"time"
)

// WithinFor is Within waiting for bound.
func WithinFor[T any](t testing.TB, ch <-chan T, bound time.Duration) T {
	t.Helper()
	return within(t, ch, bound)
}

// AdminSendFor is AdminSend waiting for bound.
func AdminSendFor(t testing.TB, n Served, method, path, body string, bound time.Duration) (int, string) {
	t.Helper()
	return adminSend(t, n, method, path, body, bound)
}

// SetJoinFailsafe has Joined wait d before it reports, until the returned func is called.
func SetJoinFailsafe(d time.Duration) func() {
	old := joinFailsafe
	joinFailsafe = d
	return func() { joinFailsafe = old }
}
