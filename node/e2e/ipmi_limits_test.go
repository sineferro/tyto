// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/testing/machines"
)

const limitedSensor = 0x30 // of steps of half a degree, with the limits 90 and 105

// The status of a sensor whose signal has limits is of those that the machine is past, whatever the raw value rounds to.
func TestIPMILimits(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	wantLimits := func(what string, want ...byte) {
		t.Helper()
		if got := l.Answers("thresholds", s, 0, sensorFn, getThresholds, limitedSensor); !slices.Equal(got, want) {
			t.Errorf("%s: the thresholds are % x, want % x", what, got, want)
		}
	}
	wantLimits("as the hardware states them", 0x30, 0, 0, 0, 0, 180, 210)
	for _, c := range []struct {
		text   string
		status uint8
	}{
		{"89.9", inRange}, // which rounds to the raw value of 90
		{"90", 0xc0 | 1<<4},
		{"105", 0xc0 | 1<<4 | 1<<5},
		{"87.1", 0xc0 | 1<<4},
		{"86.9", inRange}, // which rounds to the raw value of 87
	} {
		signalHeld(t, r, "gpu1.temp0", c.text)
		l.wantStatus("at "+c.text, s, limitedSensor, c.status)
	}
}

// The thresholds of a limit whose number the capture has are that number.
func TestIPMILimitCaptured(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits",
		machines.Replace("platforms/limits/hardware.yaml", "upper-critical: 90", "upper-critical: captured")))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	if got := l.Answers("thresholds", s, 0, sensorFn, getThresholds, limitedSensor); len(got) != 7 || got[5] != 180 {
		t.Errorf("the thresholds are % x, want the critical one at the raw value of 90", got)
	}
}

// A client of IPMI changes the thresholds and the hysteresis that the record lets it, and every surface tells by what the bytes
// stand for. A number that Redfish is given reads over IPMI as the nearest that a byte has.
func TestIPMISetsThresholds(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	reads := func(what string, command uint8, data []byte, want ...byte) {
		t.Helper()
		if got := l.Answers(what, s, 0, sensorFn, command, data...); !slices.Equal(got, want) {
			t.Errorf("%s: it reads % x, want % x", what, got, want)
		}
	}
	thresholds := func(what string, critical, fatal byte) {
		t.Helper()
		reads(what, getThresholds, []byte{limitedSensor}, 0x30, 0, 0, 0, 0, critical, fatal)
	}
	shown := func(what, want string) {
		t.Helper()
		if got := string(r.Fetch(t, "GET", limitsSensor).Body); !strings.Contains(got, want) {
			t.Errorf("%s: the sensor is %s, want %s", what, got, want)
		}
	}
	record := l.Answers("the record", s, 0, 0x0a, 0x23, 0, 0, 1, 0, 0, 0xff)

	signalHeld(t, r, "gpu1.temp0", "88")
	l.Answers("a set", s, 0, sensorFn, 0x26, limitedSensor, 0x10, 1, 2, 3, 4, 171, 6)
	thresholds("after a set", 171, 210)
	l.wantStatus("past the one that is set", s, limitedSensor, 0xc0|1<<4)
	shown("after a set", `"Reading":85.5`)
	l.Answers("a hysteresis", s, 0, sensorFn, 0x24, limitedSensor, 0xff, 10, 0)
	reads("after a hysteresis", 0x25, []byte{limitedSensor, 0xff}, 10, 6) // it has no lower one to hold the other
	shown("after a hysteresis", `"HysteresisReading":-5`)                 // as the capture has it, below its threshold
	signalHeld(t, r, "gpu1.temp0", "81")
	l.wantStatus("within the hysteresis that is set", s, limitedSensor, 0xc0|1<<4)
	for name, data := range map[string][]byte{"out of order": {limitedSensor, 0x10, 0, 0, 0, 0, 211, 0},
		"one that the sensor lacks": {limitedSensor, 0x08, 0, 0, 0, 100, 0, 0}} {
		l.Answers(name, s, 0xcc, sensorFn, 0x26, data...)
	}
	l.Answers("a sensor that is only read", s, 0xcd, sensorFn, 0x26, limitedSensor+1, 0x10, 0, 0, 0, 0, 171, 0)
	thresholds("after what is refused", 171, 210)
	if got := l.Answers("the record", s, 0, 0x0a, 0x23, 0, 0, 1, 0, 0, 0xff); !slices.Equal(got, record) {
		t.Errorf("the record is % x, want it as it was, % x", got, record)
	}

	const limits = "/admin/v1/limits"
	adminWant(t, r.n, 204, "POST", limits+"/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85.7"}`)
	thresholds("between two bytes", 171, 210)
	adminWant(t, r.n, 409, "POST", limits+"/set", `{"signal":"gpu1.temp0","limit":"upper-fatal","number":"127.6"}`)
	if got := r.Fetch(t, "PATCH", limitsSensor, `{"Thresholds":{"UpperCritical":{"Reading":null}}}`); got.Status >= 300 {
		t.Fatalf("a PATCH of none is answered %d, %s", got.Status, got.Body)
	}
	reads("one taken out", getThresholds, []byte{limitedSensor}, 0x20, 0, 0, 0, 0, 0, 210)
	adminWant(t, r.n, 204, "POST", limits+"/clear", `{"signal":"gpu1.temp0"}`)
	thresholds("given back", 180, 210)
	reads("given back", 0x25, []byte{limitedSensor, 0xff}, 6, 6)
}
