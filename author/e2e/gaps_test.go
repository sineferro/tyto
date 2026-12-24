// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/machines"
)

// coveredFamily is the plain family with the forms the plain machine's capture shows stated, as a characteriser's would be.
const coveredFamily = `apiVersion: tyto/v1
kind: Family
baseline: dmtf
fingerprint:
  controllers:
    bmc: {etag: 16}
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

// machineSetGaps is what gaps lists of a capture of m once its tree's set names a machine of it alone.
func machineSetGaps(t *testing.T, m string) {
	t.Helper()
	dir := authortest.Roost(t, m, "cap")
	_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
	if err != nil {
		t.Fatal(err)
	}
	machineOnly(t, dir, "platforms/scaf/controllers/bmc/L1.yaml")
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
	t.Parallel()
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
// state and a sensor's reading, with the changes more besides.
func planted(t *testing.T, more ...machines.Change) string {
	text, number := markers[0], markers[1]
	const plain = "machines/plain.yaml"
	return machines.Crafted(t, append([]machines.Change{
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
      Chassis: {"@odata.id": /redfish/v1/Chassis/1}}`)}, more...)...)
}

// edited is the roost at dir with old replaced by new in its file, which must hold old.
func edited(t *testing.T, dir, file, old, new string) {
	t.Helper()
	data := string(readFile(t, dir, file))
	if !strings.Contains(data, old) {
		t.Fatalf("%s does not hold %q", file, old)
	}
	writeFile(t, dir, file, strings.Replace(data, old, new, 1))
}

