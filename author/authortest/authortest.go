// SPDX-License-Identifier: BSD-3-Clause

// Package authortest builds the roosts the authoring aids are tried on: an empty roost holding the families of tyto's own
// test roost and a sanitized capture of one of its machines, made as the tools make one, report included.
package authortest

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/testing/build"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
)

// Roost is a new roost whose families are the test roost's, holding the sanitized capture name of machine, with its
// report beside it.
func Roost(tb testing.TB, machine, name string) string {
	tb.Helper()
	dir := Empty(tb)
	Capture(tb, dir, machine, name)
	return dir
}

// Empty is a new roost holding the test roost's families and nothing else.
func Empty(tb testing.TB) string {
	tb.Helper()
	dir := filepath.Join(tb.TempDir(), "roost")
	if err := roostdir.Init(dir); err != nil {
		tb.Fatal(err)
	}
	own := filepath.Join(machines.Own(tb), "families")
	es, err := os.ReadDir(own)
	if err != nil {
		tb.Fatal(err)
	}
	for _, e := range es {
		data, err := os.ReadFile(filepath.Join(own, e.Name()))
		if err != nil {
			tb.Fatal(err)
		}
		write(tb, filepath.Join(dir, "families", e.Name()), data)
	}
	return dir
}

// Capture adds to the roost at dir the sanitized capture name of the test roost's machine, with the switches on turned on,
// and its report beside it.
func Capture(tb testing.TB, dir, machine, name string, on ...string) {
	tb.Helper()
	m := machines.Named(tb, machine)
	capture(tb, dir, m, name, m.Machine.Family, on...)
}

// CaptureAs is Capture of a run that recorded family in place of the machine's, none when it is empty, as an older run,
// or one given the wrong --family, did.
func CaptureAs(tb testing.TB, dir, machine, name, family string) {
	tb.Helper()
	capture(tb, dir, machines.Named(tb, machine), name, family)
}

// CaptureOf is Capture of the machine of the roost at from, a copy of the test roost that has been changed.
func CaptureOf(tb testing.TB, dir, from, machine, name string, on ...string) {
	tb.Helper()
	m := of(tb, from, machine)
	capture(tb, dir, m, name, m.Machine.Family, on...)
}

// CaptureOff is CaptureOf of the machine with its host off, in its host-off form: its dark controllers' resources gone
// and its host-off edits made.
func CaptureOff(tb testing.TB, dir, from, machine, name string) {
	tb.Helper()
	m := of(tb, from, machine)
	captureTree(tb, dir, m, name, m.Machine.Family, fixtures.CaptureDir, "off", func() *build.Tree {
		tree := m.Tree(tb)
		if err := tree.Shut([]byte(`{"error":"off"}`)); err != nil {
			tb.Fatal(err)
		}
		return tree
	})
}

// of is the machine of the roost at from.
func of(tb testing.TB, from, machine string) *machines.M {
	tb.Helper()
	ms, err := machines.Of(from)
	if err != nil {
		tb.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == machine })
	if i < 0 {
		tb.Fatalf("authortest: no machine %s", machine)
	}
	return ms[i]
}

// Probed is CaptureOf with the run's probes sent, as tyto capture sends them: of the test roost's machine where from is
// empty.
func Probed(tb testing.TB, dir, from, machine, name string) {
	tb.Helper()
	m := machines.Named(tb, machine)
	if from != "" {
		m = of(tb, from, machine)
	}
	captureTree(tb, dir, m, name, m.Machine.Family, fixtures.CaptureDirPasses, "", func() *build.Tree { return m.Tree(tb) })
}

// Broken is Probed, in place of any capture name the roost holds, with the body at each path giving its first member's
// name twice, as a BMC that repeats a member does: strict JSON refuses it.
func Broken(tb testing.TB, dir, from, machine, name string, paths ...string) {
	tb.Helper()
	m := machines.Named(tb, machine)
	if from != "" {
		m = of(tb, from, machine)
	}
	if err := os.RemoveAll(filepath.Join(dir, roostdir.SanitizedDir, name)); err != nil {
		tb.Fatal(err)
	}
	captureTree(tb, dir, m, name, m.Machine.Family, fixtures.CaptureDirPasses, fmt.Sprintf("broken %q", paths),
		func() *build.Tree {
			tree := m.Tree(tb)
			for _, path := range paths {
				body, ok := tree.Files[path]
				if !ok || !bytes.HasPrefix(body, []byte(`{"`)) {
					tb.Fatalf("authortest: the machine serves no object at %s to break", path)
				}
				first, _, _ := bytes.Cut(body[1:], []byte(`,`))
				tree.Files[path] = slices.Concat([]byte("{"), first, []byte(","), body[1:])
			}
			return tree
		})
}

func capture(tb testing.TB, dir string, m *machines.M, name, family string, on ...string) {
	tb.Helper()
	captureTree(tb, dir, m, name, family, fixtures.CaptureDir, fmt.Sprintf("on %q", on),
		func() *build.Tree { return m.Tree(tb, on...) })
}

