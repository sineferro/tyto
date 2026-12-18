// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// levelsRig is the levels machine modelled on b1, its roost's bundles one act away.
func levelsRig(t *testing.T) rig { return levelRig(t, "levels") }

// levelRig is the machine named modelled on b1, its roost's bundles one act away; of a copy of the test roost with
// changes made, where any are given.
func levelRig(t *testing.T, name string, changes ...machines.Change) rig {
	t.Helper()
	m := craftedNamed(t, name, changes...)
	cfg := modelledCfg(t, m, "b1")
	cfg.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: m.Machine.Platform})
	cfg.Seed = []byte("level")
	return cfg
}

// craftedNamed is the machine named, of a copy of the test roost with changes made, where any are given.
func craftedNamed(t *testing.T, name string, changes ...machines.Change) *machines.M {
	t.Helper()
	if len(changes) == 0 {
		return machines.Named(t, name)
	}
	ms, err := machines.Of(machines.Crafted(t, changes...))
	testkit.Must(t, err)
	return ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == name })]
}

// imageOf is the version the machine's image resource shows.
func imageOf(t *testing.T, r *replay) string {
	t.Helper()
	got := r.fetch(t, "GET", levelsImage)
	var body struct{ Version string }
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %q, want the image", levelsImage, got.Status, got.Body)
	}
	return body.Version
}

// countedThermal is where the counted machine lists its card temperature.
const countedThermal = "/redfish/v1/Chassis/1/ThermalSubsystem/ThermalMetrics"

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

const countedMachine = "machines/counted.yaml"

func TestLevelApart(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", countedApart()...))
	const reading = "/TemperatureReadingsCelsius/0/Reading"
	if got := servedLiteral(t, r, countedThermal, reading); got != "41.0" {
		t.Fatalf("at L1 the listed reading shows %s, want its captured 41.0", got)
	}
	operated(t, r.n, "hold", `{"signal":"card1.temp0","value":"45"}`)
	moved := servedLiteral(t, r, countedThermal, reading)
	if moved == "41.0" {
		t.Fatal("held at 45, the listed reading still shows its captured literal")
	}
	t.Run("a move to a level that holds the place with its quantity goes on from the machine", func(t *testing.T) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got := servedLiteral(t, r, countedThermal, reading); got != moved {
			t.Errorf("at L2 the listed reading shows %s, want the machine's %s", got, moved)
		}
	})
	t.Run("a move back to the level that holds it apart shows the machine's value, not the captured literal", func(t *testing.T) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		if got := servedLiteral(t, r, countedThermal, reading); got != moved {
			t.Errorf("back at L1 the listed reading shows %s, want the machine's %s", got, moved)
		}
	})
}
