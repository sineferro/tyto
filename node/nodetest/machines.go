// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
)

// The files of the test roost's machines that tests change, and what they change there.
const (
	CountedFile = "machines/counted.yaml"
	CountedL1   = "platforms/counted/controllers/bmc/L1.yaml"
	SurfaceFile = "machines/surface.yaml"
	SurfaceL1   = "platforms/surface/controllers/bmc/L1.yaml"

	CapturedDate = `DateTime: "2026-01-01T02:00:00+02:00"`
)

// The resources that these machines serve.
const (
	TheSystem      = "/redfish/v1/Systems/1"
	SystemReset    = TheSystem + "/Actions/ComputerSystem.Reset"
	TheManager     = "/redfish/v1/Managers/1"
	TheOnlyLAN     = TheManager + "/EthernetInterfaces/1"
	ProtocolsPath  = TheManager + "/NetworkProtocol"
	EventLog       = TheManager + "/LogServices/Events"
	EventsAt       = EventLog + "/Entries"
	CountedCard    = "/redfish/v1/Chassis/1/PCIeDevices/Card1"
	CountedThermal = "/redfish/v1/Chassis/1/ThermalSubsystem/ThermalMetrics"
	CountersAt     = "/redfish/v1/TelemetryService/MetricReports/Counters"
)

// OffsetForm is the layout of a date with the offset of its zone, as the machines' captures write it.
const OffsetForm = "2006-01-02T15:04:05-07:00"

// IPMIWithLife gives the IPMI of the surface machine's BMC a life, whose restart takes 30 seconds.
var IPMIWithLife = machines.Replace(SurfaceL1, "stuck, for: 1m}\n", "stuck, for: 1m}\n    ipmi: {restart: 30s}\n")

// Ticking gives the log's service of the counted machine a date, and its system a boot progress of before the capture.
var Ticking = []machines.Change{
	machines.Replace(CountedFile, "      LogEntryType: SEL\n", "      LogEntryType: SEL\n      "+CapturedDate+"\n"),
	machines.Replace(CountedFile, "      PowerState: \"On\"\n", "      PowerState: \"On\"\n"+
		"      BootProgress: {LastState: OSRunning, LastStateTime: \"2025-12-01T07:00:00Z\"}\n"),
}

// WantStamp checks when the report's first entry is stamped.
func WantStamp(t *testing.T, what string, r Replayed, want time.Time) {
	t.Helper()
	WantShown(t, what, r, CountersAt, "/MetricValues/0/Timestamp", want.UTC().Format(time.RFC3339))
}

// WantReached checks when the counted machine's system came to its last state.
func WantReached(t *testing.T, what string, r Replayed, want time.Time) {
	t.Helper()
	WantShown(t, what, r, TheSystem, "/BootProgress/LastStateTime", want.UTC().Format(time.RFC3339))
}

// SerialOf gives the IPMI of the surface machine's BMC a life and serial over LAN, as keys state it.
func SerialOf(keys string) []machines.Change {
	return []machines.Change{IPMIWithLife, machines.Replace(SurfaceL1, "\nipmi: {", "\nipmi: {sol: {"+keys+"}, ")}
}

