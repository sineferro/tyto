// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

const (
	limitsSystem = "/redfish/v1/Systems/1"
	limitsGPU    = limitsSystem + "/Processors/GPU1"
	limitsSensor = "/redfish/v1/Chassis/1/Sensors/GPU1_Temp"
	limitsEvents = limitsSystem + "/LogServices/Events/Entries"
	limitsOwn    = "/redfish/v1/Managers/1/LogServices/Own/Entries"
)

// alarmEntry is what these tests read of an entry, and of the event of one.
type alarmEntry struct {
	Severity, Message, MessageID string
	MessageArgs                  []string
	Links                        alarmLinks
	SensorNumber                 int
	EntryCode                    string
}

type alarmLinks struct{ OriginOfCondition map[string]string }

func alarmsAt(t *testing.T, r *replay, path string) []alarmEntry {
	t.Helper()
	var c struct {
		Members []map[string]string
	}
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", path).Body, &c))
	out := make([]alarmEntry, len(c.Members))
	for i, m := range c.Members {
		testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", m["@odata.id"]).Body, &out[i]))
	}
	return out
}

// A signal that passes its limit is told on every surface, and so is its way back, across a snapshot too.
func TestLimitTold(t *testing.T) {
	d := newSink(t, accepting)
	took := takes(t, d)
	r := modelServed(t, levelRig(t, "limits"))
	l := lanOf(t, r)
	subscribe(t, r, d.URL, "")
	// A push still under way as the clock goes on by a minute has run out of time, and is sent again.
	sent := func(messages ...string) {
		t.Helper()
		for _, want := range messages {
			if got := deliveredOf(t, nodetest.Within(t, d.got)).Events[0].Message; got != want {
				t.Errorf("the destination was sent %q, want %q", got, want)
			}
			nodetest.Within(t, took)
		}
	}
	healths := func(when, sensor, gpu, system string) {
		t.Helper()
		for at, want := range map[string]string{limitsSensor: sensor, limitsGPU: gpu, limitsSystem: system} {
			var got struct {
				Status struct{ Health, HealthRollup string }
			}
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", at).Body, &got))
			if got := got.Status.Health + got.Status.HealthRollup; got != want {
				t.Errorf("%s: the health and the rollup at %s are %s, want %s", when, at, got, want)
			}
		}
	}
	logs := func(when string, events, own []alarmEntry) {
		t.Helper()
		if got := alarmsAt(t, r, limitsEvents); !reflect.DeepEqual(got, events) {
			t.Errorf("%s: the event log is\n%+v, want\n%+v", when, got, events)
		}
		if got := alarmsAt(t, r, limitsOwn); !reflect.DeepEqual(got, own) {
			t.Errorf("%s: the log of the firmware's own words is\n%+v, want\n%+v", when, got, own)
		}
	}
	of := func(origin string) alarmLinks { return alarmLinks{map[string]string{"@odata.id": origin}} }
	hot := alarmEntry{"Critical", "Sensor 'gpu1.temp0' reading of 95 (Cel) is above the 90 upper critical threshold.",
		"SensorEvent.1.2.ReadingAboveUpperCriticalThreshold", []string{"gpu1.temp0", "95", "Cel", "90"}, of(limitsSensor), 0x30,
		"Upper Critical - going high"}
	normal := alarmEntry{"OK", "Sensor 'gpu1.temp0' reading of 61 (Cel) is within normal operating range.",
		"SensorEvent.1.2.SensorReadingNormalRange", []string{"gpu1.temp0", "61", "Cel"}, of(limitsSensor), 0x30, "Deassert"}
	ownHot := alarmEntry{Severity: "Critical", Message: "GPU1 is too hot. Reading=95.000000 Threshold=90.000000.",
		Links: of(limitsGPU)}
	ownCool := alarmEntry{Severity: "OK", Message: "GPU1 is cool again. Reading=61.000000 Threshold=90.000000."}

	healths("at first", "OK", "OK", "OKOK")
	signalHeld(t, r, "gpu1.temp0", "95")
	at := r.clk.Now()
	healths("past the limit", "Critical", "Critical", "OKCritical")
	signalHeld(t, r, "gpu1.temp0", "96")
	signalHeld(t, r, "gpu1.temp0", "88") // within the hysteresis
	healths("back by less than the hysteresis", "Critical", "Critical", "OKCritical")
	logs("past the limit", []alarmEntry{hot}, []alarmEntry{ownHot})
	sent(hot.Message, ownHot.Message)
	snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	back := func(when string) {
		t.Helper()
		r.clk.Advance(time.Minute)
		signalHeld(t, r, "gpu1.temp0", "61")
		healths(when, "OK", "OK", "OKOK")
		logs(when, []alarmEntry{hot, normal}, []alarmEntry{ownHot, ownCool})
	}
	back("back")
	l.wantRecords("back", l.As(replayAccount, ipmi.PrivilegeOperator), datedRecord(1, at, "200004013001"+"59beb4"),
		datedRecord(2, at.Add(time.Minute), "200004013081"+"597ab4"))
	sent(normal.Message, ownCool.Message)

	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	healths("restored", "Critical", "Critical", "OKCritical")
	logs("restored", []alarmEntry{hot}, []alarmEntry{ownHot})
	back("back after the restore")

	signalHeld(t, r, "gpu2.temp0", "91")
	bmcReset(t, r.n)
	bmcBooted(t, r)
	stood := ownHot
	stood.Message, stood.Links = "GPU2 is too hot. Reading=91.000000 Threshold=90.000000.", of(limitsSystem+"/Processors/GPU2")
	if got := alarmsAt(t, r, limitsOwn); !reflect.DeepEqual(got, []alarmEntry{ownHot, ownCool, stood, stood}) {
		t.Errorf("after a reset the log of the firmware's own words is\n%+v, want what stands told again", got)
	}
	if got := alarmsAt(t, r, limitsEvents); len(got) != 3 {
		t.Errorf("after a reset the event log is\n%+v, want nothing added", got)
	}
}

