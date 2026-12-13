// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/admission"
)

// assembled skips a test that changed the families it is served on: only the hooks can start a node on them.
func assembled(t testing.TB, _ rig, _ origin) (*admission.Resolved, error) {
	t.Helper()
	t.Skip("a start on families a test changed needs the test hooks")
	return nil, nil
}

// needsHooks skips a test whose node is served on families the test changed.
func needsHooks(t testing.TB) {
	t.Helper()
	t.Skip("a start on families a test changed needs the test hooks")
}
