// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/testing/machines"
)

// recordSettable is the counted machine, whose card's record lets a client set both. Its signals have no limits in the
// hardware: the thresholds of its records are the limits.
var recordSettable = []machines.Change{
	machines.Replace(countedSet, "capabilities: {thresholdAccess: 1, hysteresisSupport: 1},",
		"capabilities: {thresholdAccess: 2, hysteresisSupport: 2},"),
	machines.Replace(countedSet, "readingMask: 0x18,", "readingMask: 0x1818,"),
}

const cardLimit = "/admin/v1/alarms/card1.temp0.upper-caution"

type recordRig struct {
	r *replay
	l *lan
}

func recorded(t *testing.T, changes ...machines.Change) recordRig {
	t.Helper()
	r := modelServed(t, levelRig(t, "counted", append(slices.Clone(recordSettable), changes...)...))
	return recordRig{r, lanOf(t, r)}
}

func (w recordRig) asks(t *testing.T, what string, code, command uint8, data ...byte) []byte {
	t.Helper()
	return w.l.Answers(what, w.l.As(replayAccount, ipmi.PrivilegeOperator), code, sensorFn, command, data...)
}

// reads are the thresholds and the hysteresis of the card's sensor.
func (w recordRig) reads(t *testing.T, what string, thresholds, hysteresis []byte) {
	t.Helper()
	if got := w.asks(t, what, 0, getThresholds, cardTemp); !slices.Equal(got, thresholds) {
		t.Errorf("%s: the thresholds are % x, want % x", what, got, thresholds)
	}
	if got := w.asks(t, what, 0, getHysteresis, cardTemp, 0xff); !slices.Equal(got, hysteresis) {
		t.Errorf("%s: the hysteresis is % x, want % x", what, got, hysteresis)
	}
}

func (w recordRig) held(t *testing.T, sensor uint8, at []heldAt) {
	t.Helper()
	signal := "card1.temp0"
	if sensor == inletTemp {
		signal = "chassis.inlet0"
	}
	for _, c := range at {
		signalHeld(t, w.r, signal, c.value)
		w.l.wantStatus("held at "+c.value, w.l.As(replayAccount, ipmi.PrivilegeOperator), sensor, c.status)
	}
}

type heldAt struct {
	value  string
	status uint8
}

// A threshold that stands in a record alone is a limit like any other: IPMI and the operator set it, refuse what they refuse of
// another, and list it.
func TestIPMIRecordLimits(t *testing.T) {
	w := recorded(t)
	asStated := []byte{0x18, 0, 0, 0, 90, 100, 0}
	w.reads(t, "as the record states them", asStated, []byte{4, 4})
	listed := func(what string, want string) {
		t.Helper()
		if got := adminWant(t, w.r.n, 200, "GET", cardLimit, ""); !strings.Contains(got, want) {
			t.Errorf("%s: the list has %s, want %s", what, got, want)
		}
	}
	listed("at first", `"limit":{"number":"45","hysteresis":"2"}`)
	w.asks(t, "a threshold", 0, setThresholds, cardTemp, 0x08, 0, 0, 0, 80, 0, 0)
	w.asks(t, "a hysteresis", 0, setHysteresis, cardTemp, 0xff, 10, 10)
	w.reads(t, "set", []byte{0x18, 0, 0, 0, 80, 100, 0}, []byte{10, 4}) // it has no lower one to hold the other
	listed("set", `"limit":{"number":"40","hysteresis":"5","metal":"45"},"changed":true`)
	w.held(t, cardTemp, []heldAt{{"30", inRange}, {"39.5", inRange}, {"40", upperNonCritical},
		{"35", upperNonCritical}, {"34.5", inRange}})
	w.asks(t, "out of order", 0xc9, setThresholds, cardTemp, 0x08, 0, 0, 0, 101, 0, 0)
	const limits = "/admin/v1/limits"
	set := func(status int, number, want string) {
		t.Helper()
		got := adminWant(t, w.r.n, status, "POST", limits+"/set",
			`{"signal":"card1.temp0","limit":"upper-caution","number":"`+number+`"}`)
		if !strings.Contains(got, want) {
			t.Errorf("a set of %s is answered %s, want %s", number, got, want)
		}
	}
	set(409, "51", "limit-order")
	set(409, "-1", "limit-range")
	adminWant(t, w.r.n, 400, "POST", limits+"/set", `{"signal":"card1.temp0","limit":"upper-fatal","number":"60"}`)
	set(204, "47.5", "")
	w.reads(t, "set by the operator", []byte{0x18, 0, 0, 0, 95, 100, 0}, []byte{10, 4})
	adminWant(t, w.r.n, 204, "POST", limits+"/clear", `{"signal":"card1.temp0"}`)
	w.reads(t, "given back", asStated, []byte{4, 4})
	adminWant(t, w.r.n, 400, "POST", "/admin/v1/alarms/enable", `{"name":"card1.temp0.upper-caution","enabled":false}`)
}

