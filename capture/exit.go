// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// The exit codes a capture adds to the shared ones (package exit).
const (
	ExitPartial exit.Kind = 10 // the capture stopped before it was whole, for any stop but those below
	ExitAuth    exit.Kind = 11 // the BMC refused the credentials
	ExitLogout  exit.Kind = 12 // a session was left behind, or its logout was not confirmed
)

// stopExit is the one table from a stop to the exit code it gives. A run whose output cannot be written before its
// login ends Internal, not as write-error says.
var stopExit = map[capdir.Stop]exit.Kind{
	capdir.StopComplete: exit.OK, capdir.StopMaxRequests: ExitPartial, capdir.StopMaxRuntime: ExitPartial,
	capdir.StopSignal: ExitPartial, capdir.StopWriteError: ExitPartial, capdir.StopMaxLinks: ExitPartial,
	capdir.StopMaxLog: ExitPartial, capdir.StopMaxBodies: ExitPartial, capdir.StopMaxLine: ExitPartial,
	capdir.StopUnreachable: exit.Unreachable, capdir.StopPin: exit.Unreachable, capdir.StopAuth: ExitAuth,
	capdir.StopPolicy: exit.Policy, capdir.StopUnhealthy: ExitPartial, capdir.StopUnhealthyTime: ExitPartial,
}

// exitOf is the exit code of a run that stopped as s says. A word that is no stop is Internal.
func exitOf(s capdir.Stop) exit.Kind {
	if k, ok := stopExit[s]; ok {
		return k
	}
	return exit.Internal
}
