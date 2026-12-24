// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"testing"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
)

// The identify state is the controller's, which both surfaces show: a stale Redfish shows the one it held, and IPMI, which is
// not stale, the one there is.
func TestStaleIdentify(t *testing.T) {
	t.Parallel()
	const lamp, policy = "/LocationIndicatorActive", "/PowerRestorePolicy"
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored %v", stored), func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "surface", identifiable(stored)...))
			l := lanOf(t, r)
			s := l.As(replayAccount, proto.PrivilegeOperator)
			shows := func(what, want string) {
				t.Helper()
				if got := servedLiteral(t, r, theSystem, lamp); got != want {
					t.Errorf("%s: Redfish shows %s, want %s", what, got, want)
				}
			}
			l.chassis("identify for 15 seconds", s, 0, chassisIdentify, 15)
			shows("up", "true")
			wantSet(t, r.n, "stale", "")
			advancedBy(t, r.n, "20s")
			l.wantChassis("past its end", s, 0x21, 0, 0x40, 0)
			shows("stale, past its end", "true")
			wantSet(t, r.n, "up", "")
			shows("up again", "false")
			wantSet(t, r.n, "stale", "")
			l.chassis("identify", s, 0, chassisIdentify, 0, 1)
			l.wantChassis("lit while Redfish is stale", s, 0x21, 0, 0x60, 0)
			shows("stale", "false")
			wantSet(t, r.n, "up", "")
			shows("up at last", "true")
			if !stored {
				return
			}
			wantSet(t, r.n, "stale", "")
			got := r.Fetch(t, "PATCH", theSystem, `{"LocationIndicatorActive":false,"PowerRestorePolicy":"AlwaysOff"}`)
			if got.Status/100 != 2 {
				t.Fatalf("PATCH = %d %s", got.Status, got.Body)
			}
			l.wantChassis("patched over a stale Redfish", s, 0x01, 0, 0x40, 0)
			shows("patched while stale", "true")
			if got := servedLiteral(t, r, theSystem, policy); got != `"LastState"` {
				t.Errorf("a stale Redfish shows the policy %s, want the LastState it held", got)
			}
		})
	}
}

// A place held apart shows its captured literal until its quantity moves, which a stale surface has not seen.
func TestStaleApart(t *testing.T) {
	t.Parallel()
	life := machines.Replace("platforms/counted/controllers/bmc/L1.yaml", "capabilities:\n",
		"capabilities:\n  surface-life: {redfish: {restart: 45s}}\n")
	r := modelServed(t, levelRig(t, "counted", append(countedApart(), life)...))
	shows := func(what, want string) string {
		t.Helper()
		got := servedLiteral(t, r, countedThermal, "/TemperatureReadingsCelsius/0/Reading")
		if want != "" && got != want {
			t.Errorf("%s: the listed reading shows %s, want %s", what, got, want)
		}
		return got
	}
	hold := func(value string) { operated(t, r.n, "hold", `{"signal":"card1.temp0","value":"`+value+`"}`) }
	wantSet(t, r.n, "stale", "")
	hold("45")
	shows("stale, the quantity moved since", "41.0")
	wantSet(t, r.n, "up", "")
	moved := shows("up", "")
	if moved == "41.0" {
		t.Fatal("held at 45, the listed reading still shows its captured literal")
	}
	wantSet(t, r.n, "stale", "")
	hold("50")
	shows("stale, the quantity moved before", moved)
}
