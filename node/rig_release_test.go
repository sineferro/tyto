// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"testing"

	"github.com/sineferro/tyto/controller"
)

// withClasses skips a test that sets where the BMC lands a write: only the hooks can.
func withClasses(t testing.TB, _ map[controller.Place]controller.WriteRule) {
	t.Helper()
	t.Skip("where a write lands is set by the test hooks")
}