// A limit that is given another number is told by that at once, by every log, until a factory reset.
func TestLimitChanged(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	const at = "/admin/v1/limits"
	limit := func(when, want string) {
		t.Helper()
		if got := adminWant(t, r.n, 200, "GET", "/admin/v1/alarms/gpu1.temp0.upper-critical", ""); !strings.Contains(got, want) {
			t.Errorf("%s the limit is\n%s, want\n%s", when, got, want)
		}
	}
	signalHeld(t, r, "gpu1.temp0", "88")
	adminWant(t, r.n, 204, "POST", at+"/set", `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85.5"}`)
	limit("changed", `"limit":{"number":"85.5","hysteresis":"3","metal":"90"},"changed":true,"parts":[{`+
		`"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":true`)
	const hot = "Sensor 'gpu1.temp0' reading of 88 (Cel) is above the 85.5 upper critical threshold."
	if got := alarmsAt(t, r, limitsEvents); len(got) != 1 || got[0].Message != hot {
		t.Errorf("below its reading the log is %+v, want %s", got, hot)
	}
	if got := alarmsAt(t, r, limitsOwn); len(got) != 1 || !strings.Contains(got[0].Message, "Threshold=85.500000") {
		t.Errorf("below its reading the log of the firmware's own words is %+v", got)
	}
	past := `{"signal":"gpu1.temp0","limit":"upper-critical","number":"106"}`
	if got := adminWant(t, r.n, 409, "POST", at+"/set", past); !strings.Contains(got, "limit-order") {
		t.Errorf("past the fatal one it is refused with %s", got)
	}
	bmcReset(t, r.n)
	bmcBooted(t, r)
	limit("after a reset", `"number":"85.5"`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
	bmcBooted(t, r)
	limit("after a factory reset", `"limit":{"number":"90","hysteresis":"3"},"parts":[{"key":"l:gpu1.temp0.upper-critical",`+
		`"owner":"gpu1","stands":false}]`)
}

// What stands in for the words of a firmware, and a limit that is invented, are listed as no more than that.
func TestLimitsProvisional(t *testing.T) {
	rows := modelServed(t, levelRig(t, "limits")).n.Validity().Source
	for _, name := range []string{"alarm gpu-hot", "alarm psu-out", "limit gpu-hot"} {
		if i := slices.IndexFunc(rows, func(s operator.Sourced) bool { return s.Name == name }); i < 0 ||
			rows[i].From != "provisional" {
			t.Errorf("the status does not list %s as provisional", name)
		}
	}
}

// A part whose limit turns its computer off has no power and so no reading, no limit and no health of one, and its sensor says
// so.
func TestLimitTurnsOff(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	signalHeld(t, r, "gpu1.temp0", "110")
	r.clk.Advance(2 * time.Second)
	var got struct {
		PowerState string
		Reading    *float64
		Status     struct{ State string }
	}
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSystem).Body, &got))
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSensor).Body, &got))
	if got.PowerState != "Off" || got.Reading != nil || got.Status.State != "UnavailableOffline" {
		t.Errorf("past the fatal limit the system and the sensor are %+v, want it off and the sensor without a reading", got)
	}
}

