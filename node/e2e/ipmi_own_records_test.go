// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

const otherTemp = 0x32

// otherCard is a second record of the card's temperature, number 0x32, which compares it otherwise than the first: 43 and 48
// degrees above, each let go 4 degrees below, and 20 below, let go 5 above. Its access says that a client sets it.
const otherCard = "    - id: 0x0011\n      full:\n        {owner: 0x20, number: 0x32, type: 1, eventType: 1, " +
	"capabilities: {thresholdAccess: 2, hysteresisSupport: 2},\n        assertionMask: 0x1000, deassertionMask: 0x3000, " +
	"readingMask: 0x1919, positiveHysteresis: 8, negativeHysteresis: 10, m: 5,\n        resultExponent: -1, maximum: 255, " +
	"thresholds: {lowerNonCritical: 40, upperNonCritical: 86, upperCritical: 96}}\n" +
	"      reading: {source: \"q:card1.temp0\"}\n    - id: 0x0020\n"

var twoRecords = machines.Replace(countedSet, "    - id: 0x0020\n", otherCard)

// walked holds the card's temperature at each value in turn, and gives the comparison status of each sensor there.
func walked(t *testing.T, w recordRig, sensors []uint8, values ...string) string {
	t.Helper()
	var out []string
	for _, v := range values {
		signalHeld(t, w.r, "card1.temp0", v)
		s := w.l.As(replayAccount, ipmi.PrivilegeOperator)
		at := v + ":"
		for _, n := range sensors {
			at += fmt.Sprintf(" %02x", w.l.reading(s, n)[2])
		}
		out = append(out, at)
	}
	return strings.Join(out, ", ")
}

// Two records that compare one signal differently are each judged by their own thresholds and hystereses.
func TestIPMIRecordsApart(t *testing.T) {
	w := recorded(t, twoRecords)
	got := walked(t, w, []uint8{cardTemp, otherTemp}, "30", "43", "45", "43.5", "40", "39.5", "38.5", "48", "50", "48.5", "47",
		"44.5", "44", "20", "24", "25", "25.5")
	const want = "30: c0 c0, 43: c0 c8, 45: c8 c8, 43.5: c8 c8, 40: c0 c8, 39.5: c0 c8, 38.5: c0 c0, " +
		"48: c8 d8, 50: d8 d8, 48.5: d8 d8, 47: c8 d8, 44.5: c8 d8, 44: c8 d8, 20: c0 c1, 24: c0 c1, 25: c0 c1, 25.5: c0 c0"
	if got != want {
		t.Errorf("the statuses are\n%s\nwant\n%s", got, want)
	}
}

// The first of the records gives the signal its limits. The other is read as it states and takes no set, whatever is set of the
// first.
func TestIPMIRecordsApartSet(t *testing.T) {
	w := recorded(t, twoRecords)
	s := w.l.As(replayAccount, ipmi.PrivilegeOperator)
	w.asks(t, "a threshold of the other", 0xc9, setThresholds, otherTemp, 0x08, 0, 0, 0, 80, 0, 0)
	w.asks(t, "a hysteresis of the other", 0xc9, setHysteresis, otherTemp, 0xff, 2, 2)
	w.asks(t, "a threshold of the first", 0, setThresholds, cardTemp, 0x08, 0, 0, 0, 80, 0, 0)
	got := w.l.Answers("the other's thresholds", s, 0, sensorFn, getThresholds, otherTemp)
	if want := []byte{0x19, 40, 0, 0, 86, 96, 0}; !slices.Equal(got, want) {
		t.Errorf("the other record's thresholds are % x, want % x", got, want)
	}
	if got := walked(t, w, []uint8{cardTemp, otherTemp}, "41"); got != "41: c8 c0" {
		t.Errorf("at %s, want the first past what was set and the other not", got)
	}
	adminWant(t, w.r.n, 404, "GET", "/admin/v1/alarms/card1.temp0.lower-caution", "")
	adminWant(t, w.r.n, 400, "POST", "/admin/v1/limits/set", `{"signal":"card1.temp0","limit":"lower-caution","number":"21"}`)
}

// What such a record was past, by which its hystereses go, is not kept over a reset of the controller or a restore.
func TestIPMIRecordsApartForget(t *testing.T) {
	for name, forget := range map[string]func(*testing.T, *recordRig, string){
		"a reset": func(t *testing.T, w *recordRig, _ string) {
			bmcReset(t, w.r.n)
			bmcBooted(t, w.r)
			w.l = lanOf(t, w.r)
		},
		"a restore": func(t *testing.T, w *recordRig, snap string) {
			adminWant(t, w.r.n, 204, "POST", "/admin/v1/restore", snap)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := recorded(t, twoRecords)
			signalHeld(t, w.r, "card1.temp0", "40")
			snap := snapshotOf(t, w.r.n)
			if got := walked(t, w, []uint8{otherTemp}, "45", "40"); got != "45: c8, 40: c8" {
				t.Fatalf("before, %s, want it held past", got)
			}
			forget(t, &w, snap)
			w.l.wantStatus("after", w.l.As(replayAccount, ipmi.PrivilegeOperator), otherTemp, inRange)
		})
	}
}

