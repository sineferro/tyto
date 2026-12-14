// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/testing/machines"
)

// coveredFamily is the plain family with the forms the plain machine's capture shows stated, as a characteriser's would be.
const coveredFamily = `apiVersion: tyto/v1
kind: Family
baseline: dmtf
roles:
  system: /redfish/v1/Systems/1
  manager: /redfish/v1/Managers/1
defaults:
  bodies:
    etag: {value: {digits: 16}, from: manual}
  errors:
    envelope: {value: direct, from: manual}
    code: {value: Base.1.6.2., from: manual}
    messageId: {value: Base.1.6.2., from: manual}
  writes:
    precondition: {value: {status: 412, form: redfish, messageId: PreconditionFailed}, from: manual}
`

// gapsOf is the gaps of the one capture cap of the roost, as a list of class and pointer, which is all a test names; of
// the classes given alone when it is given any.
func gapsOf(t *testing.T, dir string, only ...string) []string {
	t.Helper()
	all, err := author.Find(author.Request{Roost: dir, Capture: "cap"})
	if err != nil {
		t.Fatalf("Find = %v", err)
	}
	var out []string
	for _, g := range all[0].Gaps {
		if len(only) > 0 && !slices.Contains(only, g.Class) {
			continue
		}
		out = append(out, g.Class+" "+g.Pointer)
	}
	return out
}

// machineSetGaps is what gaps lists of a capture of m once scaffold makes a set of a machine of it.
func machineSetGaps(t *testing.T, m string) {
	t.Helper()
	dir := authortest.Roost(t, m, "cap")
	_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
	if err != nil {
		t.Fatal(err)
	}
	got := gapsOf(t, dir, author.Quantity, author.Untagged, author.Unlinked)
	if want := []string{"unlinked /captures/0", "untagged /captures"}; !slices.Equal(got, want) {
		t.Errorf("gaps %v, want %v, and no measure said unbound where the set's capture is not followed", got, want)
	}
	all, _ := author.Find(author.Request{Roost: dir, Capture: "cap"})
	for _, g := range all[0].Gaps {
		if g.Class == author.Unlinked && g.File != "platforms/scaf/controllers/bmc/L1.yaml" {
			t.Errorf("gap %+v, want the set that names the machine", g)
		}
	}
}

