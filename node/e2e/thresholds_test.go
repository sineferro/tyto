// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

const (
	limitsHardware = "platforms/limits/hardware.yaml"
	limitsSet      = "platforms/limits/controllers/bmc/L1.yaml"
	limitsCapture  = "machines/limits.yaml"

	setThresholds = 0x26
	setHysteresis = 0x24
	getHysteresis = 0x25
)

// thresholdsShown are the critical threshold of the first GPU's sensor and its hysteresis, as its body has them.
func thresholdsShown(t *testing.T, r *replay) string {
	t.Helper()
	var got struct {
		Thresholds struct {
			UpperCritical struct{ Reading, HysteresisReading json.RawMessage }
		}
	}
	body := r.Fetch(t, "GET", limitsSensor).Body
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("the sensor is no JSON, %v:\n%s", err, body)
	}
	is := got.Thresholds.UpperCritical
	return string(is.Reading) + " " + string(is.HysteresisReading)
}

func limitGiven(t *testing.T, r *replay, status int, limit, number string) string {
	t.Helper()
	return adminWant(t, r.n, status, "POST", "/admin/v1/limits/set",
		fmt.Sprintf(`{"signal":"gpu1.temp0","limit":%q,"number":%q}`, limit, number))
}

// However a number is written, every surface shows it in one form, which is JSON.
func TestThresholdWrittenAnyhow(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	for _, c := range []struct{ limit, number, shown, held string }{
		{"upper-critical", "085", "85 -3", `"number":"85","hysteresis":"3"`},
		{"upper-hysteresis", "05", "85 -5", `"number":"85","hysteresis":"5"`},
		{"upper-critical", "85.50", "85.5 -5", `"number":"85.5","hysteresis":"5"`},
		{"upper-hysteresis", "-0", "85.5 0", `"number":"85.5","hysteresis":"0"`},
	} {
		limitGiven(t, r, 204, c.limit, c.number)
		if got := thresholdsShown(t, r); got != c.shown {
			t.Errorf("%s of %s: Redfish shows %s, want %s", c.limit, c.number, got, c.shown)
		}
		got := adminWant(t, r.n, 200, "GET", "/admin/v1/alarms/gpu1.temp0.upper-critical", "")
		if !strings.Contains(got, c.held) {
			t.Errorf("%s of %s: the limit is %s, want %s", c.limit, c.number, got, c.held)
		}
	}
}

// Which way a changed hysteresis goes is its side's to say, whatever the capture has.
func TestHysteresisSide(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits", machines.Replace(limitsCapture, "HysteresisReading: -3", "HysteresisReading: 0")))
	if got := thresholdsShown(t, r); got != "90 0" {
		t.Errorf("unchanged it shows %s, want what the capture has", got)
	}
	limitGiven(t, r, 204, "upper-hysteresis", "5")
	if got := thresholdsShown(t, r); got != "90 -5" {
		t.Errorf("changed it shows %s, want it below the threshold", got)
	}
}

// A hysteresis that the sensor's record cannot hold, or that no reading would be back by, is refused by every surface alike.
func TestHysteresisRefused(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	for _, wide := range []string{"300", "90"} {
		got := r.Fetch(t, "PATCH", limitsSensor, `{"Thresholds":{"UpperCritical":{"HysteresisReading":-`+wide+`}}}`)
		if got.Status != 400 || !strings.Contains(string(got.Body), "HysteresisReading") {
			t.Errorf("a PATCH of %s is answered %d, %s", wide, got.Status, got.Body)
		}
		if got := limitGiven(t, r, 409, "upper-hysteresis", wide); !strings.Contains(got, `"limit-range"`) {
			t.Errorf("limits-set of %s is refused with %s", wide, got)
		}
	}
	l.Answers("the widest byte", s, 0xcc, sensorFn, setHysteresis, limitedSensor, 0xff, 0xff, 0xff)
	if got := thresholdsShown(t, r); got != "90 -3" {
		t.Errorf("after what is refused the sensor shows %s", got)
	}
	limitGiven(t, r, 204, "upper-hysteresis", "89.5")
	if got := l.Answers("hysteresis", s, 0, sensorFn, getHysteresis, limitedSensor, 0xff); got[0] != 179 {
		t.Errorf("over IPMI the hysteresis is % x, want that of 89.5", got)
	}
}