// captureTree adds the sanitized capture name of the tree that tree makes of m, and its report. A capture is made once
// for the process of each machine file, machine as the caller holds it, family, form and change, which says how tree
// differs from the machine's own.
func captureTree(tb testing.TB, dir string, m *machines.M, name, family string, form fixtures.Form, change string,
	tree func() *build.Tree) {
	tb.Helper()
	src, err := os.ReadFile(filepath.Join(m.Roost, "machines", m.Name+".yaml"))
	if err != nil {
		tb.Fatal(err)
	}
	held, err := json.Marshal(m.Machine)
	if err != nil {
		tb.Fatal(err)
	}
	made := filepath.Join(tb.TempDir(), "made")
	key := fmt.Sprintf("authortest %x %x %q %d %s", sha256.Sum256(src), sha256.Sum256(held), family, form, change)
	if err := machines.BuiltOnce(key, made, func(made string) error {
		s := fixtures.SanitizedTree(tb, form, tree(), fixtures.Tree{Seed: 7, Now: machines.Crawled, Family: family})
		if err := os.CopyFS(filepath.Join(made, "capture"), os.DirFS(s.Dir)); err != nil {
			return err
		}
		return os.Rename(filepath.Join(filepath.Dir(s.Dir), "report.json"), filepath.Join(made, "report.json"))
	}); err != nil {
		tb.Fatal(err)
	}
	out := filepath.Join(dir, roostdir.SanitizedDir)
	if err := os.MkdirAll(out, 0o750); err != nil {
		tb.Fatal(err)
	}
	for from, to := range map[string]string{"capture": name, "report.json": name + ".sanitize-report.json"} {
		if err := os.Rename(filepath.Join(made, from), filepath.Join(out, to)); err != nil {
			tb.Fatal(err)
		}
	}
}

// Tag records the named states the sanitized capture name of the roost at dir shows, as a run given them does.
func Tag(tb testing.TB, dir, name string, states ...string) {
	tb.Helper()
	file := filepath.Join(dir, roostdir.SanitizedDir, name, "capture.json")
	data, err := os.ReadFile(file)
	if err != nil {
		tb.Fatal(err)
	}
	c := map[string]any{}
	if err := json.Unmarshal(data, &c); err != nil {
		tb.Fatal(err)
	}
	c["states"] = states
	if data, err = json.Marshal(c); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(file, append(data, '\n'), 0o600); err != nil {
		tb.Fatal(err)
	}
}

// write puts data in a new file where the test says, which gosec reads as a path that came in from outside.
func write(tb testing.TB, path string, data []byte) {
	tb.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // a test helper
		tb.Fatal(err)
	}
}

// perCollection is the most members a collection of the fixtures lists, within what a crawl reads of one by default.
const perCollection = 1000

// Sensors are the changes that give the plain machine n temperature sensors, each with a long name, as a capture of
// thousands of measures shows them: its chassis's, then those of further trays, perCollection to a chassis, so that a
// crawl reads every one.
func Sensors(n int) []machines.Change {
	var chassis, resources strings.Builder
	for c := 1; c <= (n+perCollection-1)/perCollection; c++ {
		at := fmt.Sprintf("/redfish/v1/Chassis/%d", c)
		var members strings.Builder
		var sensors strings.Builder
		for i := (c - 1) * perCollection; i < min(n, c*perCollection); i++ {
			s := fmt.Sprintf("%s/Sensors/Board_Temperature_Sensor_Of_The_Synthetic_Tray_%04d", at, i)
			fmt.Fprintf(&members, "%s, ", s)
			fmt.Fprintf(&sensors, "  - path: %s\n    style: bmc\n    allow: GET\n    build: Sensor\n    version: v1_14_0\n"+
				"    body: {Name: Sensor %d, ReadingType: Temperature, Reading: %d.5, ReadingUnits: Cel,\n"+
				"      Chassis: {\"@odata.id\": %s}}\n", s, i, 20+i%40, at)
		}
		if c > 1 {
			fmt.Fprintf(&chassis, ", %s", at)
			fmt.Fprintf(&resources, "  - path: %s\n    style: bmc\n    allow: GET\n    build: Chassis\n    version: v1_29_0\n"+
				"    body: {Name: Tray %d, ChassisType: Module, Sensors: {\"@odata.id\": %s/Sensors}}\n", at, c, at)
		}
		fmt.Fprintf(&resources, "  - path: %s/Sensors\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: SensorCollection, name: Sensors, members: [%s]}\n%s", at,
			strings.TrimSuffix(members.String(), ", "), sensors.String())
	}
	return []machines.Change{
		machines.Replace("machines/plain.yaml", "members: [/redfish/v1/Chassis/1]}",
			"members: [/redfish/v1/Chassis/1"+chassis.String()+"]}"),
		machines.Replace("machines/plain.yaml", `body: {Name: Chassis, ChassisType: RackMount, PowerState: "On"}`,
			`body: {Name: Chassis, ChassisType: RackMount, PowerState: "On", `+
				`Sensors: {"@odata.id": /redfish/v1/Chassis/1/Sensors}}`),
		machines.Replace("machines/plain.yaml", "  - path: /redfish/v1/Managers\n",
			resources.String()+"  - path: /redfish/v1/Managers\n"),
	}
}