// Of a platform that says so, a part that is pulled while hot is hot on every surface until it is there again, past a reset of
// the controller too.
func TestLimitOfAPulledPart(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits", machines.Replace("platforms/limits/hardware.yaml", "alarms:\n",
		"faults: {keptReadings: [\"gpu*.temp0\"]}\nalarms:\n")))
	signalHeld(t, r, "gpu1.temp0", "95")
	operated(t, r.n, "remove", `{"component":"gpu1"}`)
	r.clk.Advance(time.Minute)
	bmcReset(t, r.n)
	bmcBooted(t, r)
	reading := func(when, want string) {
		t.Helper()
		var got struct {
			Reading json.Number
			Status  struct{ State, Health string }
		}
		testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSensor).Body, &got))
		if got := fmt.Sprint(got.Reading, " ", got.Status.State, " ", got.Status.Health); got != want {
			t.Errorf("%s: the sensor shows %s, want %s", when, got, want)
		}
	}
	reading("out", "95.0 Enabled Critical")
	if got := alarmsAt(t, r, limitsEvents); len(got) != 1 || got[0].Severity != "Critical" {
		t.Errorf("with the part out the event log is %+v, want what was told as it got hot", got)
	}
	operated(t, r.n, "release", `{"signal":"gpu1.temp0"}`)
	operated(t, r.n, "reseat", `{"component":"gpu1"}`)
	reading("back", "60.5 Enabled OK")
	if got := alarmsAt(t, r, limitsEvents); len(got) != 2 || got[1].Severity != "OK" ||
		!strings.Contains(got[1].Message, "of 60.5 (Cel)") {
		t.Errorf("with the part back the event log is %+v, want one entry of the reading that is back", got)
	}
}

// The presentation has the limits that give a sensor its health beside the place that shows it.
func TestLimitsPresented(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	var got operator.MachinePresentation
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET", "/admin/v1/machine/presentation", "")), &got))
	var keys []string
	for _, p := range got.Redfish {
		if p.Path == limitsSensor && p.Pointer == "/Status/Health" {
			keys = append(keys, p.Key)
		}
	}
	if want := []string{"l:gpu1.temp0.upper-critical", "l:gpu1.temp0.upper-fatal"}; !slices.Equal(keys, want) {
		t.Errorf("the health of the sensor is by %q, want %q", keys, want)
	}
}

