// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/sineferro/tyto/scenario"
)

// The reasons and the expansion the tool tests look at, which are not part of the package's API.
var (
	ErrToolTimeout      = scenario.ErrTimeout
	ErrToolHeld         = errHeld
	ErrToolAuth         = errAuth
	ErrToolStart        = errStart
	ErrToolNoExe        = errNoExe
	ErrToolSource       = errSource
	ErrToolSubstitute   = errSubstitute
	ErrToolNotInstalled = errNotInstalled
	ErrToolFile         = errToolFile
	ErrToolSize         = errToolSize
	ErrToolLeft         = errLeft
	ErrToolChanged      = errChanged
)

// WaitAfterKill sets how long a killed run may hold its outputs open, for the rest of the test.
func WaitAfterKill(t testing.TB, d time.Duration) {
	was := waitAfterKill
	waitAfterKill = d
	t.Cleanup(func() { waitAfterKill = was })
}

// NoKill makes a run's end leave its process alone, as one that exits at the moment it is killed, for the rest of the test.
func NoKill(t testing.TB) {
	was := cancelRun
	cancelRun = func(*exec.Cmd) error { return os.ErrProcessDone }
	t.Cleanup(func() { cancelRun = was })
}

// ExpandArgv is expandArgv, which a test reaches without a run.
var ExpandArgv = expandArgv
