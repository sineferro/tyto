// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
)

const (
	c1      = "/redfish/v1/Chassis/1"
	c2      = "/redfish/v1/Chassis/2"
	gpu     = "/redfish/v1/Chassis/RELAY_ACC_1"
	report  = "/redfish/v1/TelemetryService/MetricReports/RELAY_Report_0"
	stampA  = "2025-12-01T07:59:41.000+00:00"
	stampB  = "2025-12-01T07:59:50+00:00"
	cpuTemp = c1 + "/Sensors/ProcTempA"
	gpuTemp = gpu + "/Sensors/RELAY_ACC_1_TEMP_0"
	energy  = gpu + "/Sensors/RELAY_ACC_1_Energy_0"
	power   = gpu + "/Sensors/RELAY_ACC_1_Power_0"
	port    = gpu + "/Ports/Link_0/Metrics"
)

const (
	thermal  = c1 + "/Thermal"
	gpu2Temp = "/redfish/v1/Chassis/RELAY_ACC_2/Sensors/RELAY_ACC_2_TEMP_0"
	// gpuDetails is the place the family's own copies of the GPU temperatures sit at, under the GPU rollup.
	gpuDetails = `/redfish/v1/Chassis/1/Thermal#/Temperatures/{i:Name="GPU Temp"}/Oem/Vendor/Details/GPU {n} Temp`
)

// nums are the aliases a family names: where a sensor resource gives its number, which a legacy member names.
var nums = profile.Aliases{SensorNumber: "/Oem/Vendor/SensorNumber"}

func sensor(id, typ, units, reading string, number int) string {
	b := `{"@odata.type":"#Sensor.v1_10_1.Sensor","Id":"` + id + `"`
	if typ != "" {
		b += `,"ReadingType":"` + typ + `","ReadingUnits":"` + units + `"`
	}
	b += `,"Reading":` + reading + `,"Thresholds":{"UpperCritical":{"Reading":88}}`
	if number > 0 {
		b += fmt.Sprintf(`,"Oem":{"Vendor":{"SensorNumber":%d}}`, number)
	}
	return b + "}"
}

func entry(property, value, stamp string) string {
	return `{"MetricId":"m","MetricProperty":"` + property + `","MetricValue":"` + value + `","Timestamp":"` + stamp + `"}`
}

// details is a capture whose BMC writes its own copies of the relayed controller's GPU temperatures beside their rollup.
var details = map[string]string{
	thermal: `{"@odata.type":"#Thermal.v1_6_2.Thermal","Temperatures":[{"Name":"CPU1 Temp","ReadingCelsius":52},` +
		`{"Name":"GPU Temp","ReadingCelsius":41,"Oem":{"Vendor":{"Details":{"GPU 1 Temp":"38","GPU 2 Temp":"41",` +
		`"HBM 1 Temp":"30","Spare  Temp":"0"}}}},{"Name":"System Temp","ReadingCelsius":28,"Count":"2"}],` +
		`"Oem":{"Labels":{"Name":"GPU Temp","Value":1}}}`,
	report: `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` + entry(gpuTemp, "38.375000", stampA) +
		"," + entry(gpu2Temp, "41.500000", stampA) + "]}",
	"/redfish/v1/Chassis/x~y/Thermal": `{"x~y":1}`,
	gpuTemp:                           sensor("RELAY_ACC_1_TEMP_0", "Temperature", "Cel", "38.375", 0),
	gpu2Temp:                          sensor("RELAY_ACC_2_TEMP_0", "Temperature", "Cel", "41.5", 0),
}

func stated(at, source string) platform.StatedRow {
	return platform.StatedRow{At: at, Stated: true, Source: source}
}