// A capture whose healths the alarms do not give starts. What it shows worse stands as long as the node runs, what it shows
// better is not served, and the status tells of each.
func TestLimitsUnlikeTheCapture(t *testing.T) {
	const capture = "machines/limits.yaml"
	r := modelServed(t, levelRig(t, "limits",
		machines.Replace(capture, "PowerState: \"On\"\n      Status: {State: Enabled, Health: OK, HealthRollup: OK}",
			"PowerState: \"On\"\n      Status: {State: Enabled, Health: OK, HealthRollup: Warning}"),
		machines.Replace(capture,
			"HysteresisReading: -3}, UpperFatal: {Reading: 105}}\n      Status: {State: Enabled, Health: OK}",
			"HysteresisReading: -3}, UpperFatal: {Reading: 105}}\n      Status: {State: Enabled, Health: Warning}"),
		machines.Replace(capture, "Reading: 61.0\n", "Reading: 95.0\n")))
	const sensor2, gpu2 = "/redfish/v1/Chassis/1/Sensors/GPU2_Temp", limitsSystem + "/Processors/GPU2"
	healths := func(when string, want map[string]string) {
		t.Helper()
		for at, want := range want {
			var got struct {
				Status struct{ Health, HealthRollup string }
			}
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", at).Body, &got))
			if got := got.Status.Health + got.Status.HealthRollup; got != want {
				t.Errorf("%s: %s shows %s, want %s", when, at, got, want)
			}
		}
	}
	start := map[string]string{limitsSystem: "OKCritical", limitsSensor: "Warning", sensor2: "Critical", gpu2: "Critical"}
	healths("at the start", start)
	const at, set = "captured-health", "controllers/bmc/L1.yaml"
	var got []operator.Divergence
	for _, d := range r.n.Validity().Divergences {
		if d.Kind == at {
			got = append(got, d)
		}
	}
	if want := []operator.Divergence{
		{Kind: at, Where: set, What: "row 2 shows Warning of host, which is Critical at the start by the health of gpu2: " +
			"a node serves that"},
		{Kind: at, Where: set, What: "row 4 shows OK of gpu2, which is Critical at the start by the alarm gpu-hot: " +
			"a node serves that"},
		{Kind: at, Where: set, What: "row 6 shows Warning of gpu1.temp0, whose alarms give OK at the start: " +
			"a node keeps what is shown as a cause of its own"},
		{Kind: at, Where: set, What: "row 6 shows OK of gpu2.temp0, which is Critical at the start by the limits gpu-hot: " +
			"a node serves that"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the status tells of\n%+v, want\n%+v", got, want)
	}
	snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	signalHeld(t, r, "gpu1.temp0", "95")
	healths("hot", map[string]string{limitsSensor: "Critical"})
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	healths("restored", start)
	signalHeld(t, r, "gpu1.temp0", "50")
	signalHeld(t, r, "gpu2.temp0", "50")
	healths("cool", map[string]string{limitsSystem: "OKOK", limitsSensor: "Warning", sensor2: "OK", gpu2: "OK"})
}

// A platform's data can say what the public OpenBMC image for Catalina was seen to do as a part's temperature passed its limit
// and came back: one entry each way, in its own words with no message id, the health of the sensor alone, and an event stream
// that opens and says nothing of it.
func TestLimitOfASilentFirmware(t *testing.T) {
	const set, hardware = "platforms/limits/controllers/bmc/L1.yaml", "platforms/limits/hardware.yaml"
	const text, numbers = "PDB_P12V_FAN_TEMP_C critical high threshold %s.", " Reading={value:6} Threshold={limit:6}."
	r := modelServed(t, levelRig(t, "limits",
		machines.Replace(set, "      own:\n", "      own:\n        unsent: true\n"),
		machines.Replace(set, "GPU{i} is too hot."+numbers, fmt.Sprintf(text, "assert")+numbers),
		machines.Replace(set, "GPU{i} is cool again."+numbers, fmt.Sprintf(text, "deassert")+numbers),
		machines.Replace(set, "            origin: /redfish/v1/Systems/1/Processors/GPU{i}\n", ""),
		machines.Replace(hardware, "health: {of: \"gpu{i}\", is: critical},\n    log: [", "log: [")))
	s := streamAt(t, r, eventStream)
	nodetest.Within(t, s.open)
	healths := func(when, sensor string) {
		t.Helper()
		for place, want := range map[string]string{limitsSensor + "#Health": sensor, limitsGPU + "#Health": "OK",
			limitsSystem + "#Health": "OK", limitsSystem + "#HealthRollup": "OK"} {
			at, member, _ := strings.Cut(place, "#")
			var got struct{ Status map[string]string }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", at).Body, &got))
			if got.Status[member] != want {
				t.Errorf("%s: %s is %q, want %s", when, place, got.Status[member], want)
			}
		}
	}
	signalHeld(t, r, "gpu1.temp0", "91")
	signalHeld(t, r, "gpu1.temp0", "93")
	healths("past the limit", "Critical")
	signalHeld(t, r, "gpu1.temp0", "45")
	healths("back", "OK")
	for i, want := range []string{
		`"Severity":"Critical","Message":"PDB_P12V_FAN_TEMP_C critical high threshold assert. Reading=91.000000 ` +
			`Threshold=90.000000."}`,
		`"Severity":"OK","Message":"PDB_P12V_FAN_TEMP_C critical high threshold deassert. Reading=45.000000 ` +
			`Threshold=90.000000."}`,
	} {
		got := string(r.Fetch(t, "GET", fmt.Sprintf("%s/%d", limitsOwn, i+1)).Body)
		if !strings.HasSuffix(got, `"EntryType":"Event",`+want) {
			t.Errorf("entry %d is %s, want its end %s", i+1, got, want)
		}
	}
	if n := len(alarmsAt(t, r, limitsOwn)); n != 2 {
		t.Errorf("the log has %d entries, want one each way", n)
	}
	// The other log's events come alone, though each of this one's was appended before the next of those.
	for _, want := range []string{"ReadingAboveUpperCriticalThreshold", "SensorReadingNormalRange"} {
		if ev := nodetest.Within(t, s.events); !strings.Contains(ev, `"MessageId":"SensorEvent.1.2.`+want+`"`) {
			t.Errorf("the stream sent %.300q, want %s", ev, want)
		}
	}
}

// A reading that comes back past two limits at once is told of once, and one that is still past the other as past that.
func TestLimitsBackAtOnce(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	for _, c := range []struct {
		readings []string
		want     int // the entries of ways back
	}{{[]string{"110", "45"}, 1}, {[]string{"110", "95", "45"}, 2}} {
		before := len(alarmsAt(t, r, limitsEvents))
		for _, reading := range c.readings {
			signalHeld(t, r, "gpu1.temp0", reading)
		}
		got := alarmsAt(t, r, limitsEvents)[before:]
		if len(got) != 2+c.want || got[len(got)-1].Severity != "OK" {
			t.Errorf("the readings %v are told as %+v, want two of the way up and %d back", c.readings, got, c.want)
		}
	}
}

// A node whose alarms are off tells nothing by them, while its sensors read on and what a limit does to the machine is done.
func TestAlarmsOff(t *testing.T) {
	cfg := levelRig(t, "limits")
	cfg.AlarmsOff = true
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	if !slices.Contains(r.n.Validity().Divergences, operator.Divergence{Kind: operator.AlarmsOff}) {
		t.Error("the status does not say that the alarms are off")
	}
	signalHeld(t, r, "gpu1.temp0", "95")
	var got struct {
		PowerState string
		Reading    json.Number
		Status     struct{ Health, HealthRollup string }
	}
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSensor).Body, &got))
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsGPU).Body, &got))
	if got.Reading != "95.0" || got.Status.Health != "OK" {
		t.Errorf("past the limit the sensor reads %s and the part is %s, want 95.0 and OK", got.Reading, got.Status.Health)
	}
	for _, log := range []string{limitsEvents, limitsOwn} {
		if got := alarmsAt(t, r, log); len(got) != 0 {
			t.Errorf("%s holds %+v, want nothing", log, got)
		}
	}
	l.wantRecords("past the limit", l.As(replayAccount, ipmi.PrivilegeOperator))
	signalHeld(t, r, "gpu1.temp0", "110")
	r.clk.Advance(2 * time.Second)
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", limitsSystem).Body, &got))
	if got.PowerState != "Off" {
		t.Errorf("past the fatal limit the system is %s, want it off", got.PowerState)
	}
}