// A capture is listed as unkeyed exactly where scaffold refuses it for its key: the BMC's image, or the level of a relayed
// controller that answered, that its family's key does not read, with what keeps the key from reading it. A relay that
// answered nothing, dark or absent, has no level to read. A proposal draws a relay's rule from the member the relay
// answered with its level, where the family has none.
func TestUnkeyed(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-081", func(t *testing.T) {
		const (
			family = "families/relayed.yaml"
			rule   = "  relays: {satellite: {role: satmgr, pointer: /FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n"
			relay  = "/key/relays/satellite"
		)
		member := func(old, new string) machines.Change {
			return machines.Replace("machines/relay.yaml", "    path: /redfish/v1/Managers/Board_0\n"+old,
				"    path: /redfish/v1/Managers/Board_0\n"+new)
		}
		for _, c := range []struct {
			name     string
			on       []string
			off      bool
			changes  []machines.Change
			old, new string // a change to the family in the roost
			at, why  string // the gap's pointer and its judgement, "" for no gap
		}{
			{name: "a relay whose level the key reads"},
			{name: "a relay that answered nothing", on: []string{"early"}},
			{name: "a relay dark with the host off", off: true},
			{name: "a family with no rule for the relay", old: rule, at: relay},
			{name: "a rule whose pattern does not cut the level", old: rule, new: strings.Replace(rule, "L[0-9]", "X[0-9]", 1),
				at: relay},
			{name: "a member the BMC answered in the relay's place", changes: []machines.Change{
				member("    style: relay\n", "    style: bmc\n")}, at: relay,
				why: "the capture holds no answer of this controller at the member the key reads: another answered it"},
			{name: "a member that gives no text", changes: []machines.Change{machines.Replace("machines/relay.yaml",
				"FirmwareVersion: SAT-L1}", "FirmwareVersion: 7}")}, at: relay,
				why: "the member the key reads gives no one text at its pointer"},
			{name: "an image the pattern does not cut", old: "pattern: '^RLY-(?P<line>", new: "pattern: '^XLY-(?P<line>",
				at: "/key/image", why: "the key's pattern does not cut the name the member gives: write one that does"},
			{name: "an image member the capture does not hold", old: "bmcimage: /redfish/v1/UpdateService/FirmwareInventory/BMC",
				new: "bmcimage: /redfish/v1/UpdateService/FirmwareInventory/Nowhere", at: "/key/image",
				why: "the capture holds no answer at the member the key reads"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Empty(t)
				from := ""
				if len(c.changes) > 0 {
					from = machines.Crafted(t, c.changes...)
				}
				switch {
				case c.off:
					authortest.CaptureOff(t, dir, cmp.Or(from, machines.Own(t)), "relay", "cap")
				case len(c.on) > 0:
					authortest.CaptureOf(t, dir, cmp.Or(from, machines.Own(t)), "relay", "cap", c.on...)
				default:
					authortest.Probed(t, dir, from, "relay", "cap")
				}
				if c.old != "" {
					edited(t, dir, family, c.old, c.new)
				}
				var want []string
				if c.at != "" {
					want = []string{author.Unkeyed + " " + c.at}
				}
				if got := gapsOf(t, dir, author.Unkeyed); !slices.Equal(got, want) {
					t.Errorf("gaps %v, want %v", got, want)
				}
				fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
				switch {
				case c.at == "" && len(fs) > 0:
					t.Errorf("proposed %+v, and there is no gap", fs)
				case c.why != "" && (len(fs) != 1 || fs[0].file != family || fs[0].at != c.at || fs[0].yaml != "" ||
					!slices.Equal(fs[0].judgements, []string{c.why})):
					t.Errorf("proposed %+v, want no value at %s and the judgement %q", fs, c.at, c.why)
				}
				before := written(t, dir)
				_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
				if refused := errors.Is(err, author.ErrKey); refused != (c.at != "") || !refused && err != nil {
					t.Errorf("Scaffold = %v, and the capture is listed as unkeyed: %v", err, c.at != "")
				}
				if after := written(t, dir); err != nil && !slices.Equal(before, after) {
					t.Errorf("a refused scaffold wrote %v", after)
				}
			})
		}
		t.Run("the rule proposed for a relay reads its level, and the capture then scaffolds", func(t *testing.T) {
			dir := probed(t, "relay")
			edited(t, dir, family, rule, "")
			want := "role: satmgr\npointer: \"/FirmwareVersion\"\npattern: \"(?P<version>[A-Za-z0-9][A-Za-z0-9._-]{0,63})\"\n"
			fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
			if len(fs) != 1 || fs[0].yaml != want || !slices.Equal(fs[0].judgements,
				[]string{"the pattern takes the whole name as the version: cut it shorter where the name holds more"}) {
				t.Errorf("proposed %+v, want %q with the judgement that the pattern takes the whole name", fs, want)
			}
			closes(t, dir, author.Unkeyed)
			if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if code, said := check(t, dir); code != 0 {
				t.Errorf("roost check exited %d: %s", code, said)
			}
		})
		t.Run("a family with no key is proposed a relay's rule only beside a model and a board", func(t *testing.T) {
			keyless := func(t *testing.T, dir string) {
				data := string(readFile(t, dir, family))
				i, j, k := strings.Index(data, "key:\n"), strings.Index(data, "defaults:\n"), strings.Index(data, "images:\n")
				if i < 0 || j < i || k < j {
					t.Fatalf("%s holds no key, defaults and images in order", family)
				}
				writeFile(t, dir, family, data[:i]+data[j:k])
			}
			dotted := machines.Replace("machines/relay.yaml", "Version: RLY-ALPHA-STD-L1.img", "Version: RLY-ALPHA-STD-1.1.img")
			dir := probed(t, "relay", dotted)
			keyless(t, dir)
			closes(t, dir, author.Unkeyed, author.ImageKey)
			dir = probed(t, "relay", dotted, machines.Replace("machines/relay.yaml", "      Model: SYN-SYS-1\n", ""))
			keyless(t, dir)
			fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
			want := []string{"the family's key names no model and board, which the controller's rule needs beside it: " +
				"write them first"}
			if len(fs) != 1 || fs[0].yaml != "" || !slices.Equal(fs[0].judgements, want) {
				t.Errorf("proposals %+v, want no value and the judgement %q", fs, want)
			}
		})
		t.Run("a relay that answered no member naming its level is judged, and proposed no rule", func(t *testing.T) {
			dir := probed(t, "relay", member("    style: relay\n", "    style: bmc\n"),
				machines.Replace("machines/relay.yaml", "    path: /redfish/v1/UpdateService/FirmwareInventory/Board_0\n"+
					"    style: relay\n", "    path: /redfish/v1/UpdateService/FirmwareInventory/Board_0\n    style: bmc\n"))
			edited(t, dir, family, rule, "")
			fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
			if len(fs) != 1 || fs[0].yaml != "" || !slices.Equal(fs[0].judgements,
				[]string{"no member the controller answered names its level: write its rule by hand"}) {
				t.Errorf("proposals %+v, want the rule judged with no value", fs)
			}
		})
	})
}

// stopped is the roost at dir with its sanitized capture name recorded as stopped before it completed, as a run cut short
// writes it.
func stopped(t *testing.T, dir, name string) {
	t.Helper()
	edited(t, dir, "captures/sanitized/"+name+"/capture.json", `"stop":"complete"`, `"stop":"max-requests"`)
}