// The upper thresholds let go by the record's positive hysteresis and the lower ones by its negative one.
func TestIPMIRecordHystereses(t *testing.T) {
	w := recorded(t, machines.Replace(countedSet, "negativeHysteresis: 4", "negativeHysteresis: 10"),
		machines.Replace(countedSet, "deassertionMask: 0x3000,", "assertionMask: 0x1000, deassertionMask: 0x3000,"),
		machines.Replace(countedSet, "upperNonCritical: 90,", "lowerNonCritical: 40, upperNonCritical: 90,"),
		machines.Replace(countedSet, "readingMask: 0x1818,", "readingMask: 0x1919,"))
	w.reads(t, "as stated", []byte{0x19, 40, 0, 0, 90, 100, 0}, []byte{4, 10})
	at := []heldAt{{"45", upperNonCritical}, {"43", upperNonCritical}, {"42.5", inRange}, {"20", lowerNonCritical},
		{"25", lowerNonCritical}, {"25.5", inRange}}
	w.held(t, cardTemp, at)
	w.asks(t, "a hysteresis", 0, setHysteresis, cardTemp, 0xff, 10, 2)
	w.reads(t, "set", []byte{0x19, 40, 0, 0, 90, 100, 0}, []byte{10, 2})
	w.held(t, cardTemp, []heldAt{{"45", upperNonCritical}, {"40", upperNonCritical}, {"39.5", inRange},
		{"20", lowerNonCritical}, {"21", lowerNonCritical}, {"21.5", inRange}})
}

// A record whose raw values fall as the reading rises has its upper thresholds be passed by a falling reading.
func TestIPMIRecordFalls(t *testing.T) {
	w := recorded(t, machines.Replace(countedSet, "m: 5, resultExponent: -1", "m: -5, b: 100, bExponent: 1, resultExponent: -1"))
	w.held(t, cardTemp, []heldAt{{"70", inRange}, {"56", inRange}, {"55", upperNonCritical}, {"50", upperCritical},
		{"57", upperNonCritical}, {"57.5", inRange}})
	const limits = "/admin/v1/limits/set"
	set := func(status int, number string) {
		t.Helper()
		adminWant(t, w.r.n, status, "POST", limits,
			`{"signal":"card1.temp0","limit":"upper-caution","number":"`+number+`"}`)
	}
	set(409, "49")
	// Past a hysteresis of 45 degrees no reading that the record can tell is back from 55.
	for status, number := range map[int]string{409: "50", 204: "40"} {
		adminWant(t, w.r.n, status, "POST", limits, `{"signal":"card1.temp0","limit":"upper-hysteresis","number":"`+number+`"}`)
	}
	adminWant(t, w.r.n, 204, "POST", limits, `{"signal":"card1.temp0","limit":"upper-hysteresis","number":"2"}`)
	set(204, "60")
	w.reads(t, "set", []byte{0x18, 0, 0, 0, 80, 100, 0}, []byte{4, 4})
	w.held(t, cardTemp, []heldAt{{"70", inRange}, {"60.5", inRange}, {"60", upperNonCritical},
		{"62", upperNonCritical}, {"62.5", inRange}})
}

