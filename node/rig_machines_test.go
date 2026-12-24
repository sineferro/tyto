// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// The files of the test roost that tests change.
const (
	countedMachine = "machines/counted.yaml"
	countedFamily  = "families/counted.yaml"
	countedSet     = "platforms/counted/controllers/bmc/L1.yaml"
	levelsFile     = "machines/levels.yaml"
	plainFamily    = "families/plain.yaml"
	surfaceMachine = "machines/surface.yaml"
	surfaceSet     = "platforms/surface/controllers/bmc/L1.yaml"
	updateSet      = "platforms/update/controllers/bmc/L1.yaml"

	capturedDate = `DateTime: "2026-01-01T02:00:00+02:00"`
)

// The resources that its machines serve.
const (
	theSystem      = "/redfish/v1/Systems/1"
	theManager     = "/redfish/v1/Managers/1"
	theOnlyLAN     = theManager + "/EthernetInterfaces/1"
	protocolsPath  = "/redfish/v1/Managers/1/NetworkProtocol"
	accountsPath   = nodetest.AccountsPath
	countedThermal = "/redfish/v1/Chassis/1/ThermalSubsystem/ThermalMetrics"
	eventLog       = theManager + "/LogServices/Events"
	eventsAt       = eventLog + "/Entries"
)

// What an operator's act names of them.
const (
	theComputer = "host"
	hostBody    = `{"computer":"host"}`
	bmcBody     = `{"controller":"bmc"}`
	feedA       = `{"feed":"feed-a"}`
)

// ipmiWithLife gives the IPMI of the surface machine's BMC a life, whose restart takes 30 seconds.
var ipmiWithLife = machines.Replace(surfaceSet, "stuck, for: 1m}\n", "stuck, for: 1m}\n    ipmi: {restart: 30s}\n")

// countedApart puts the counted machine at two levels, keyed by its manager's firmware version: at L1 its listed card
// temperature was captured apart from its sensor's, at L2 with it, so that only L1 holds the place apart.
func countedApart() []machines.Change {
	const (
		listed  = "        - {DataSourceUri: /redfish/v1/Chassis/1/Sensors/CardTemp, Reading: 40.0}\n"
		manager = "  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET, PATCH\n    build: Manager\n" +
			"    version: v1_25_0\n    body: {Name: Manager, ManagerType: BMC, FirmwareVersion: v1-00, " +
			"DateTime: \"2026-01-01T02:00:00+02:00\",\n      ServiceIdentification: rack 7 unit 3,\n" +
			"      EthernetInterfaces: {\"@odata.id\": /redfish/v1/Managers/1/EthernetInterfaces},\n" +
			"      LogServices: {\"@odata.id\": /redfish/v1/Managers/1/LogServices}}\n"
		thermal = "  - path: " + countedThermal + "\n    style: bmc\n"
		l1, l2  = "platforms/counted/controllers/bmc/L1.yaml", "platforms/counted/controllers/bmc/L2.yaml"
	)
	when := func(resource, on string) string {
		return strings.Replace(resource, "    style:", "    when: "+on+"\n    style:", 1)
	}
	return []machines.Change{
		machines.Replace("families/counted.yaml", "aliases:", "key:\n"+
			"  image: {role: manager, pointer: /FirmwareVersion, pattern: '^(?P<version>v[0-9-]+)$'}\n"+
			"  model: {role: system, pointer: /Name}\n  board: {role: manager, pointer: /Name}\naliases:"),
		machines.Replace(countedMachine, "platform: counted\n", "platform: counted\nswitches: [l2]\n"),
		machines.Replace(countedMachine, manager,
			when(manager, `["!l2"]`)+strings.Replace(when(manager, "[l2]"), "v1-00", "v2-00", 1)),
		machines.Replace(countedMachine, listed, strings.Replace(listed, "40.0", "41.0", 1)),
		machines.Replace(countedMachine, thermal, when(thermal, "[l2]")+"    allow: GET\n    build: ThermalMetrics\n"+
			"    version: v1_3_2\n    body:\n      Name: Thermal Metrics\n      TemperatureReadingsCelsius:\n"+listed+
			when(thermal, `["!l2"]`)),
		machines.Replace("platforms/counted/topology.yaml", "levels: [L1]", "levels: [L1, L2]"),
		machines.Replace(l1, "captures:", "key: {image: {version: v1-00}}\ncaptures:"),
		machines.Write("platforms/counted/bundles/b2.yaml", "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {bmc: L2}\n"),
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

// hostRunnable is the levels machine's settings, its host run by the fake program.
func hostRunnable(t *testing.T) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	cfg := levelsRig(t)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: p.Path, Code: p.Code, Vars: p.Vars, NoSandbox: qemutest.NoSandbox},
		Directory: filepath.Join(p.Root, "vms")}
	return cfg, p
}