// RelaySensors are the changes that give the relay machine n temperature sensors its relay answers, on boards
// Board_0 on, perCollection to a board, as a capture of thousands of measures behind a relay shows them.
func RelaySensors(n int) []machines.Change {
	var boards, resources strings.Builder
	for c := 0; c < (n+perCollection-1)/perCollection; c++ {
		at := fmt.Sprintf("/redfish/v1/Chassis/Board_%d", c)
		var members, sensors strings.Builder
		for i := c * perCollection; i < min(n, (c+1)*perCollection); i++ {
			s := fmt.Sprintf("%s/Sensors/Relay_Temperature_Sensor_%04d", at, i)
			fmt.Fprintf(&members, "%s, ", s)
			fmt.Fprintf(&sensors, "  - when: [\"!early\"]\n    path: %s\n    style: relay\n    allow: GET\n    build: Sensor\n"+
				"    version: v1_14_0\n    body: {Name: Relay Sensor %d, ReadingType: Temperature, Reading: %d.5, "+
				"ReadingUnits: Cel}\n", s, i, 20+i%40)
		}
		if c > 0 {
			fmt.Fprintf(&boards, ", %s", at)
			fmt.Fprintf(&resources, "  - when: [\"!early\"]\n    path: %s\n    style: relay\n    allow: GET\n"+
				"    build: Chassis\n"+
				"    version: v1_29_0\n    body: {Name: Board_%d, Sensors: {\"@odata.id\": %s/Sensors}}\n", at, c, at)
		}
		fmt.Fprintf(&resources, "  - when: [\"!early\"]\n    path: %s/Sensors\n    style: relay\n    allow: GET\n"+
			"    collection: {type: SensorCollection, name: Sensors, members: [%s]}\n%s", at,
			strings.TrimSuffix(members.String(), ", "), sensors.String())
	}
	return []machines.Change{
		machines.Replace("machines/relay.yaml", "members: [/redfish/v1/Chassis/1, /redfish/v1/Chassis/Board_0]}",
			"members: [/redfish/v1/Chassis/1, /redfish/v1/Chassis/Board_0"+boards.String()+"]}"),
		machines.Replace("machines/relay.yaml", "    body: {Name: Board_0}\n",
			"    body: {Name: Board_0, Sensors: {\"@odata.id\": /redfish/v1/Chassis/Board_0/Sensors}}\n"+resources.String()),
	}
}

// Endpoints are the changes that give the plain machine n resources that show no measure, fabric endpoints, perCollection
// to a fabric, as a capture of thousands of resources shows them beside its measures.
func Endpoints(n int) []machines.Change {
	var fabrics, resources strings.Builder
	for f := 1; f <= (n+perCollection-1)/perCollection; f++ {
		at := fmt.Sprintf("/redfish/v1/Fabrics/F%d", f)
		fmt.Fprintf(&fabrics, "%s, ", at)
		var members, endpoints strings.Builder
		for i := (f - 1) * perCollection; i < min(n, f*perCollection); i++ {
			e := fmt.Sprintf("%s/Endpoints/E%05d", at, i)
			fmt.Fprintf(&members, "%s, ", e)
			fmt.Fprintf(&endpoints, "  - path: %s\n    style: bmc\n    allow: GET\n    body: {Name: Endpoint %d}\n", e, i)
		}
		fmt.Fprintf(&resources, "  - path: %s\n    style: bmc\n    allow: GET\n"+
			"    body: {Name: Fabric, Endpoints: {\"@odata.id\": %s/Endpoints}}\n", at, at)
		fmt.Fprintf(&resources, "  - path: %s/Endpoints\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: EndpointCollection, name: Endpoints, members: [%s]}\n%s", at,
			strings.TrimSuffix(members.String(), ", "), endpoints.String())
	}
	const managers = `      Managers: {"@odata.id": /redfish/v1/Managers}` + "\n"
	return []machines.Change{
		machines.Replace("machines/plain.yaml", managers, managers+`      Fabrics: {"@odata.id": /redfish/v1/Fabrics}`+"\n"),
		machines.Replace("machines/plain.yaml", "  - path: /redfish/v1/Managers\n",
			"  - path: /redfish/v1/Fabrics\n    style: bmc\n    allow: GET\n"+
				"    collection: {type: FabricCollection, name: Fabrics, members: ["+
				strings.TrimSuffix(fabrics.String(), ", ")+"]}\n"+resources.String()+"  - path: /redfish/v1/Managers\n"),
	}
}