// CountedApart puts the counted machine at two levels, keyed by its manager's firmware version: at L1 its listed card
// temperature was captured apart from its sensor's, at L2 with it, so that only L1 holds the place apart.
func CountedApart() []machines.Change {
	const (
		listed  = "        - {DataSourceUri: /redfish/v1/Chassis/1/Sensors/CardTemp, Reading: 40.0}\n"
		manager = "  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET, PATCH\n    build: Manager\n" +
			"    version: v1_25_0\n    body: {Name: Manager, ManagerType: BMC, FirmwareVersion: v1-00, " +
			"DateTime: \"2026-01-01T02:00:00+02:00\",\n      ServiceIdentification: rack 7 unit 3,\n" +
			"      EthernetInterfaces: {\"@odata.id\": /redfish/v1/Managers/1/EthernetInterfaces},\n" +
			"      LogServices: {\"@odata.id\": /redfish/v1/Managers/1/LogServices}}\n"
		thermal = "  - path: " + CountedThermal + "\n    style: bmc\n"
		l1, l2  = "platforms/counted/controllers/bmc/L1.yaml", "platforms/counted/controllers/bmc/L2.yaml"
	)
	when := func(resource, on string) string {
		return strings.Replace(resource, "    style:", "    when: "+on+"\n    style:", 1)
	}
	return []machines.Change{
		machines.Replace("families/counted.yaml", "aliases:", "key:\n"+
			"  image: {role: manager, pointer: /FirmwareVersion, pattern: '^(?P<version>v[0-9-]+)$'}\n"+
			"  model: {role: system, pointer: /Name}\n  board: {role: manager, pointer: /Name}\naliases:"),
		machines.Replace(CountedFile, "platform: counted\n", "platform: counted\nswitches: [l2]\n"),
		machines.Replace(CountedFile, manager,
			when(manager, `["!l2"]`)+strings.Replace(when(manager, "[l2]"), "v1-00", "v2-00", 1)),
		machines.Replace(CountedFile, listed, strings.Replace(listed, "40.0", "41.0", 1)),
		machines.Replace(CountedFile, thermal, when(thermal, "[l2]")+"    allow: GET\n    build: ThermalMetrics\n"+
			"    version: v1_3_2\n    body:\n      Name: Thermal Metrics\n      TemperatureReadingsCelsius:\n"+listed+
			when(thermal, `["!l2"]`)),
		machines.Replace("platforms/counted/topology.yaml", "levels: [L1]", "levels: [L1, L2]"),
		machines.Replace(l1, "captures:", "key: {image: {version: v1-00}}\ncaptures:"),
		machines.Write("platforms/counted/bundles/b2.yaml", "apiVersion: roost/v1\nkind: Bundle\ncontrollers: {bmc: L2}\n"),
		func(dir string) error {
			was, err := os.ReadFile(filepath.Join(dir, l1))
			if err != nil {
				return err
			}
			at2 := strings.NewReplacer("[{machine: counted}]", "[{machine: counted, on: [l2]}]", "v1-00", "v2-00")
			return machines.Write(l2, at2.Replace(string(was)))(dir)
		},
	}
}

// IPMISwitchable gives the surface machine's BMC a setting that turns its IPMI over LAN on and off, enabled as the text says.
func IPMISwitchable(enabled string) []machines.Change {
	return []machines.Change{
		machines.Replace(SurfaceL1, "ipmi: {}", "ipmi: {enabledAt: \""+ProtocolsPath+"#/IPMI/ProtocolEnabled\"}"),
		machines.Replace(SurfaceL1, "  surface-life:", "  stored-settings: "+
			"{pointers: [{pointer: /IPMI/ProtocolEnabled, kind: boolean}]}\n  surface-life:"),
		machines.Replace(SurfaceFile, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"),
		machines.Replace(SurfaceFile, "\nresources:\n", "\nresources:\n"+
			"  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: ManagerCollection, name: Managers, members: [/redfish/v1/Managers/1]}\n"+
			"  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n"+
			"    body: {Name: Manager, NetworkProtocol: {\"@odata.id\": "+ProtocolsPath+"}}\n"+
			"  - path: "+ProtocolsPath+"\n    style: bmc\n    allow: GET, PATCH\n    build: ManagerNetworkProtocol\n"+
			"    version: v1_14_0\n    body: {Name: Protocols, IPMI: {ProtocolEnabled: "+enabled+"}}\n"),
	}
}

// LevelsServing are the changes that make the levels machine one with an account service and IPMI served at the levels, L1 of
// bundle b1 and L2 of b2.
func LevelsServing(levels ...string) []machines.Change {
	changes := WithAccounts("levels")
	for _, level := range levels {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"ipmi: {}\nstated:"))
	}
	return changes
}
