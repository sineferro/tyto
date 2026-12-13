// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
)

// assembled skips a test that changed the families it is served on: only the hooks can start a node on them.
func assembled(t testing.TB, _ rig, _ origin) (*admission.Resolved, error) {
	t.Helper()
	t.Skip("a start on families a test changed needs the test hooks")
	return nil, nil
}

// withClasses skips a test that sets where the BMC lands a write: only the hooks can.
func withClasses(t testing.TB, _ map[controller.Place]controller.WriteRule) {
	t.Helper()
	t.Skip("where a write lands is set by the test hooks")
}
