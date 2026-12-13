// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import "testing"

// fixedFromFile is whether this build lets a settings file set the limits that no flag and no key sets.
const fixedFromFile = false

// needFixed skips a test that sets the limits that no flag and no key sets, which only the test build allows.
func needFixed(t *testing.T) {
	t.Helper()
	t.Skip("the limits no flag and no key sets are the test build's to set")
}