// Over every capture of a roost, a capture the aids cannot read is judged alone, by name and in the words of its refusal,
// and the rest are read; named alone, it is still refused.
func TestJudgedAlone(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-088", func(t *testing.T) {
		const (
			family = "the capture is of a family the roost and tyto do not have"
			report = "the capture's sanitize report is missing or does not verify"
			cut    = family + ", and it did not complete, so capture tag cannot give it one"
		)
		dir := authortest.Empty(t)
		authortest.Probed(t, dir, "", "plain", "alpha")
		authortest.CaptureAs(t, dir, "plain", "beta", "")
		authortest.Capture(t, dir, "plain", "gamma")
		if err := os.Remove(filepath.Join(dir, "captures/sanitized/gamma.sanitize-report.json")); err != nil {
			t.Fatal(err)
		}
		authortest.CaptureAs(t, dir, "plain", "delta", "")
		stopped(t, dir, "delta")
		want := map[string]string{"alpha": "", "beta": family, "gamma": report, "delta": cut}
		t.Run("gaps lists each refused capture with why, and the others' gaps", func(t *testing.T) {
			all, err := author.Find(author.Request{Roost: dir})
			if err != nil || len(all) != 4 {
				t.Fatalf("Find = %+v, %v, want the four captures", all, err)
			}
			for _, g := range all {
				if g.Refused != want[g.Capture] || (g.Refused == "") == (len(g.Gaps) == 0) {
					t.Errorf("capture %s: refused %q with gaps %v, want %q, and gaps only where it is read", g.Capture,
						g.Refused, g.Gaps, want[g.Capture])
				}
				if line := g.Capture + "\trefused\t-\t1\t" + g.Refused + "\n"; g.Refused != "" && g.Text() != line {
					t.Errorf("capture %s is listed %q, want %q", g.Capture, g.Text(), line)
				}
			}
		})
		t.Run("propose judges each refused capture with why, and proposes for the others", func(t *testing.T) {
			all, err := author.Propose(author.Request{Roost: dir})
			if err != nil || len(all) != 4 {
				t.Fatalf("Propose = %+v, %v, want the four captures", all, err)
			}
			for _, p := range all {
				fs := fragments(t, p.Text())
				refused := of(fs, author.Refused)
				switch why := want[p.Capture]; {
				case why == "" && (len(refused) != 0 || len(fs) == 0):
					t.Errorf("capture %s: proposed %+v, want its proposals and no refusal", p.Capture, fs)
				case why != "" && (len(fs) != 1 || len(refused) != 1 || refused[0].yaml != "" ||
					!slices.Equal(refused[0].judgements, []string{why})):
					t.Errorf("capture %s: proposed %+v, want the judgement %q alone", p.Capture, fs, why)
				}
			}
		})
		t.Run("the command lists them and exits 1, in text and in --json", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := command.Main([]string{"roost", "gaps", "--roost", dir}, &stdout, &stderr)
			if code != int(exit.Findings) || !strings.Contains(stdout.String(), "\nbeta\trefused\t-\t1\t"+family+"\n") {
				t.Errorf("exited %d, printing %q and saying %q", code, stdout.String(), stderr.String())
			}
			stdout.Reset()
			code = command.Main([]string{"roost", "gaps", "--roost", dir, "--json"}, &stdout, &stderr)
			gamma := `{"capture":"gamma","gaps":[],"refused":"` + report + `"}`
			if code != int(exit.Findings) || !strings.Contains(stdout.String(), gamma) {
				t.Errorf("exited %d, printing %q", code, stdout.String())
			}
		})
		t.Run("a roost whose one capture is refused lists it and exits 1", func(t *testing.T) {
			only := authortest.Empty(t)
			authortest.CaptureAs(t, only, "plain", "beta", "")
			var stdout, stderr bytes.Buffer
			code := command.Main([]string{"roost", "gaps", "--roost", only}, &stdout, &stderr)
			if code != int(exit.Findings) || stdout.String() != "beta\trefused\t-\t1\t"+family+"\n" {
				t.Errorf("exited %d, printing %q and saying %q", code, stdout.String(), stderr.String())
			}
		})
		t.Run("a capture the importer refuses is listed in the importer's words", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			authortest.Probed(t, dir, "", "plain", "alpha")
			if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			sets, err := filepath.Glob(filepath.Join(dir, "platforms/scaf/controllers/bmc/*.yaml"))
			if err != nil || len(sets) != 1 {
				t.Fatalf("sets %v, %v, want one", sets, err)
			}
			at, _ := filepath.Rel(dir, sets[0])
			edited(t, dir, at, "  - sanitized: cap\n",
				"  - sanitized: cap\n    defects:\n      - path: /redfish/v1\n        breaks: duplicate-name\n")
			all, err := author.Find(author.Request{Roost: dir})
			if err != nil || len(all) != 2 || all[1].Capture != "cap" ||
				!strings.HasPrefix(all[1].Refused, "importer: a declared defect does not hold") || all[0].Refused != "" {
				t.Errorf("Find = %+v, %v, want cap refused as the importer refuses it, and alpha read", all, err)
			}
		})
		t.Run("a verify finding refuses the run, as it is no gap", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "plain", "alpha")
			authortest.Probed(t, dir, machines.Crafted(t, machines.Replace("machines/plain.yaml", "      Name: System\n",
				"      Name: System\n      Model: LEAKY9\n")), "plain", "beta")
			list := filepath.Join(t.TempDir(), "deny")
			if err := os.WriteFile(list, []byte("LEAKY9\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := author.Find(author.Request{Roost: dir, Denylist: list}); !errors.Is(err, author.ErrFinding) ||
				!strings.HasSuffix(err.Error(), ": capture beta") {
				t.Errorf("Find = %v, want %v of beta", err, author.ErrFinding)
			}
			if _, err := author.Propose(author.Request{Roost: dir, Denylist: list}); !errors.Is(err, author.ErrFinding) {
				t.Errorf("Propose = %v, want %v", err, author.ErrFinding)
			}
			var stdout, stderr bytes.Buffer
			code := command.Main([]string{"roost", "gaps", "--roost", dir, "--denylist", list}, &stdout, &stderr)
			if code != int(exit.Policy) || stdout.Len() != 0 {
				t.Errorf("exited %d, printing %q and saying %q", code, stdout.String(), stderr.String())
			}
		})
		t.Run("a capture whose marker cannot be looked for refuses the run", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a directory its mode shuts")
			}
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "plain", "alpha")
			authortest.Probed(t, dir, "", "plain", "beta")
			shut := filepath.Join(dir, "captures/sanitized/beta")
			if err := os.Chmod(shut, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(shut, 0o700) })
			if _, err := author.Find(author.Request{Roost: dir}); !errors.Is(err, author.ErrMarker) {
				t.Errorf("Find = %v, want %v", err, author.ErrMarker)
			}
		})
		t.Run("a refused capture named alone is still refused", func(t *testing.T) {
			if _, err := author.Find(author.Request{Roost: dir, Capture: "beta"}); !errors.Is(err, author.ErrFamily) {
				t.Errorf("Find = %v, want %v", err, author.ErrFamily)
			}
			if _, err := author.Propose(author.Request{Roost: dir, Capture: "gamma"}); !errors.Is(err, author.ErrReport) {
				t.Errorf("Propose = %v, want %v", err, author.ErrReport)
			}
		})
	})
}

