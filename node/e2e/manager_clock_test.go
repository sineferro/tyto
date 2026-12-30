// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
)

// The date of each manager that a node serves runs with the clock of the controller that answers for it, a relayed one's too,
// in the time zone that its DateTimeLocalOffset says and under the entity tag that it has, also after a restore.
func TestManagerClock(t *testing.T) {
	t.Parallel()
	const pair, far = "machines/pair.yaml", "/redfish/v1/Managers/Far_0"
	const dated = capturedDate + `, DateTimeLocalOffset: "+02:00", `
	r := modelServed(t, levelRig(t, "pair",
		machines.Replace(pair, "{Name: Far_0, ManagerType: BMC, ", "{Name: Far_0, "+dated+"ManagerType: BMC, "),
		machines.Replace(pair, "ManagerType: BMC, FirmwareVersion: \"1.0\"}",
			dated+"ManagerType: BMC, FirmwareVersion: \"1.0\"}")))
	tags := map[string]string{}
	shows := func(what string, want time.Time) {
		t.Helper()
		for _, path := range []string{theManager, far} {
			wantShown(t, what, r, path, "/DateTime", want.In(time.FixedZone("", 7200)).Format(offsetForm))
			wantShown(t, what, r, path, "/DateTimeLocalOffset", "+02:00")
			tag, _ := wire.Get(r.Fetch(t, "GET", path).Headers, "ETag")
			if was, seen := tags[path]; tag == "" || seen && tag != was {
				t.Errorf("%s, %s is under the tag %q, want %q", what, path, tag, was)
			}
			tags[path] = tag
		}
	}
	at := nowOf(t, r.n)
	shows("at first", at)
	snap := snapshotOf(t, r.n)
	advancedBy(t, r.n, "10m")
	shows("10 m on", at.Add(10*time.Minute))
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	shows("restored", nowOf(t, r.n))
}
