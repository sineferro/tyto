// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/generate"
)

// A legacy member joins a sensor by the number the family says the sensor gives at its pointer, and by no other.
func TestSensorNumberPointer(t *testing.T) {
	const fan, thermal = c1 + "/Sensors/FanA", c1 + "/Thermal"
	sensorWith := func(oem string) string {
		return `{"@odata.type":"#Sensor.v1_10_1.Sensor","Id":"FanA","ReadingType":"Rotational","ReadingUnits":"RPM",` +
			`"Reading":6100,"Oem":` + oem + `}`
	}
	legacy := `{"@odata.type":"#Thermal.v1_6_2.Thermal","Fans":[{"SensorNumber":31,"Reading":6100}]}`
	joined := func(sensorBody, pointer string) bool {
		table := generate.Aliases([]generate.Resource{{Path: fan, Body: []byte(sensorBody), Controller: "bmc"},
			{Path: thermal, Body: []byte(legacy), Controller: "bmc"}}, profile.Aliases{SensorNumber: pointer})
		for _, q := range table.Quantities {
			var onSensor, onLegacy bool
			for _, p := range q.Places {
				onSensor = onSensor || p.Path == fan
				onLegacy = onLegacy || p.Path == thermal && p.Surface == profile.Legacy
			}
			if onSensor && onLegacy {
				return true
			}
		}
		return false
	}
	const acme, other, both = `{"Acme":{"SensorNumber":31}}`, `{"Other":{"SensorNumber":31}}`,
		`{"Acme":{"SensorNumber":31},"Other":{"SensorNumber":7}}`
	for name, c := range map[string]struct {
		body, pointer string
		want          bool
	}{
		"the pointer the family names":        {sensorWith(acme), "/Oem/Acme/SensorNumber", true},
		"another vendor's name, named":        {sensorWith(other), "/Oem/Other/SensorNumber", true},
		"a name the family does not name":     {sensorWith(other), "/Oem/Acme/SensorNumber", false},
		"two extensions, the named one joins": {sensorWith(both), "/Oem/Acme/SensorNumber", true},
		"two extensions, the other's number": {sensorWith(`{"Acme":{"SensorNumber":7},"Other":{"SensorNumber":31}}`),
			"/Oem/Acme/SensorNumber", false},
		"a deeper path than the pointer": {sensorWith(`{"Acme":{"Deep":{"SensorNumber":31}}}`),
			"/Oem/Acme/SensorNumber", false},
		"a pointer deeper than the member": {sensorWith(acme), "/Oem/Acme/Deep/SensorNumber", false},
		"no pointer named: no join":        {sensorWith(acme), "", false},
		"a number that is a string":        {sensorWith(`{"Acme":{"SensorNumber":"31"}}`), "/Oem/Acme/SensorNumber", false},
		"no number in the sensor":          {sensorWith(`{}`), "/Oem/Acme/SensorNumber", false},
		"a number not named SensorNumber":  {sensorWith(`{"Acme":{"Number":31}}`), "/Oem/Acme/Number", true},
	} {
		if got := joined(c.body, c.pointer); got != c.want {
			t.Errorf("%s: joined %v, want %v", name, got, c.want)
		}
	}
}

// A sensor a metric report's entry names is read again for what the entry names, and keeps the number it joins by.
func TestSensorNumberKeptWhenNamed(t *testing.T) {
	const fan, thermal, report = c1 + "/Sensors/FanA", c1 + "/Thermal", "/redfish/v1/TelemetryService/MetricReports/R"
	sensor := `{"@odata.type":"#Sensor.v1_10_1.Sensor","Id":"FanA","ReadingType":"Rotational","ReadingUnits":"RPM",` +
		`"Reading":6100,"Oem":{"Acme":{"Number":31,"Other":5}}}`
	legacy := `{"@odata.type":"#Thermal.v1_6_2.Thermal","Fans":[{"SensorNumber":31,"Reading":6100}]}`
	entries := `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[{"MetricProperty":"` + fan +
		`#/Oem/Acme/Other","MetricValue":"5","Timestamp":"2025-12-01T07:59:41.000+00:00"}]}`
	table := generate.Aliases([]generate.Resource{{Path: fan, Body: []byte(sensor), Controller: "bmc"},
		{Path: thermal, Body: []byte(legacy), Controller: "bmc"}, {Path: report, Body: []byte(entries), Controller: "bmc"}},
		profile.Aliases{SensorNumber: "/Oem/Acme/Number"})
	for _, q := range table.Quantities {
		var onSensor, onLegacy bool
		for _, p := range q.Places {
			onSensor = onSensor || p.Path == fan && p.Pointer == "/Reading"
			onLegacy = onLegacy || p.Path == thermal && p.Surface == profile.Legacy
		}
		if onSensor && onLegacy {
			return
		}
	}
	t.Error("a sensor that a report entry names lost the number its legacy member joins it by")
}

