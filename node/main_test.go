// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"os"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

func TestMain(m *testing.M) {
	qemutest.Main()
	os.Exit(m.Run())
}
