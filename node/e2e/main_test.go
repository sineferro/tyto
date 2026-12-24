// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"os"
	"testing"

	"github.com/sineferro/tyto/internal/qemu"
)

// TestMain is a reaper first where this binary is run again as one, for a node a test runs in this process.
func TestMain(m *testing.M) {
	qemu.Reaper()
	os.Exit(m.Run())
}
