// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

var macOne = [6]byte{2, 0, 0, 0xaa, 0xbb, 0xcc}

// children are the programs that this test binary plays when it is run under their name.
var children = map[string]func(){}

func TestMain(m *testing.M) {
	qemutest.Main()
	if run, ok := children[filepath.Base(os.Args[0])]; ok {
		run()
		return
	}
	os.Exit(m.Run())
}

// indexed is i, as the drive's index a loaded recipe carries.
func indexed(i int) *int { return &i }

// at is a board whose port eth0 has the address mac.
func at(mac [6]byte) func() map[string][6]byte {
	return func() map[string][6]byte { return map[string][6]byte{"eth0": mac} }
}
