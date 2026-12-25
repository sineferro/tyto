// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/node/nodetest"
)

// The race detector holds the crash to read nothing that a move writes. The program ends while the move is held just past its
// writes, at a pipe that is opened and closed: a byte written to it would order the two for the detector, as Go has every
// write come before every later read.
func TestHostProgramCrashesInMove(t *testing.T) {
	turn := filepath.Join(t.TempDir(), "turn")
	if err := syscall.Mkfifo(turn, 0o600); err != nil {
		t.Fatal(err)
	}
	r, crashed := crashServed(t, softwareRig(t, "read line < '"+turn+"'; exit 3"))
	faulting(t, func(_ int, unit string) {
		if unit != "left" {
			return
		}
		f, err := os.OpenFile(turn, os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		f.Close()
		nodetest.Within(t, crashed)
	})
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	if f := r.n.Validity().Failures; len(f) != 1 || f[0].Unit != theComputer {
		t.Errorf("the failures are %+v, want the host's crash", f)
	}
}
