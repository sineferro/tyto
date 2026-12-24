// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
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
