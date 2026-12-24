// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"os"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/software"
)

func TestMain(m *testing.M) {
	qemutest.Main()
	software.Reaper()
	os.Exit(m.Run())
}
