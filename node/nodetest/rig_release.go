// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package nodetest

import (
	"testing"

	"github.com/sineferro/roost/characterize/admission"
)

// assembled skips a test that changed the families it is served on: only the hooks can start a node on them.
func assembled(t testing.TB, _ Rig, _ origin) (*admission.Resolved, error) {
	t.Helper()
	t.Skip("a start on families a test changed needs the test hooks")
	return nil, nil
}