func resources(bodies map[string]string, r *rand.Rand) []quantity.Resource {
	var out []quantity.Resource
	for p, b := range bodies {
		out = append(out, quantity.Resource{Path: p, Body: []byte(b)})
	}
	if r != nil {
		r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	return out
}

// capture is a small capture holding each rule's case. Its report names the relayed controller's sensors by their bare
// paths, as it writes them, and the BMC's by its Reading's pointer: sensors, legacy members joined by sensor number,
// listed readings joined by their source, report entries joined by their property, and readings joined to nothing.
var capture = map[string]string{
	cpuTemp:                  sensor("ProcTempA", "Temperature", "Cel", "52", 1),
	c1 + "/Sensors/FanA":     sensor("FanA", "Rotational", "RPM", "6100", 31),
	c1 + "/Sensors/BatteryA": sensor("BatteryA", "", "", "4", 12),
	c1 + "/Sensors/Broken":   `{"@odata.type":"#Sensor.v1_10_1.Sensor","ReadingType":"Temperature","Reading":`,
	c1 + "/Thermal": `{"@odata.type":"#Thermal.v1_6_2.Thermal","Temperatures":[` +
		`{"SensorNumber":1,"ReadingCelsius":52,"UpperThresholdCritical":88},{"SensorNumber":17,"ReadingCelsius":33}],` +
		`"Fans":[{"SensorNumber":31,"Reading":6100}]}`,
	c2 + "/Thermal": `{"@odata.type":"#Thermal.v1_6_2.Thermal","Temperatures":[{"SensorNumber":1,"ReadingCelsius":30}]}`,
	c1 + "/Power": `{"@odata.type":"#Power.v1_7_3.Power","Voltages":[{"SensorNumber":99,"ReadingVolts":12.18}],` +
		`"PowerControl":[{"PowerConsumedWatts":2380,"PowerMetrics":{"IntervalInMin":1,"MinConsumedWatts":2000}}]}`,
	c1 + "/ThermalSubsystem/ThermalMetrics": `{"@odata.type":"#ThermalMetrics.v1_0_0.ThermalMetrics",` +
		`"TemperatureReadingsCelsius":[{"DataSourceUri":"` + cpuTemp + `","Reading":52}]}`,
	gpuTemp:                               sensor("RELAY_ACC_1_TEMP_0", "Temperature", "Cel", "38.375", 0),
	power:                                 sensor("RELAY_ACC_1_Power_0", "Power", "W", "312.5", 0),
	energy:                                sensor("RELAY_ACC_1_Energy_0", "EnergyJoules", "J", "123456789", 0),
	gpu + "/Sensors/RELAY_ACC_1_Energy_1": sensor("RELAY_ACC_1_Energy_1", "EnergyJoules", "J", "null", 0),
	gpu + "/ThermalSubsystem/ThermalMetrics": `{"@odata.type":"#ThermalMetrics.v1_0_0.ThermalMetrics",` +
		`"TemperatureReadingsCelsius":[{"DataSourceUri":"` + gpuTemp + `","Reading":"38.375000"},` +
		`{"DataSourceUri":"/redfish/v1/Nowhere","Reading":"1.000000"}]}`,
	gpu + "/EnvironmentMetrics": `{"@odata.type":"#EnvironmentMetrics.v1_2_0.EnvironmentMetrics",` +
		`"PowerWatts":{"DataSourceUri":"` + power + `","Reading":312.5},` +
		`"EnergyJoules":{"DataSourceUri":"` + energy + `","Reading":123456789}}`,
	port: `{"@odata.type":"#PortMetrics.v1_9_1.PortMetrics","RXBytes":1000,"Networking":{"RXFrames":5}}`,
	report: `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` +
		entry(gpuTemp, "38.375000", stampA) + "," + entry(energy, "123456789", stampA) + "," +
		entry(cpuTemp+"#/Reading", "52", stampB) + "," + entry(port+"#/RXBytes", "1000", stampA) + "," +
		entry(c1+"/Power#/PowerControl/0", "2380", stampA) + "," + entry("/redfish/v1/Absent#/Reading", "1", stampA) +
		"," + entry(port, "1000", stampA) + "]}",
}

const (
	sensorAt   = profile.SensorReading
	legacyAt   = profile.Legacy
	listedAt   = profile.Listed
	reportAt   = profile.Report
	bySensor   = quantity.SensorRule
	byNumber   = quantity.NumberRule
	bySource   = quantity.SourceRule
	byProperty = quantity.PropertyRule
	asTarget   = quantity.TargetRule
	unjoined   = quantity.UnjoinedRule
)

type wantQ struct {
	kind   quantity.Kind
	value  string
	places []string
}

func place(path, pointer string, s profile.Surface, r quantity.Placement, at ...string) string {
	return fmt.Sprintf("%s#%s|%d|%s|%s", path, pointer, s, r, strings.Join(at, ""))
}

func tableOf(tb quantity.Table) map[string]wantQ {
	out := map[string]wantQ{}
	for _, q := range tb.Quantities {
		w := wantQ{kind: q.Kind, value: q.Value}
		for _, p := range q.Places {
			w.places = append(w.places, place(p.Path, p.Pointer, p.Surface, p.Rule, p.At))
		}
		out[q.ID()] = w
	}
	return out
}