// A client writes back what it read, where the metal's own number is past what the sensor can tell. What is refused is named.
func TestThresholdsWrittenBack(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits", machines.Replace(limitsHardware, "upper-fatal: 105", "upper-fatal: 130"),
		machines.Replace(limitsCapture, "-3}, UpperFatal: {Reading: 105}", "-3}, UpperFatal: {Reading: 130}"),
		machines.Replace(limitsCapture, "90}, UpperFatal: {Reading: 105}", "90}, UpperFatal: {Reading: 130}")))
	patch := func(critical, fatal string) (int, string) {
		got := r.Fetch(t, "PATCH", limitsSensor, fmt.Sprintf(
			`{"Thresholds":{"UpperCritical":{"Reading":%s},"UpperFatal":{"Reading":%s}}}`, critical, fatal))
		return got.Status, string(got.Body)
	}
	if status, body := patch("85", "130"); status/100 != 2 {
		t.Errorf("the metal's own number is answered %d, %s", status, body)
	}
	limitGiven(t, r, 204, "upper-fatal", "130")
	if got := thresholdsShown(t, r); got != "85 -3" {
		t.Errorf("the sensor shows %s, want the number beside it changed", got)
	}
	if status, body := patch("86", "131"); status != 400 || !strings.Contains(body, "131") || strings.Contains(body, "86") {
		t.Errorf("past the range it is answered %d, %s, want 131 named", status, body)
	}
	if status, body := patch("84", "80"); status != 400 || strings.Contains(body, "84") {
		t.Errorf("out of order it is answered %d, %s, want 80 named", status, body)
	}
}

// A threshold that a client takes out is shown as none, and what stood by it is over in the words of the number that it had.
func TestThresholdTakenOut(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	signalHeld(t, r, "gpu1.temp0", "95")
	wantPatched(t, r, limitsSensor, `{"Thresholds":{"UpperCritical":{"Reading":null}}}`)
	if got := thresholdsShown(t, r); got != "null -3" {
		t.Errorf("the sensor shows %s, want no threshold", got)
	}
	own := alarmsAt(t, r, limitsOwn)
	if len(own) != 2 || own[1].Message != "GPU1 is cool again. Reading=95.000000 Threshold=90.000000." {
		t.Errorf("the log is %+v, want the end told with the number that was taken out", own)
	}
}

// Set Sensor Hysteresis has the positive byte be of the upper thresholds and the negative one of the lower.
func TestIPMISetsBothHystereses(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits",
		machines.Replace(limitsHardware, "upper-critical: 90,", "lower-critical: 20, upper-critical: 90,"),
		machines.Replace(limitsSet, "readingMask: 0x3030", "readingMask: 0x3232"),
		machines.Replace(limitsSet, "readingMask: 0x30,", "readingMask: 0x32,")))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	reads := func(want ...byte) {
		t.Helper()
		if got := l.Answers("hysteresis", s, 0, sensorFn, getHysteresis, limitedSensor, 0xff); !slices.Equal(got, want) {
			t.Errorf("the hysteresis is % x, want % x", got, want)
		}
	}
	reads(6, 6)
	l.Answers("a hysteresis", s, 0, sensorFn, setHysteresis, limitedSensor, 0xff, 10, 20)
	reads(10, 20)
	for _, c := range []struct {
		text   string
		status uint8
	}{{"20", 0xc0 | 1<<1}, {"30", 0xc0 | 1<<1}, {"30.5", inRange}, {"90", 0xc0 | 1<<4}, {"85", 0xc0 | 1<<4}, {"84.5", inRange}} {
		signalHeld(t, r, "gpu1.temp0", c.text)
		l.wantStatus("at "+c.text, s, limitedSensor, c.status)
	}
}