// A record that cannot give its signal limits does not stop the node: it is judged as it states, with its hystereses, and
// takes no set.
func TestIPMIRecordWithoutLimits(t *testing.T) {
	for _, c := range []struct {
		name   string
		change machines.Change
		sensor uint8
		walk   []string
		want   string
	}{
		{"after one that differs", twoRecords, otherTemp, []string{"43", "40", "38.5"}, "43: c8, 40: c8, 38.5: c0"},
		{"beside a signal with the name of a limit", machines.Replace("platforms/counted/hardware.yaml", "signals:\n",
			"signals:\n  card1.temp0.upper-fatal: {from: 1}\n"), cardTemp,
			[]string{"45", "43", "42.5"}, "45: c8, 43: c8, 42.5: c0"},
		// The second threshold is 10 digits.
		{"with a threshold that is no number",
			machines.Replace(countedSet, "m: 5, resultExponent: -1", "m: 1, resultExponent: 7"),
			cardTemp, []string{"900000000", "860000000", "850000000"}, "900000000: c8, 860000000: c8, 850000000: c0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := recorded(t, c.change)
			if got := walked(t, w, []uint8{c.sensor}, c.walk...); got != c.want {
				t.Errorf("the statuses are %s, want %s", got, c.want)
			}
			w.asks(t, "a threshold", 0xc9, setThresholds, c.sensor, 0x08, 0, 0, 0, 80, 0, 0)
			if c.sensor == cardTemp {
				adminWant(t, w.r.n, 404, "GET", cardLimit, "")
			}
		})
	}
}

// A second record that compares the signal as the first does has the same limits.
func TestIPMIRecordsAlike(t *testing.T) {
	first := strings.NewReplacer("upperNonCritical: 86, upperCritical: 96", "upperNonCritical: 90, upperCritical: 100",
		"lowerNonCritical: 40, ", "", "positiveHysteresis: 8, negativeHysteresis: 10",
		"positiveHysteresis: 4, negativeHysteresis: 4",
		"0x1919", "0x1818", "assertionMask: 0x1000, ", "")
	w := recorded(t, machines.Replace(countedSet, "    - id: 0x0020\n", first.Replace(otherCard)))
	w.asks(t, "a threshold of the second", 0, setThresholds, otherTemp, 0x08, 0, 0, 0, 80, 0, 0)
	if got := walked(t, w, []uint8{cardTemp, otherTemp}, "41"); got != "41: c8 c8" {
		t.Errorf("at %s, want both past what was set", got)
	}
}

// A controller that believes other than its machine compares a record's thresholds as one that does not.
func TestIPMIRecordsDesynced(t *testing.T) {
	const hardware, set = "platforms/desync/hardware.yaml", "platforms/desync/controllers/bmc/L1.yaml"
	r := modelServed(t, levelRig(t, "desync",
		machines.Replace(hardware, "power:\n", "components: {card1: {kind: card}}\n"+
			"signals: {card1.temp0: {from: \"noise(40.0, 1.0)\", kind: temperature}}\npower:\n"),
		machines.Replace(hardware, "bmc: {power: host}", "bmc: {sensors: [\"card*.*\"], power: host}"),
		machines.Replace(set, "until: dc-cycle}", "until: dc-cycle, reports: asked}"),
		machines.Replace(set, "ipmi: {}\n", "ipmi:\n  sdr:\n    - id: 0x0010\n      full:\n        {owner: 0x20, number: 0x30, "+
			"type: 1, eventType: 1, deassertionMask: 0x3000, readingMask: 0x18, positiveHysteresis: 4, negativeHysteresis: 4,\n"+
			"        capabilities: {hysteresisSupport: 1}, m: 5, resultExponent: -1, maximum: 255, "+
			"thresholds: {upperNonCritical: 90, upperCritical: 100}}\n      reading: {source: \"q:card1.temp0\"}\n"+
			strings.TrimSuffix(otherCard, "    - id: 0x0020\n"))))
	w := recordRig{r, lanOf(t, r)}
	reordered := func(order string) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", theSystem, `{"Boot":{"BootOrder":`+order+`}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH of the boot order = %d %s", got.Status, got.Body)
		}
	}
	held := servedLiteral(t, r, theSystem, "/Boot/BootOrder")
	reordered(held)
	if code := armDesync(t, r, "boot-order"); code != 200 {
		t.Fatalf("arm = %d", code)
	}
	var order []string
	testkit.Must(t, json.Unmarshal([]byte(held), &order))
	slices.Reverse(order)
	other, _ := json.Marshal(order)
	reordered(string(other))
	if rep := desyncOf(t, r.n); len(rep) != 1 || len(rep[0].Differs) != 1 {
		t.Fatalf("status %+v, want a controller that believes another order", rep)
	}
	got := walked(t, w, []uint8{cardTemp, otherTemp}, "30", "45", "43.5", "40", "38.5")
	const want = "30: c0 c0, 45: c8 c8, 43.5: c8 c8, 40: c0 c8, 38.5: c0 c0"
	if got != want {
		t.Errorf("the statuses are %s, want %s", got, want)
	}
}