// identifiable is the surface machine with a place for the identify state and one for the restore policy, which Redfish
// can write where stored says so.
func identifiable(stored bool, more ...machines.Change) []machines.Change {
	out := append(slices.Clone(more), machines.Replace(surfaceMachine, "      PowerState: \"On\"\n",
		"      PowerState: \"On\"\n      LocationIndicatorActive: false\n      PowerRestorePolicy: LastState\n"),
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {restorePolicyAt: \""+theSystem+"#/PowerRestorePolicy\", "+
			"identify: {at: \""+theSystem+"#/LocationIndicatorActive\", lit: true, off: false}}"),
		machines.Replace(surfaceMachine, "/Systems/1\n    style: bmc\n    allow: GET\n",
			"/Systems/1\n    style: bmc\n    allow: GET, PATCH\n"))
	if stored {
		out = append(out, machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: {pointers: ["+
			"{pointer: /LocationIndicatorActive, kind: boolean}, {pointer: /PowerRestorePolicy, kind: string}]}\n"+
			"  surface-life:"))
	}
	return out
}

// ipmiSwitchable gives the surface machine's BMC a setting that turns its IPMI over LAN on and off, enabled as the text says.
func ipmiSwitchable(enabled string) []machines.Change {
	return []machines.Change{
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {enabledAt: \""+protocolsPath+"#/IPMI/ProtocolEnabled\"}"),
		machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: "+
			"{pointers: [{pointer: /IPMI/ProtocolEnabled, kind: boolean}]}\n  surface-life:"),
		machines.Replace(surfaceMachine, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"),
		machines.Replace(surfaceMachine, "\nresources:\n", "\nresources:\n"+
			"  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: ManagerCollection, name: Managers, members: [/redfish/v1/Managers/1]}\n"+
			"  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n"+
			"    body: {Name: Manager, NetworkProtocol: {\"@odata.id\": "+protocolsPath+"}}\n"+
			"  - path: "+protocolsPath+"\n    style: bmc\n    allow: GET, PATCH\n    build: ManagerNetworkProtocol\n"+
			"    version: v1_14_0\n    body: {Name: Protocols, IPMI: {ProtocolEnabled: "+enabled+"}}\n"),
	}
}

// levelsAccounts is the levels machine with an account service, and IPMI served at the levels, L1 of bundle b1 and L2 of b2.
func levelsAccounts(t *testing.T, levels ...string) rig {
	t.Helper()
	return levelRig(t, "levels", levelsServing(levels...)...)
}

// levelsRig is the levels machine modelled on b1, its roost's bundles one act away.
func levelsRig(t *testing.T) rig { return levelRig(t, "levels") }

// pointedRelay is the relay machine with its relayed controller's memory module writable at CapacityMiB, a stored
// setting named by pointer, and the module's path.
func pointedRelay(t *testing.T) (*machines.M, string) {
	t.Helper()
	const dimm = "/redfish/v1/Systems/Board_0/Memory/Dimm_0"
	return craftedRelay(t,
		machines.Replace("platforms/relay/controllers/satellite/L1.yaml", "{resources: ["+dimm+"]}",
			"{pointers: [{pointer: /CapacityMiB, kind: number}]}"),
		machines.Replace("machines/relay.yaml", "    path: "+dimm+"\n    style: relay\n    allow: GET\n",
			"    path: "+dimm+"\n    style: relay\n    allow: GET, PATCH\n")), dimm
}

// replaceable is a node whose BMC is lost with its image, and has a serial, so that it may be replaced.
func replaceable(t *testing.T, more ...machines.Change) *replay {
	t.Helper()
	const set, hardware = "platforms/update/controllers/bmc/L1.yaml", "platforms/update/hardware.yaml"
	power := "  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n"
	cfg := levelRig(t, "update", append(more,
		machines.Replace("machines/update.yaml", "      Name: System\n", "      Name: System\n      SerialNumber: SN-0001\n"),
		machines.Replace(set, power, power+"  - {at: \"/redfish/v1/Systems/1#/SerialNumber\", source: \"q:bmc.serial\"}\n"),
		machines.Replace(set, "stated:", "ipmi: {}\nstated:"),
		machines.Replace(hardware, "  bmc.image: {realisedBy: controller-reset}",
			"  bmc.image: {realisedBy: controller-reset, interrupted: dark}"))...)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	return modelServed(t, cfg)
}

// splitUsers has a family of the test roost keep IPMI's users in a table of their own.
func splitUsers(family string) machines.Change {
	return machines.Replace("families/"+family+".yaml", "\ndefaults:\n",
		"\ndefaults:\n  ipmi: {users: {value: split, from: manual}}\n")
}

// surfaceAccounts serves the surface machine to more accounts than the replay's.
func surfaceAccounts(t *testing.T, more ...controller.Account) *replay {
	t.Helper()
	cfg := levelRig(t, "surface")
	cfg.Accounts = append(cfg.Accounts, more...)
	return modelServed(t, cfg)
}

// updating is the machine whose controller has an image of its own, with what its family says of IPMI.
func updating(t *testing.T, ipmi string, more ...machines.Change) *replay {
	t.Helper()
	more = append([]machines.Change{machines.Replace(updateSet, "stated:\n",
		"ipmi: {}\nstated:\n  - {at: \""+bmcImage+"#/Version\", source: bmc.image.active}\n")}, more...)
	if ipmi != "" {
		more = append(more, machines.Replace(plainFamily, "defaults:\n", "defaults:\n  ipmi: "+ipmi+"\n"))
	}
	return modelServed(t, levelRig(t, "update", more...))
}

// countedThermal is where the counted machine lists its card temperature.

// craftedRelay is the relay machine of a test roost made with changes.
func craftedRelay(t *testing.T, changes ...machines.Change) *machines.M {
	t.Helper()
	return machines.CraftedNamed(t, "relay", changes...)
}

// levelsServing are the changes that make the levels machine that of levelsAccounts.
func levelsServing(levels ...string) []machines.Change {
	changes := nodetest.WithAccounts("levels")
	for _, level := range levels {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"ipmi: {}\nstated:"))
	}
	return changes
}