// What a client set is kept over a reset, a crash and a snapshot, as is what is past; a platform that keeps nothing without
// power forgets it at a reset.
func TestIPMIRecordLimitsKept(t *testing.T) {
	changed, first := []byte{0x18, 0, 0, 0, 80, 100, 0}, []byte{0x18, 0, 0, 0, 90, 100, 0}
	for _, c := range []struct {
		name      string
		changes   []machines.Change
		forgotten bool
	}{
		{"kept", nil, false},
		{"volatile", []machines.Change{machines.Replace("platforms/counted/hardware.yaml", "signals:\n",
			"thresholds: {volatile: true}\nsignals:\n")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := recorded(t, c.changes...)
			w.asks(t, "a threshold", 0, setThresholds, cardTemp, 0x08, 0, 0, 0, 80, 0, 0)
			w.held(t, cardTemp, []heldAt{{"40", upperNonCritical}, {"39", upperNonCritical}})
			snap := snapshotOf(t, w.r.n)
			bmcReset(t, w.r.n)
			bmcBooted(t, w.r)
			w.l = lanOf(t, w.r)
			want, status := changed, uint8(upperNonCritical)
			if c.forgotten {
				want, status = first, inRange
			}
			w.reads(t, "after a reset", want, []byte{4, 4})
			w.l.wantStatus("after a reset", w.l.As(replayAccount, ipmi.PrivilegeOperator), cardTemp, status)
			signalHeld(t, w.r, "card1.temp0", "30")
			adminWant(t, w.r.n, 204, "POST", "/admin/v1/restore", snap)
			w.reads(t, "restored", changed, []byte{4, 4})
			w.l.wantStatus("restored", w.l.As(replayAccount, ipmi.PrivilegeOperator), cardTemp, upperNonCritical)
		})
	}
}

// A record with no hysteresis has its limits with none, which the operator may give them all the same.
func TestIPMIRecordNoHysteresis(t *testing.T) {
	w := recorded(t)
	const inlet = "/admin/v1/alarms/chassis.inlet0.lower-caution"
	if got := adminWant(t, w.r.n, 200, "GET", inlet, ""); !strings.Contains(got, `"limit":{"number":"-7.9"}`) {
		t.Errorf("the limit is listed as %s, want its number alone", got)
	}
	adminWant(t, w.r.n, 204, "POST", "/admin/v1/limits/set",
		`{"signal":"chassis.inlet0","limit":"lower-hysteresis","number":"2"}`)
	w.held(t, inletTemp, []heldAt{{"-8", lowerNonCritical}, {"-6", lowerNonCritical}, {"-5", inRange}})
}

// What a record reads and compares with none of its masks is read as before once another threshold is set.
func TestIPMIRecordUncompared(t *testing.T) {
	w := recorded(t, machines.Replace(countedSet, "upperNonCritical: 90,", "lowerCritical: 7, upperNonCritical: 90,"),
		machines.Replace(countedSet, "readingMask: 0x1818,", "readingMask: 0x181a,"))
	w.asks(t, "a threshold", 0, setThresholds, cardTemp, 0x08, 0, 0, 0, 80, 0, 0)
	w.reads(t, "set", []byte{0x1a, 0, 7, 0, 80, 100, 0}, []byte{4, 4})
}

// Where the raw values of a record are unevenly far apart, no hysteresis can be told in them, so that none is taken.
func TestIPMIRecordUneven(t *testing.T) {
	w := recorded(t, machines.Replace(countedSet, "m: 5, resultExponent: -1", "m: 5, resultExponent: -1, linearization: 8"))
	got := adminWant(t, w.r.n, 409, "POST", "/admin/v1/limits/set",
		`{"signal":"card1.temp0","limit":"upper-hysteresis","number":"1"}`)
	if !strings.Contains(got, "limit-range") {
		t.Errorf("a hysteresis is answered %s, want limit-range", got)
	}
}

// A record may state thresholds that are out of order: they are had all the same, and can be given back.
func TestIPMIRecordDisordered(t *testing.T) {
	w := recorded(t, machines.Replace(countedSet, "upperNonCritical: 90,", "upperNonCritical: 110,"))
	w.asks(t, "a threshold that puts them in order", 0, setThresholds, cardTemp, 0x10, 0, 0, 0, 0, 120, 0)
	adminWant(t, w.r.n, 204, "POST", "/admin/v1/limits/clear", `{"signal":"card1.temp0"}`)
	w.reads(t, "given back", []byte{0x18, 0, 0, 0, 110, 100, 0}, []byte{4, 4})
}
