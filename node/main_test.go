// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"os"
	"testing"

	"github.com/sineferro/tyto/machine/vm/vmtest"
)

func TestMain(m *testing.M) {
	vmtest.Main()
	os.Exit(m.Run())
}