// Of several sensors that give one number in a chassis, a legacy member joins the one its unit, its name or its value tells,
// in that order, whichever comes first; where none does it is a quantity of its own, and says so.
func TestSensorNumberClash(t *testing.T) {
	const thermal = c1 + "/Thermal"
	numbered := func(name, units, reading string) string {
		return `{"@odata.type":"#Sensor.v1_10_1.Sensor","Name":"` + name + `","ReadingType":"Rotational",` +
			`"ReadingUnits":"` + units + `","Reading":` + reading + `,"Oem":{"Vendor":{"SensorNumber":31}}}`
	}
	fans := func(members ...string) string {
		return `{"@odata.type":"#Thermal.v1_6_2.Thermal","Fans":[` + strings.Join(members, ",") + `]}`
	}
	a, z := numbered("Fan A", "RPM", "6100"), numbered("Fan Z", "RPM", "900")
	const own = "of its own"
	for name, c := range map[string]struct {
		sensors map[string]string // by the last segments of their paths
		legacy  string
		want    []string // by fan, the sensor each joins
	}{
		"the value": {map[string]string{"Sensors/A": a, "Sensors/Z": z},
			fans(`{"SensorNumber":31,"Reading":6100}`, `{"SensorNumber":31,"Reading":900.0}`),
			[]string{"Sensors/A", "Sensors/Z"}},
		"the name, over a value that moved": {map[string]string{"Sensors/A": a, "Sensors/Z": z},
			fans(`{"SensorNumber":31,"Name":"FAN_A","Reading":900}`, `{"SensorNumber":31,"FanName":"fan z","Reading":905}`),
			[]string{"Sensors/A", "Sensors/Z"}},
		"the last segment of the path, as a name": {map[string]string{"Sensors/A": a, "Sensors/Z": z},
			fans(`{"SensorNumber":31,"Name":"a","Reading":1}`), []string{"Sensors/A"}},
		"the unit, over the name": {map[string]string{"Sensors/A": a, "Sensors/Z": numbered("Fan A", "%", "40")},
			fans(`{"SensorNumber":31,"Name":"Fan A","ReadingUnits":"Percent","Reading":6100}`,
				`{"SensorNumber":31,"Name":"Fan A","ReadingUnits":"RPM","Reading":40}`), []string{"Sensors/Z", "Sensors/A"}},
		"no sensor of its unit": {map[string]string{"Sensors/A": a, "Sensors/Z": z},
			fans(`{"SensorNumber":31,"ReadingUnits":"Percent","Reading":900}`), []string{own}},
		"a value neither has": {map[string]string{"Sensors/A": a, "Sensors/Z": z}, fans(`{"SensorNumber":31,"Reading":905}`),
			[]string{own}},
		"a value both have": {map[string]string{"Sensors/A": a, "Sensors/Z": numbered("Fan Z", "RPM", "6100")},
			fans(`{"SensorNumber":31,"Reading":6100}`), []string{own}},
		"one sensor in two collections": {map[string]string{"Sensors/A": a, "Threshold/A": a},
			fans(`{"SensorNumber":31,"Reading":6100}`), []string{"Sensors/A"}},
		"one sensor, whose value moved and whose name is another": {map[string]string{"Sensors/A": a},
			fans(`{"SensorNumber":31,"Name":"other","Reading":905}`), []string{"Sensors/A"}},
	} {
		t.Run(name, func(t *testing.T) {
			rs := []generate.Resource{{Path: thermal, Body: []byte(c.legacy), Controller: "bmc"}}
			for at, body := range c.sensors {
				rs = append(rs, generate.Resource{Path: c1 + "/" + at, Body: []byte(body), Controller: "bmc"})
			}
			got := make([]string, len(c.want))
			for _, q := range generate.Aliases(rs, nums).Quantities {
				for _, p := range q.Places {
					i := 0
					if _, err := fmt.Sscanf(p.Pointer, "/Fans/%d/Reading", &i); err != nil {
						continue
					}
					got[i] = strings.TrimPrefix(q.Places[0].Path, c1+"/")
					if p.Rule == generate.ClashRule && len(q.Places) == 1 {
						got[i] = own
					}
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("the fans join %q, want %q", got, c.want)
			}
		})
	}
}
