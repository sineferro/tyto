// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// The stop to exit table is every run's: capture exits as it says, and what capture.json records is a stop of it.
func TestStopExit(t *testing.T) {
	for _, c := range []struct {
		stop capdir.Stop
		want exit.Kind
	}{
		{capdir.StopComplete, exit.OK},
		{capdir.StopMaxRequests, 10}, {capdir.StopMaxRuntime, 10}, {capdir.StopSignal, 10}, {capdir.StopWriteError, 10},
		{capdir.StopMaxLinks, 10}, {capdir.StopMaxLog, 10}, {capdir.StopMaxBodies, 10}, {capdir.StopMaxLine, 10},
		{capdir.StopUnhealthy, 10}, {capdir.StopUnhealthyTime, 10},
		{capdir.StopUnreachable, exit.Unreachable}, {capdir.StopPin, exit.Unreachable},
		{capdir.StopAuth, 11}, {capdir.StopPolicy, exit.Policy},
		{"killed", exit.Internal}, {"", exit.Internal}, {"no-such-stop", exit.Internal},
	} {
		if got := exitOf(c.stop); got != c.want {
			t.Errorf("stop %q exits %d, want %d", c.stop, got, c.want)
		}
	}
	if got := len(capdir.Stops()); got != 15 {
		t.Errorf("%d stops, want the 15 the table above gives", got)
	}
	if ExitPartial != exit.Tool(10) || ExitAuth != exit.Tool(11) || ExitLogout != exit.Tool(12) {
		t.Errorf("tool exits %d, %d, %d, want 10, 11, 12", ExitPartial, ExitAuth, ExitLogout)
	}
}