// Nothing that a client of IPMI sets trips the protection or the throttle of the hardware, nor keeps either from doing its work.
func TestIPMISetsNoProtection(t *testing.T) {
	const on, off, full, throttled = "On", "Off", "700", "300"
	for _, c := range []struct {
		name     string
		command  uint8
		data     []byte
		readings []string
		status   uint8 // of the sensor at the last reading
		power    string
		draws    string
	}{
		{"thresholds above every reading, at the metal's fatal one", setThresholds, []byte{0x30, 0, 0, 0, 0, 0xfe, 0xff},
			[]string{"110"}, 0, off, ""},
		{"thresholds above every reading, at the metal's critical one", setThresholds, []byte{0x30, 0, 0, 0, 0, 0xfe, 0xff},
			[]string{"95"}, inRange, on, throttled},
		{"thresholds below the reading", setThresholds, []byte{0x30, 0, 0, 0, 0, 40, 60},
			[]string{"61"}, 0xc0 | 1<<4 | 1<<5, on, full},
		{"no hysteresis, within the metal's", setHysteresis, []byte{0xff, 0, 0}, []string{"95", "88"}, inRange, on, throttled},
		{"a wide hysteresis, back by more than the metal's", setHysteresis, []byte{0xff, 100, 100}, []string{"95", "60"},
			0xc0 | 1<<4, on, full},
		{"no hysteresis, at the metal's fatal one", setHysteresis, []byte{0xff, 0, 0}, []string{"110"}, 0, off, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "limits"))
			l := lanOf(t, r)
			s := l.As(replayAccount, ipmi.PrivilegeOperator)
			l.Answers("the set", s, 0, sensorFn, c.command, append([]byte{limitedSensor}, c.data...)...)
			for _, reading := range c.readings {
				signalHeld(t, r, "gpu1.temp0", reading)
				r.clk.Advance(2 * time.Second)
			}
			var system struct{ PowerState string }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSystem).Body, &system))
			if system.PowerState != c.power {
				t.Errorf("the system is %s, want %s", system.PowerState, c.power)
			}
			if c.draws == "" {
				return
			}
			l.wantStatus("at the last reading", s, limitedSensor, c.status)
			var power struct{ Reading json.Number }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", "/redfish/v1/Chassis/1/Sensors/GPU1_Power").Body, &power))
			if string(power.Reading) != c.draws {
				t.Errorf("the GPU draws %s, want %s", power.Reading, c.draws)
			}
		})
	}
}

// A client of IPMI reads and sets thresholds and hystereses while the machine changes, which only a run for races can tell.
func TestIPMIThresholdsBesideChanges(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	l := lanOf(t, r)
	s := l.As(replayAccount, ipmi.PrivilegeOperator)
	var changes sync.WaitGroup
	changes.Go(func() {
		for i := range 100 {
			for path, body := range map[string]string{
				"limits/set":   fmt.Sprintf(`{"signal":"gpu1.temp0","limit":"upper-critical","number":"%d"}`, 85+i%2),
				"machine/hold": fmt.Sprintf(`{"signal":"gpu1.temp0","value":"%d"}`, 84+i%3)} {
				if status, got := adminSend(t, r.n, "POST", "/admin/v1/"+path, body); status != 204 {
					t.Errorf("%s of %s is answered %d, %s", path, body, status, got)
				}
			}
		}
	})
	for i := range byte(50) {
		l.Answers("thresholds", s, 0, sensorFn, getThresholds, limitedSensor)
		l.Answers("hysteresis", s, 0, sensorFn, getHysteresis, limitedSensor, 0xff)
		l.Answers("a set of thresholds", s, 0, sensorFn, setThresholds, limitedSensor, 0x20, 0, 0, 0, 0, 0, 200+i%2)
		l.Answers("a set of a hysteresis", s, 0, sensorFn, setHysteresis, limitedSensor, 0xff, 6+i%2, 0)
	}
	changes.Wait()
}