// A relay whose name the family's key does not cut is proposed a pattern that cuts it, fitted to the name every capture of
// the family gives: the family's own pattern with its version widened where that cuts them, else the word of the name that
// reads as a level, the one that differs between the captures where one does. Once the pattern is in, the capture scaffolds.
func TestRelayPattern(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-092", func(t *testing.T) {
		const (
			family = "families/relayed.yaml"
			rule   = "  relays: {satellite: {role: satmgr, pointer: /FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n"
			at     = "/key/relays/satellite"
			word   = `(?P<version>[A-Za-z0-9][A-Za-z0-9._-]{0,63})`
			sep    = `[^A-Za-z0-9._-]`
		)
		named := func(name string) machines.Change {
			return machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1}", `FirmwareVersion: "`+name+`"}`)
		}
		nth := func(k int) string {
			return sep + `*(?:[A-Za-z0-9._-]+` + sep + `+){` + strconv.Itoa(k) + `}` + word + `(?:` + sep + `.*)?`
		}
		wordOf := func(k int) string {
			return "the pattern cuts word " + strconv.Itoa(k+1) + " of the name as the version: check it is the firmware's " +
				"version"
		}
		for _, c := range []struct {
			name           string
			old, new       string // the family's relay rule, as it is made
			names          []string
			pattern, level string
			why            string
		}{
			{"a rule whose version group does not take the level", rule, strings.Replace(rule, "L[0-9]", "X[0-9]", 1),
				[]string{"SAT-L1"}, "^SAT-" + word + "$", "L1",
				"the family's pattern is kept, its version widened to any word: narrow it to the versions the member gives"},
			{"a rule beside a name of words", rule, strings.Replace(rule, "L[0-9]", "X[0-9]", 1),
				[]string{"SAT 1.4.2 (build 7)"}, nth(1), "1.4.2", wordOf(1)},
			{"no rule, and a name of words", rule, "", []string{"SAT 1.4.2 (build 7)"}, nth(1), "1.4.2", wordOf(1)},
			{"no rule, and a name whose first word with a digit is not dotted", rule, "", []string{"SAT-X 2 r5"}, nth(1),
				"2", wordOf(1)},
			{"no rule, and two captures whose names differ in a dotted version", rule, "",
				[]string{"HMC 1.2.3", "HMC 1.4.0"}, nth(1), "1.2.3", wordOf(1)},
			{"no rule, and two captures that give one name", rule, "",
				[]string{"SAT 1.4.2 (build 7)", "SAT 1.4.2 (build 7)"}, nth(1), "1.4.2", wordOf(1)},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Empty(t)
				for i, n := range c.names {
					authortest.Probed(t, dir, machines.Crafted(t, named(n)), "relay", []string{"cap", "other"}[i])
				}
				edited(t, dir, family, c.old, c.new)
				fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
				want, mode, place := strconv.Quote(c.pattern)+"\n", "replaces", at+"/pattern"
				if c.new == "" {
					want, mode, place = "role: satmgr\npointer: \"/FirmwareVersion\"\npattern: "+want, "at", at
				}
				if len(fs) != 1 || fs[0].file != family || fs[0].mode != mode || fs[0].at != place || fs[0].yaml != want ||
					!slices.Equal(fs[0].judgements, []string{c.why}) {
					t.Fatalf("proposed %+v, want %q %s %s with the judgement %q", fs, want, mode, place, c.why)
				}
				closes(t, dir, author.Unkeyed)
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "platforms/scaf/controllers/satellite", c.level+".yaml")); err != nil {
					t.Errorf("the relay is not at the level %s: %v", c.level, err)
				}
				if code, said := check(t, dir); code != 0 {
					t.Errorf("roost check exited %d: %s", code, said)
				}
			})
		}
		const (
			noWord   = "no word of the name the member gives reads as a version: write the pattern by hand"
			unitsOwn = "a word of the name the member gives may be a unit's own, as a serial is, and is not proposed as the " +
				"version: write the pattern by hand"
			differs = "the names the member gives differ between the captures in a word no dotted version explains, so " +
				"none is proposed: write the pattern by hand"
		)
		for _, j := range []struct {
			name  string
			names []string
			units []string
			why   string
		}{
			{"a name no word of which reads as a level", []string{"SAT (none)"}, nil, noWord},
			{"two units on one level whose names differ in a serial", []string{"SAT 1.4.2 SN0001", "SAT 1.4.2 SN0002"},
				[]string{"u1", "u2"}, unitsOwn},
			{"two units whose names differ in a version and a serial", []string{"1.2.3 SN0001", "1.4.0 SN0002"},
				[]string{"u1", "u2"}, unitsOwn},
			{"two captures whose names differ past a shared level", []string{"SAT 1.4.2 (build 7)", "SAT 1.4.2 (build 9)"},
				nil, differs},
		} {
			for _, c := range []struct{ name, new string }{{"with a rule", strings.Replace(rule, "L[0-9]", "X[0-9]", 1)},
				{"with no rule", ""}} {
				t.Run(j.name+" is judged, "+c.name, func(t *testing.T) {
					dir := authortest.Empty(t)
					for i, n := range j.names {
						name := []string{"cap", "other"}[i]
						// The inventory's member is the BMC's, so that the manager's name is the one a rule could be
						// drawn over.
						authortest.Probed(t, dir, machines.Crafted(t, named(n), machines.Replace("machines/relay.yaml",
							"    path: /redfish/v1/UpdateService/FirmwareInventory/Board_0\n    style: relay\n",
							"    path: /redfish/v1/UpdateService/FirmwareInventory/Board_0\n    style: bmc\n")), "relay", name)
						if j.units != nil {
							unit(t, dir, name, j.units[i])
						}
					}
					edited(t, dir, family, rule, c.new)
					fs := of(fragments(t, proposals(t, dir)), author.Unkeyed)
					if len(fs) != 1 || fs[0].yaml != "" || fs[0].mode != "at" ||
						!slices.Equal(fs[0].judgements, []string{j.why}) {
						t.Errorf("proposed %+v, want no value, no replacement, and the judgement %q", fs, j.why)
					}
				})
			}
		}
	})
}