// An operator reads the alarms, sets one of their own, changes one of the platform's and turns all off, by the operator API, and
// each surface follows.
func TestAlarmActs(t *testing.T) {
	r := modelServed(t, levelRig(t, "limits"))
	health := func(when, path, want string) {
		t.Helper()
		var got struct{ Status struct{ Health string } }
		testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", path).Body, &got))
		if got.Status.Health != want {
			t.Errorf("%s: %s is %s, want %s", when, path, got.Status.Health, want)
		}
	}
	const at = "/admin/v1/alarms"
	set := func(status int, body string) string { return adminWant(t, r.n, status, "POST", at+"/set", body) }
	set(204, `{"name":"mine","when":{"past":"gpu{i}.temp0.upper-critical"},"for":"30s","log":[{"in":"own","entry":"hot"}],`+
		`"health":{"of":"gpu{i}","is":"critical"},"set":[{"at":"`+limitsGPU+`/#/Name","to":"marked"}]}`)
	adminWant(t, r.n, 204, "POST", at+"/enable", `{"name":"gpu-hot","enabled":false}`)
	signalHeld(t, r, "gpu1.temp0", "95")
	hot := r.clk.Now()
	r.clk.Advance(29 * time.Second)
	health("before its time", limitsGPU, "OK")
	snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	stands := func(when string) {
		t.Helper()
		r.clk.Advance(time.Second)
		health(when, limitsGPU, "Critical")
		if !strings.Contains(string(r.Fetch(t, "GET", limitsGPU).Body), `"marked"`) {
			t.Errorf("%s the property is not set", when)
		}
		one := adminWant(t, r.n, 200, "GET", at+"/mine", "")
		if want := `{"key":"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":true,"since":"` +
			r.clk.Now().UTC().Format(time.RFC3339) + `","value":"95","worsens":"gpu1"}`; !strings.Contains(one, want) ||
			!strings.Contains(one, `"of":"operator"`) {
			t.Errorf("%s: it reads\n%s, want\n%s", when, one, want)
		}
		if own, events := alarmsAt(t, r, limitsOwn), alarmsAt(t, r, limitsEvents); len(own) != 1 || len(events) != 0 {
			t.Errorf("%s: the logs have %+v and %+v, want one entry in the first", when, own, events)
		}
	}
	stands("after its time")
	var told []string
	for _, d := range r.n.Validity().Divergences {
		if d.Kind == operator.AlarmGiven {
			told = append(told, d.Where+" "+d.What)
		}
	}
	if want := []string{"gpu-hot off", "mine set"}; !slices.Equal(told, want) {
		t.Errorf("the status names %q, want %q", told, want)
	}
	adminWant(t, r.n, 204, "POST", at+"/enable", `{"all":true,"enabled":false}`)
	health("all off", limitsGPU, "OK")
	const limit = "/gpu1.temp0.upper-critical"
	if got, want := adminWant(t, r.n, 200, "GET", at+limit, ""), `{"name":"gpu1.temp0.upper-critical","when":{"past":`+
		`"gpu1.temp0.upper-critical"},"enabled":true,"of":"sensor","limit":{"number":"90","hysteresis":"3"},"parts":[{"key":`+
		`"l:gpu1.temp0.upper-critical","owner":"gpu1","stands":true,"since":"`+hot.UTC().Format(time.RFC3339)+
		`","value":"95"}]}`+"\n"; got != want {
		t.Errorf("with all off a limit that is passed is\n%s, want\n%s", got, want)
	}
	for act, body := range map[string]string{"/set": `"when":{"key":"f:psu1.absent"},"log":[]`, "/clear": "",
		"/enable": `"enabled":false`} {
		if body != "" {
			body = "," + body
		}
		if got := adminWant(t, r.n, 400, "POST", at+act, `{"name":"`+limit[1:]+`"`+body+`}`); !strings.Contains(got,
			`"at":"/name","why":"a limit of a signal, which its sensor tells by itself: limits-set and limits-clear change`) {
			t.Errorf("%s of a limit is refused with %s", act, got)
		}
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	stands("restored")
	adminWant(t, r.n, 204, "POST", at+"/clear", `{"name":"mine"}`)
	adminWant(t, r.n, 404, "GET", at+"/mine", "")
	adminWant(t, r.n, 400, "POST", at+"/clear", `{"name":"mine"}`)
	health("cleared", limitsGPU, "OK")

	var many []string
	for i := range 9 {
		many = append(many, fmt.Sprintf(`{"at":"%s#/%d%s","to":"x"}`, limitsGPU, i, strings.Repeat("a", 440)))
	}
	for _, c := range [][2]string{
		{`"when":{"key":"f:psu1.absent"},"set":[` + strings.Join(many, ",") + `]`, `"why":"over 4096 bytes in all, as JSON"`},
		{`"when":{"past":"gpu9.temp0.upper-critical"},"log":[]`, `"at":"/when/past","why":"a limit that no rule gives"`},
		{`"when":{"key":"f:psu1.absent"},"log":[{"in":"none"}]`, `"at":"/log/0/in","why":"a log that no controller has"`},
		{`"when":{"key":"f:psu1.absent"},"set":[{"at":"/redfish/v1/None#/Name","to":"x"}]`,
			`"at":"/set/0/at","why":"a place that the capture does not have"`},
		{`"when":{"key":"f:psu1.absent"},"set":[{"at":"` + limitsGPU + `#/Name","to":1}]`,
			`"at":"/set/0/to","why":"no value of the type that the capture has there"`},
		{`"when":{"key":"f:psu1.absent"},"set":[{"at":"` + limitsGPU + `#/Status/Health","to":"OK"}]`,
			`"at":"/set/0/at","why":"a place that a stated row shows, or that shows a quantity"`},
	} {
		if got := set(400, `{"name":"mine",`+c[0]+`}`); got != `{"reason":"invalid",`+c[1]+"}\n" {
			t.Errorf("%s is refused with %s, want %s", c[0], got, c[1])
		}
	}
}
