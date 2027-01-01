// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// What is past a limit is the machine's, which a crash of the controller leaves.
func TestIPMIStatusCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	signalHeld(t, r, "card1.temp0", "45")
	signalHeld(t, r, "card1.temp0", "44")
	l.wantStatus("before", l.In(replayAccount), cardTemp, upperNonCritical)
	nodeCrashed(t, r)
	l.wantStatus("after a crash", l.In(replayAccount), cardTemp, upperNonCritical)
}

// The record of a limit whose number the capture has keeps that number where the node comes back with another threshold.
func TestIPMIRecordAfterCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits",
		machines.Replace("platforms/limits/hardware.yaml", "upper-critical: 90", "upper-critical: captured")))
	l := lanOf(t, r)
	record := func() []byte {
		t.Helper()
		return l.Answers("the record", l.In(replayAccount), 0, storageFn, 0x23, 0, 0, 1, 0, 0, 0xff)
	}
	first := record()
	adminWant(t, r.n, 204, "POST", "/admin/v1/limits/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85"}`)
	nodeCrashed(t, r)
	if got := record(); !bytes.Equal(got, first) {
		t.Errorf("after a crash the record is % x, want it as it was, % x", got, first)
	}
	got := l.Answers("thresholds", l.In(replayAccount), 0, sensorFn, getThresholds, limitedSensor)
	if len(got) != 7 || got[5] != 170 {
		t.Errorf("after a crash the thresholds are % x, want the critical one at the raw value of 85", got)
	}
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
		if got := l.reading(l.In(replayAccount), staged); !bytes.Equal(got, want) {
			t.Errorf("%s: the sensor answers % x, want % x", what, got, want)
		}
	}
	reads("with nothing staged", 0, 0xe0, 0, 0x80)
	operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"pending","version":"2.0"}`)
	reads("with an image staged", 0, told, 4, 0x80)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r)
	nodeCrashed(t, r)
	reads("after a crash", 0, 0xe0, 0, 0x80)
}

// A machine without sensors has nothing follow it.
func TestIPMISensorHook(t *testing.T) {
	t.Parallel()
	if h := modelServed(t, levelRig(t, "surface")).n.Sim().IPMI().SensorHook(); h != nil {
		t.Errorf("a machine without sensors is followed by %T", h)
	}
}