func TestGaps(t *testing.T) {
	t.Run("T-ROOST-005", func(t *testing.T) {
		t.Run("a capture the roost says everything of has no gaps", func(t *testing.T) {
			dir, _ := scaffolded(t, "plain")
			writeFile(t, dir, "families/plain.yaml", coveredFamily)
			if got := gapsOf(t, dir); len(got) != 0 {
				t.Errorf("gaps %v, want none", got)
			}
		})
		t.Run("a family without one of its answer forms is reported by that form alone", func(t *testing.T) {
			dir, _ := scaffolded(t, "plain")
			writeFile(t, dir, "families/plain.yaml", strings.Replace(coveredFamily,
				"    etag: {value: {digits: 16}, from: manual}\n", "", 1))
			got := gapsOf(t, dir)
			if len(got) != 1 || got[0] != "etag-form /defaults/bodies/etag" {
				t.Errorf("gaps %v, want the etag form alone", got)
			}
			all, _ := author.Find(author.Request{Roost: dir, Capture: "cap"})
			if g := all[0].Gaps[0]; g.File != "families/plain.yaml" || g.Count == 0 {
				t.Errorf("gap %+v, want the family's file and the answers that show it", g)
			}
		})
		t.Run("the error forms of the failures a capture shows are reported each", func(t *testing.T) {
			dir, _ := scaffolded(t, "plain")
			writeFile(t, dir, "families/plain.yaml", strings.Replace(coveredFamily,
				"    envelope: {value: direct, from: manual}\n    code: {value: Base.1.6.2., from: manual}\n", "", 1))
			got := strings.Join(gapsOf(t, dir), ",")
			if want := "error-form /defaults/errors/code,error-form /defaults/errors/envelope"; got != want {
				t.Errorf("gaps %v, want %v", got, want)
			}
		})
		t.Run("a measure no stated row binds is reported by its place", func(t *testing.T) {
			dir, _ := scaffolded(t, "relay")
			got := gapsOf(t, dir, author.Quantity)
			counters := []string{"quantity /redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/RXBytes",
				"quantity /redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/TXBytes"}
			if !slices.Equal(got, counters) {
				t.Errorf("gaps %v, want the counters no signal can hold alone", got)
			}
			set := filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml")
			data, err := os.ReadFile(set)
			if err != nil {
				t.Fatal(err)
			}
			row := "  - at: \"/redfish/v1/Chassis/1/Sensors/Inlet#/Reading\"\n"
			i := strings.Index(string(data), row)
			if i < 0 {
				t.Fatal("the scaffold states no row for the inlet")
			}
			rest := string(data)[i+len(row):]
			rest = rest[strings.Index(rest, "\n")+1:]
			if err := os.WriteFile(set, []byte(string(data)[:i]+rest), 0o600); err != nil {
				t.Fatal(err)
			}
			got = gapsOf(t, dir, author.Quantity)
			if len(got) != 3 || got[0] != "quantity /redfish/v1/Chassis/1/Sensors/Inlet#/Reading" {
				t.Errorf("gaps %v, want the inlet's reading and the counters", got)
			}
		})
		t.Run("a level and a state the set's entry does not tag are reported", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			authortest.Tag(t, dir, "cap", "psu2-pulled")
			if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d on a scaffold of a tagged capture: %s", code, said)
			}
			set := filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml")
			data, err := os.ReadFile(set)
			if err != nil {
				t.Fatal(err)
			}
			untagged := strings.NewReplacer("    levels:\n      satellite: L1\n", "", "    states: [psu2-pulled]\n", "").
				Replace(string(data))
			if untagged == string(data) {
				t.Fatal("the scaffold tags neither the level nor the state")
			}
			if err := os.WriteFile(set, []byte(untagged), 0o600); err != nil {
				t.Fatal(err)
			}
			got := strings.Join(gapsOf(t, dir, author.Level, author.State), ",")
			for _, want := range []string{"level /captures/0/levels/satellite", "state /captures/0/states"} {
				if !strings.Contains(got, want) {
					t.Errorf("gaps %v do not hold %q", got, want)
				}
			}
		})
		t.Run("a capture no set names is reported as untagged", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			writeFile(t, dir, "families/plain.yaml", coveredFamily)
			if got := strings.Join(gapsOf(t, dir), ","); got != "untagged /captures" {
				t.Errorf("gaps %v, want the capture untagged", got)
			}
		})
		t.Run("a set that names a machine and no capture is said to be one gaps cannot follow", func(t *testing.T) {
			for _, m := range []string{"relay", "plain"} {
				t.Run(m, func(t *testing.T) { machineSetGaps(t, m) })
			}
		})
		t.Run("a set that names a machine of another capture leaves this capture's gaps as they were", func(t *testing.T) {
			// The first capture is keyed by another image than the machine's, the second keyed where the machine's is not.
			for _, c := range [][2]string{{"counted", "relay"}, {"relay", "plain"}} {
				t.Run(c[0]+" beside "+c[1], func(t *testing.T) {
					dir := authortest.Roost(t, c[0], "cap")
					authortest.Capture(t, dir, c[1], "src")
					before := gapsOf(t, dir)
					if !slices.Contains(before, "untagged /captures") {
						t.Fatalf("gaps %v, want the capture untagged, so the test shows something", before)
					}
					_, err := author.Scaffold(t.Context(),
						author.Request{Roost: dir, Capture: "src", Platform: "scaf", Machine: "mach"})
					if err != nil {
						t.Fatal(err)
					}
					if got := gapsOf(t, dir); !slices.Equal(got, before) {
						t.Errorf("gaps %v once another capture's machine set is written, want %v", got, before)
					}
				})
			}
		})
		t.Run("with no capture named, every capture of the roost is listed", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "alpha")
			authortest.Capture(t, dir, "plain", "beta")
			all, err := author.Find(author.Request{Roost: dir})
			if err != nil || len(all) != 2 || all[0].Capture != "alpha" || all[1].Capture != "beta" {
				t.Errorf("Find = %+v, %v, want the captures alpha and beta in order", all, err)
			}
		})
	})

	t.Run("T-ROOST-008", func(t *testing.T) {
		dir := authortest.Empty(t)
		// A family that reads the BMC's image from its firmware version, so that the gaps hold the version.
		family, err := os.ReadFile(filepath.Join(dir, "families/plain.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "families/plain.yaml", string(family)+
			"key:\n  image: {role: manager, pointer: /FirmwareVersion, pattern: '^(?P<version>.+)$'}\n"+
			"  model: {role: system, pointer: /Name}\n  board: {role: manager, pointer: /Name}\n")
		authortest.CaptureOf(t, dir, planted(t), "plain", "cap")
		for _, c := range [][2]string{{"requests.jsonl", markers[0]}, {"bodies", markers[0]}, {"bodies", markers[1]},
			{"bodies", firmware}} {
			if !holds(t, filepath.Join(dir, "captures/sanitized/cap", c[0]), c[1]) {
				t.Fatalf("the marker %s is not in %s of the capture, so the test shows nothing", c[1], c[0])
			}
		}
		// Unbound, the capture's measures are gaps; once scaffolded, a state it is tagged with later is. Both are said.
		// The scaffold names its set file by the level, the firmware version, as the roost names it: past the scaffold,
		// the version may be in a file's name, never in a pointer.
		var said, unscaffolded strings.Builder
		classes := map[string]bool{}
		for _, scaffold := range []bool{false, true} {
			if scaffold {
				unscaffolded.WriteString(said.String())
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
					t.Fatal(err)
				}
				authortest.Tag(t, dir, "cap", markers[2])
			}
			all, err := author.Find(author.Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatalf("Find = %v", err)
			}
			for _, g := range all[0].Gaps {
				classes[g.Class] = true
				if strings.Contains(g.Pointer, firmware) {
					t.Errorf("the firmware version is in the pointer of a gap of the class %s", g.Class)
				}
			}
			out, _ := json.Marshal(all)
			said.Write(out)
			for _, g := range all {
				said.WriteString(g.Text())
			}
		}
		if !classes[author.Quantity] || !classes[author.ETagForm] || !classes[author.State] {
			t.Fatalf("the planted capture shows the gaps %v, with no measure, ETag form or state, so the test shows nothing",
				classes)
		}
		for _, m := range markers {
			if strings.Contains(said.String(), m) {
				t.Errorf("the marker %s, a value the capture holds, is in what the gaps say", m)
			}
		}
		if strings.Contains(unscaffolded.String(), firmware) {
			t.Errorf("the firmware version is in what the gaps say of a capture no tree names")
		}
	})
}

