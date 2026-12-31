// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
)

// The logs of a platform learn its alarms and its limits, and a controller without a log needs nothing.
func TestAlarmsOfLogs(t *testing.T) {
	t.Parallel()
	mo, err := modelOf(startOf(t, "limits"))
	testkit.Must(t, err)
	defer mo.Machine.Stop()
	a := mo.alarms(answerer.BMC, []controller.EventLog{{Name: "own"}})
	if k := statekey.Key("l:gpu2.temp0.upper-critical"); a.Told == nil || !slices.Contains(a.Limits, k) ||
		!a.Own["gpu-hot"].On() {
		t.Errorf("the logs know the limits %v and the alarms %v, want %s and gpu-hot", a.Limits, a.Own, k)
	}
	if a := mo.alarms(answerer.BMC, nil); a.Told != nil || a.Own != nil {
		t.Errorf("no log needs %+v, want nothing", a)
	}
}
