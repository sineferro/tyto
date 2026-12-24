// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

func crashes(t *testing.T, r *replay) {
	t.Helper()
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
}

// A crash loses what the status remembers, as a reset of the controller does.
func TestIPMIStatusCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	holds(t, r, "card1.temp0", "45")
	holds(t, r, "card1.temp0", "44")
	l.wantStatus("before", l.in(replayAccount), cardTemp, upperNonCritical)
	crashes(t, r)
	l.wantStatus("after a crash", l.in(replayAccount), cardTemp, within)
}

// A sensor may read what the machine has only at times, and the node comes back from a crash while it does not.
func TestIPMIReadingUnset(t *testing.T) {
	const staged = 0x45
	r := updating(t, "", machines.Replace(updateSet, "ipmi: {}\n", "ipmi:\n  sdr:\n    - id: 1\n"+
		"      compact: {owner: 0x20, number: 0x45, type: 0x2b, eventType: 0x6f}\n"+
		"      reading: {source: bmc.image.pending, states: {\"2.0\": 4}}\n"))
	l := lanOf(t, r)
	reads := func(what string, want ...byte) {
		t.Helper()
		if got := l.reading(l.in(replayAccount), staged); !bytes.Equal(got, want) {
			t.Errorf("%s: the sensor answers % x, want % x", what, got, want)
		}
	}
	reads("with nothing staged", 0, 0xe0, 0, 0x80)
	operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"pending","version":"2.0"}`)
	reads("with an image staged", 0, told, 4, 0x80)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	booted(t, r.n)
	crashes(t, r)
	reads("after a crash", 0, 0xe0, 0, 0x80)
}
