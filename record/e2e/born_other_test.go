// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package e2e_test

import "testing"

// born has no birth time to read here, and skips the test that asks for one.
func born(t *testing.T, _ string) int64 {
	t.Helper()
	t.Skip("birth times are read only through statx, which is Linux's")
	return 0
}