// markers are the values planted: as text, as a sensor's reading, a number, and as a state's name; firmware is the
// BMC's firmware version.
var (
	markers  = []string{"ZQ7K_leak_marker_4471", "7740094471", "zq7k-leak-marker"}
	firmware = "ZQ7K-fw-9134"
)

// holds says whether the file at p, or a file of the directory p, holds the marker m.
func holds(t *testing.T, p, m string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(p, func(at string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(at)
		found = found || bytes.Contains(data, []byte(m))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// planted is a copy of the test roost whose plain machine holds the markers in the places a value of a capture would be:
// a body's text, a header's value and the text of every error it writes, the ETag, the BMC's firmware version, a power
// state and a sensor's reading.
func planted(t *testing.T) string {
	text, number := markers[0], markers[1]
	const plain = "machines/plain.yaml"
	return machines.Crafted(t,
		machines.Replace(plain, "Name: Root Service", "Name: "+text),
		machines.Replace(plain, `      - [ETag, "${etag}"]
      - [Allow, "${allow}"]
      - [OData-Version, "4.0"]
      - [Date, "${date}"]
errors:`, `      - [ETag, "\"`+text+`\""]
      - [Allow, "${allow}"]
      - [OData-Version, "`+text+`"]
      - [Date, "${date}"]
errors:`),
		machines.Replace(plain, "message: The request failed.", "message: "+text),
		machines.Replace(plain, `FirmwareVersion: "1.0"`, "FirmwareVersion: "+firmware),
		machines.Replace(plain, `body: {Name: Chassis, ChassisType: RackMount, PowerState: "On"}`,
			`body: {Name: Chassis, ChassisType: RackMount, PowerState: `+text+`,
      Sensors: {"@odata.id": /redfish/v1/Chassis/1/Sensors}}
  - path: /redfish/v1/Chassis/1/Sensors
    style: bmc
    allow: GET
    collection: {type: SensorCollection, name: Sensors, members: [/redfish/v1/Chassis/1/Sensors/Inlet]}
  - path: /redfish/v1/Chassis/1/Sensors/Inlet
    style: bmc
    allow: GET
    build: Sensor
    version: v1_14_0
    body: {Name: Inlet Temp, ReadingType: Temperature, Reading: `+number+`, ReadingUnits: Cel,
      Chassis: {"@odata.id": /redfish/v1/Chassis/1}}`))
}
