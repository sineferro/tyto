// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/yamlread"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/command"
)

// check is tyto roost check on dir, and what it exited with and said.
func check(t *testing.T, dir string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := command.Main([]string{"roost", "check", dir}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// scaffolded is a roost holding the sanitized capture of the test roost's machine as cap, and a scaffold of it as
// platform tree scaf.
func scaffolded(t *testing.T, machine string) (dir string, res author.Result) {
	t.Helper()
	dir = authortest.Roost(t, machine, "cap")
	res, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
	if err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	return dir, res
}

// tree is the platform tree scaf of the roost at dir, loaded at its one bundle as roost check loads it.
func tree(t *testing.T, dir string) *platform.Platform {
	t.Helper()
	p, err := platform.Load(os.DirFS(filepath.Join(dir, "platforms", "scaf")), platform.Selection{Bundle: "b1"})
	if err != nil {
		t.Fatalf("the scaffolded tree does not load: %v", err)
	}
	return p
}

func TestScaffold(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-012", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		res, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
		if err != nil || !slices.Contains(res.Files, "machines/mach.yaml") {
			t.Fatalf("Scaffold = %v, %v, want the machine file among the files", res, err)
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d on a scaffold with a machine: %s", code, said)
		}
		data, err := os.ReadFile(filepath.Join(dir, "machines/mach.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := machinefile.Read(data)
		if err != nil {
			t.Fatalf("the machine file does not read back: %v", err)
		}
		if m.Family != "relayed" || m.Platform != "scaf" || len(m.Resources) == 0 {
			t.Errorf("machine of family %q, platform %q and %d resources", m.Family, m.Platform, len(m.Resources))
		}
		for style, digits := range map[string]int{"bmc": 16, "satellite": 10} {
			if e := m.Styles[style].ETag; e == nil || e.Digits != digits || !e.Quoted {
				t.Errorf("style %s has the ETag %+v, want %d quoted digits as the capture's answers have", style, e, digits)
			}
		}
		t.Run("a machine that is no id is refused", func(t *testing.T) {
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "other", Machine: "../x"})
			if !errors.Is(err, author.ErrTree) {
				t.Errorf("Scaffold = %v, want %v", err, author.ErrTree)
			}
		})
	})

	t.Run("T-ROOST-001", func(t *testing.T) {
		dir, res := scaffolded(t, "relay")
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d on the scaffold of %v: %s", code, res.Files, said)
		}
		status := serve(t, dir, "scaf")
		validity, _ := status["runValidity"].(map[string]any)
		var provisional []string
		for _, kind := range []string{"source", "divergences"} {
			rows, _ := validity[kind].([]any)
			for _, r := range rows {
				if row, _ := r.(map[string]any); row["from"] == "provisional" {
					name, _ := row["name"].(string)
					if name == "" {
						name, _ = row["kind"].(string)
					}
					provisional = append(provisional, name)
				}
			}
		}
		for _, want := range []string{"scaffolded-signals", "host power delay"} {
			if !slices.Contains(provisional, want) {
				t.Errorf("status lists the stand-ins %v, not %q", provisional, want)
			}
		}
	})

	t.Run("T-ROOST-002", func(t *testing.T) {
		t.Run("a capture of a relay gives a relayed controller and a join", func(t *testing.T) {
			dir, _ := scaffolded(t, "relay")
			p := tree(t, dir)
			sat, ok := p.Topology.Controllers["satellite"]
			if !ok || sat.Family != "" || len(sat.Exposed) != 0 {
				t.Errorf("controllers %v: want satellite, with no family and exposed on no network", p.Topology.Controllers)
			}
			want := platform.Join{From: "bmc", To: "satellite", Mode: platform.Redirect, Readiness: platform.HostBootComplete}
			if !slices.Contains(p.Topology.Joins, want) {
				t.Errorf("joins %v do not hold %v", p.Topology.Joins, want)
			}
		})
		t.Run("a capture with no relay gives none", func(t *testing.T) {
			dir, _ := scaffolded(t, "plain")
			p := tree(t, dir)
			if len(p.Topology.Controllers) != 1 || len(p.Topology.Joins) != 0 {
				t.Errorf("topology %+v: want the BMC alone", p.Topology)
			}
		})
	})

	t.Run("T-ROOST-003", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			change func(t *testing.T, dir string)
			want   error
		}{
			{"a file that is there already", func(t *testing.T, dir string) {
				writeFile(t, dir, "platforms/scaf/bundles/b1.yaml", "kept\n")
			}, author.ErrExists},
			{"a capture that carries the marker", func(t *testing.T, dir string) {
				writeFile(t, dir, "captures/sanitized/cap/UNSANITIZED", "{}\n")
			}, importer.ErrUnsanitized},
			{"a capture with no report", func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "captures/sanitized/cap.sanitize-report.json")); err != nil {
					t.Fatal(err)
				}
			}, author.ErrReport},
			{"a capture whose report lists a rule file the roost lacks", func(t *testing.T, dir string) {
				at := filepath.Join(dir, "captures/sanitized/cap.sanitize-report.json")
				data, err := os.ReadFile(at)
				if err != nil {
					t.Fatal(err)
				}
				var report map[string]any
				if err := json.Unmarshal(data, &report); err != nil {
					t.Fatal(err)
				}
				report["rules"] = append(report["rules"].([]any),
					map[string]any{"name": "absent", "version": 1, "sha256": strings.Repeat("0", 64)})
				if data, err = json.Marshal(report); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}, author.ErrReport},
			{"a machine file that is there already", func(t *testing.T, dir string) {
				writeFile(t, dir, "machines/mach.yaml", "kept\n")
			}, author.ErrExists},
			{"a capture of a family the roost lacks", func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "families/relayed.yaml")); err != nil {
					t.Fatal(err)
				}
			}, author.ErrFamily},
			{"a capture the roost does not hold", func(t *testing.T, dir string) {
				if err := os.RemoveAll(filepath.Join(dir, "captures/sanitized/cap")); err != nil {
					t.Fatal(err)
				}
			}, author.ErrCapture},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Roost(t, "relay", "cap")
				c.change(t, dir)
				before := written(t, dir)
				_, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
				if !errors.Is(err, c.want) {
					t.Fatalf("Scaffold = %v, want %v", err, c.want)
				}
				if after := written(t, dir); !slices.Equal(before, after) {
					t.Errorf("the roost holds the files %v, and held %v before", after, before)
				}
				if _, err := os.Stat(filepath.Join(dir, "platforms/scaf/topology.yaml")); err == nil {
					t.Error("a scaffold that was refused left its topology")
				}
			})
		}
		t.Run("a file that is there already is left as it was", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			writeFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", "kept\n")
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
			if !errors.Is(err, author.ErrExists) {
				t.Fatalf("Scaffold = %v, want %v", err, author.ErrExists)
			}
			if got, _ := os.ReadFile(filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml")); string(got) != "kept\n" {
				t.Error("a file that was there is changed")
			}
			for _, left := range []string{"topology.yaml", "hardware.yaml", "bundles"} {
				if _, err := os.Stat(filepath.Join(dir, "platforms/scaf", left)); err == nil {
					t.Errorf("a refused scaffold left %s", left)
				}
			}
		})
		t.Run("a directory is taken for the capture only where it is one of the roost's", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			elsewhere := filepath.Join(t.TempDir(), "cap")
			if err := os.CopyFS(elsewhere, os.DirFS(filepath.Join(dir, "captures/sanitized/cap"))); err != nil {
				t.Fatal(err)
			}
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: elsewhere, Platform: "scaf"})
			if !errors.Is(err, author.ErrCapture) {
				t.Errorf("a capture outside the roost: Scaffold = %v, want %v", err, author.ErrCapture)
			}
			res, err := author.Scaffold(t.Context(),
				author.Request{Roost: dir, Capture: filepath.Join(dir, "captures/sanitized/cap"),
					Platform: "scaf"})
			if err != nil || len(res.Files) == 0 {
				t.Errorf("the roost's own directory of the capture: Scaffold = %v, %v", res, err)
			}
		})
	})

	t.Run("T-ROOST-004", func(t *testing.T) {
		dir, res := scaffolded(t, "relay")
		kinds := map[string]any{"topology.yaml": new(platform.Topology), "hardware.yaml": new(platform.Hardware),
			"bundles/b1.yaml": new(platform.Bundle), "divergences.yaml": new(platform.Divergences),
			"controllers/bmc/L1.yaml": new(platform.ControllerSet), "controllers/satellite/L1.yaml": new(platform.ControllerSet)}
		kindNames := map[string]string{"topology.yaml": "Topology", "hardware.yaml": "Hardware", "bundles/b1.yaml": "Bundle",
			"divergences.yaml": "Divergences", "controllers/bmc/L1.yaml": "ControllerSet",
			"controllers/satellite/L1.yaml": "ControllerSet"}
		y := yamlread.New(yamlread.Limits{Bytes: 1 << 20, Files: 64, Total: 8 << 20, Nodes: 1 << 20, Width: 1 << 15, Depth: 64,
			KeyWork: 1 << 30})
		for _, f := range res.Files {
			rel := strings.TrimPrefix(f, "platforms/scaf/")
			data, err := y.File(os.DirFS(dir), f)
			if err != nil {
				t.Errorf("%s: %v", f, err)
				continue
			}
			var doc *yaml.Node
			show := func(is *yaml.Node) error { doc = is; return nil }
			if err := y.Document(data, kindNames[rel], kinds[rel], show); err != nil {
				t.Errorf("%s does not read back through the strict reader: %v", f, err)
				continue
			}
			if at := zeroed(doc, ""); len(at) > 0 {
				t.Errorf("%s writes a zero it should leave out, at %v", f, at)
			}
		}
	})
}

// zeroed lists the places of doc that write a value the format reads as left out: an empty string, a null, a zero, false,
// an empty mapping or sequence, except the computers a hardware file names, which are empty mappings by their nature.
func zeroed(n *yaml.Node, at string) []string {
	var out []string
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			out = append(out, zeroed(c, at)...)
		}
	case yaml.MappingNode:
		if len(n.Content) == 0 {
			return []string{at}
		}
		for i := 0; i < len(n.Content); i += 2 {
			out = append(out, zeroed(n.Content[i+1], at+"/"+n.Content[i].Value)...)
		}
	case yaml.SequenceNode:
		if len(n.Content) == 0 {
			return []string{at}
		}
		for i, c := range n.Content {
			out = append(out, zeroed(c, at+"/"+string(rune('0'+i%10)))...)
		}
	case yaml.ScalarNode:
		if slices.Contains([]string{"", "null", "~", "0", "false"}, n.Value) {
			out = append(out, at)
		}
	}
	return slices.DeleteFunc(out, func(p string) bool { return strings.HasPrefix(p, "/computers/") })
}

func writeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	at := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// written lists the files under the roost but its captures and families, relative to it.
func written(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !strings.HasPrefix(p, "captures") && !strings.HasPrefix(p, "families") {
			out = append(out, filepath.ToSlash(p))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A join falls back to answering always where the capture shows no boot to wait on, a stand-in that status lists as
// provisional. Which relays a capture may answer for is the profile's that the capture's image selects, not the family's
// defaults.
func TestScaffoldDarkRelay(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-042", func(t *testing.T) {
		early := func(t *testing.T) string {
			t.Helper()
			dir := authortest.Empty(t)
			authortest.Capture(t, dir, "relay", "cap", "early")
			return dir
		}
		t.Run("a join falls back to answering always where the capture shows no boot to wait on, listed as provisional",
			func(t *testing.T) {
				const progress = "      BootProgress: {LastState: OSRunning}\n"
				for _, c := range []struct{ name, with string }{
					{"no boot progress", ""},
					{"a boot progress of none", "      BootProgress: {LastState: None}\n"},
				} {
					t.Run(c.name, func(t *testing.T) {
						dir := authortest.Empty(t)
						from := machines.Crafted(t, machines.Replace("machines/relay.yaml", progress, c.with))
						authortest.CaptureOf(t, dir, from, "relay", "cap")
						if _, err := author.Scaffold(t.Context(),
							author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
							t.Fatalf("Scaffold = %v", err)
						}
						if code, said := check(t, dir); code != 0 {
							t.Fatalf("roost check exited %d: %s", code, said)
						}
						want := platform.Join{From: "bmc", To: "satellite", Mode: platform.Redirect, Readiness: platform.Always}
						if p := tree(t, dir); !slices.Contains(p.Topology.Joins, want) {
							t.Errorf("joins %v do not hold %v", p.Topology.Joins, want)
						}
						if got := provisional(serve(t, dir, "scaf")); !slices.Contains(got, "relay-readiness") {
							t.Errorf("status lists %v as provisional: want the readiness", got)
						}
					})
				}
			})
		t.Run("a profile that relays nothing at the capture's image gives no relay", func(t *testing.T) {
			dir := early(t)
			data := string(readFile(t, dir, "families/relayed.yaml"))
			const row = "    version: L1\n"
			if !strings.HasSuffix(data, row) {
				t.Fatal("the family's image row is not where the test expects it")
			}
			writeFile(t, dir, "families/relayed.yaml", data+"    profile: {relays: {satellite: null}}\n")
			if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d: %s", code, said)
			}
			if p := tree(t, dir); len(p.Topology.Controllers) != 1 || len(p.Topology.Joins) != 0 {
				t.Errorf("topology %+v: want the BMC alone", p.Topology)
			}
		})
		t.Run("a capture that relays a controller its image's profile drops is refused with nothing written", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			writeFile(t, dir, "families/relayed.yaml", string(readFile(t, dir, "families/relayed.yaml"))+
				"    profile: {relays: {satellite: null}}\n")
			before := written(t, dir)
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
			if !errors.Is(err, author.ErrRelays) {
				t.Errorf("Scaffold = %v, want %v", err, author.ErrRelays)
			}
			if after := written(t, dir); !slices.Equal(before, after) {
				t.Errorf("the roost holds %v, and held %v before", after, before)
			}
		})
	})
}

// provisional is the kinds of the divergences a node's status lists as provisional.
func provisional(status map[string]any) []string {
	validity, _ := status["runValidity"].(map[string]any)
	rows, _ := validity["divergences"].([]any)
	var out []string
	for _, r := range rows {
		if row, _ := r.(map[string]any); row["from"] == "provisional" {
			kind, _ := row["kind"].(string)
			out = append(out, kind)
		}
	}
	return out
}

// A boot completes at the state the capture shows only where the host is on and past its POST: a host that is off shows a
// last state left from before, and a host mid-POST shows a stage, not where its boot ends. Where neither is shown, the tree
// models no boot progress, and what is written still checks.
func TestScaffoldBootCompletion(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-046", func(t *testing.T) {
		const progress = "      BootProgress: {LastState: OSRunning}\n"
		for _, c := range []struct {
			name string
			add  func(t *testing.T, dir string)
			want string
		}{
			{"a host on, past its POST", func(t *testing.T, dir string) {
				authortest.Capture(t, dir, "relay", "cap")
			}, "OSRunning"},
			{"a host off that shows a state past its POST", func(t *testing.T, dir string) {
				authortest.CaptureOf(t, dir, machines.Crafted(t, powerOf("Off"),
					machines.Replace("machines/plain.yaml", "      PowerState: \"Off\"\n",
						"      PowerState: \"Off\"\n      BootProgress: {LastState: OSRunning}\n")), "plain", "cap")
			}, ""},
			{"a relayed host off that shows a state past its POST", func(t *testing.T, dir string) {
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
			}, ""},
			{"a host mid-POST", func(t *testing.T, dir string) {
				authortest.CaptureOf(t, dir, machines.Crafted(t, machines.Replace("machines/relay.yaml", progress,
					"      BootProgress: {LastState: MemoryInitializationStarted}\n")), "relay", "cap", "early")
			}, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Empty(t)
				c.add(t, dir)
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d: %s", code, said)
				}
				p := tree(t, dir)
				if got := p.Hardware.Hosts["host"].Complete; got != c.want {
					t.Errorf("the host completes its boot at %q, want %q", got, c.want)
				}
				if booting := p.Booting("bmc"); booting != (c.want != "") {
					t.Errorf("the tree models a boot progress: %v, want %v", booting, c.want != "")
				}
			})
		}
	})
}

// A relayed controller that answered is at the level its family's key reads from the capture. A capture whose relay's
// level the key does not read can be keyed by no tree, so the scaffold refuses it, as it refuses an image the key does not
// read, and writes nothing.
func TestScaffoldRelayLevel(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-043", func(t *testing.T) {
		const rule = "  relays: {satellite: {role: satmgr, pointer: /FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n"
		edited := func(t *testing.T, dir, file, old, new string) {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), old) {
				t.Fatalf("%s does not hold what the test changes", file)
			}
			writeFile(t, dir, file, strings.Replace(string(data), old, new, 1))
		}
		for _, c := range []struct{ name, new string }{
			{"a family whose key reads no level of the relay", ""},
			{"a family whose key does not cut the relay's level", strings.Replace(rule, "L[0-9]", "X[0-9]", 1)},
		} {
			t.Run(c.name+" is refused with nothing written", func(t *testing.T) {
				dir := authortest.Roost(t, "relay", "cap")
				edited(t, dir, "families/relayed.yaml", rule, c.new)
				before := written(t, dir)
				_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
				if !errors.Is(err, author.ErrKey) {
					t.Errorf("Scaffold = %v, want %v", err, author.ErrKey)
				}
				if after := written(t, dir); !slices.Equal(before, after) {
					t.Errorf("the roost holds %v, and held %v before", after, before)
				}
			})
		}
	})
}

// A machine file is held to the bounds of the machine reader, not to those of a platform tree's file, so a capture of more
// than a tree's file holds still scaffolds a machine that roost check reads; and with the roost's machines, to the budgets
// they share.
func TestScaffoldLargeMachine(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-044", func(t *testing.T) {
		const n = 1200
		var members, resources strings.Builder
		for i := range n {
			at := fmt.Sprintf("/redfish/v1/Chassis/1/Sensors/S%04d", i)
			fmt.Fprintf(&members, "%s, ", at)
			fmt.Fprintf(&resources, "  - path: %s\n    style: bmc\n    allow: GET\n    build: Sensor\n    version: v1_14_0\n"+
				"    body: {Name: Sensor %d, ReadingType: Temperature, Reading: %d.5, ReadingUnits: Cel,\n"+
				"      Description: %s, Chassis: {\"@odata.id\": /redfish/v1/Chassis/1}}\n", at, i, 20+i%40,
				strings.Repeat("a reading the synthetic machine gives ", 6))
		}
		dir := authortest.Empty(t)
		authortest.CaptureOf(t, dir, machines.Crafted(t,
			machines.Replace("machines/plain.yaml", `body: {Name: Chassis, ChassisType: RackMount, PowerState: "On"}`,
				`body: {Name: Chassis, ChassisType: RackMount, PowerState: "On", `+
					`Sensors: {"@odata.id": /redfish/v1/Chassis/1/Sensors}}`),
			machines.Replace("machines/plain.yaml", "  - path: /redfish/v1/Managers\n",
				"  - path: /redfish/v1/Chassis/1/Sensors\n    style: bmc\n    allow: GET\n"+
					"    collection: {type: SensorCollection, name: Sensors, members: ["+
					strings.TrimSuffix(members.String(), ", ")+"]}\n"+resources.String()+"  - path: /redfish/v1/Managers\n")),
			"plain", "cap")
		res, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
		if err != nil {
			t.Fatalf("Scaffold = %v", err)
		}
		fi, err := os.Stat(filepath.Join(dir, "machines/mach.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() <= 384<<10 {
			t.Fatalf("the machine file is %d bytes, no more than a tree's file may be: the test proves nothing", fi.Size())
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d on the scaffold of %v: %s", code, res.Files, said)
		}
		// A roost's machines share its budgets, so a machine that fits its own file is refused where the roost's are full.
		own := readFile(t, machines.Own(t), "machines/plain.yaml")
		for _, c := range []struct {
			there int
			want  error
		}{{255, nil}, {256, author.ErrBounds}} {
			t.Run(fmt.Sprintf("%d machines there", c.there), func(t *testing.T) {
				dir := authortest.Roost(t, "plain", "cap")
				for i := range c.there {
					writeFile(t, dir, fmt.Sprintf("machines/m%03d.yaml", i), string(own))
				}
				before := written(t, dir)
				_, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
				if !errors.Is(err, c.want) {
					t.Fatalf("Scaffold = %v, want %v", err, c.want)
				}
				if after := written(t, dir); c.want != nil && !slices.Equal(before, after) {
					t.Errorf("a refused scaffold wrote %d entries", len(after)-len(before))
				}
			})
		}
	})
}

// A machine's host power is what its file says, so a set that names the machine in place of a capture of the host off
// carries no tag of its power.
func TestScaffoldMachineOff(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-045", func(t *testing.T) {
		dir := authortest.Empty(t)
		authortest.CaptureOf(t, dir, machines.Crafted(t, powerOf("Off")), "plain", "cap")
		if _, err := author.Scaffold(t.Context(),
			author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"}); err != nil {
			t.Fatalf("Scaffold = %v", err)
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d on the scaffold of a host that is off, with a machine: %s", code, said)
		}
		m, err := machinefile.Read(readFile(t, dir, "machines/mach.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(readFile(t, dir, "machines/mach.yaml")), `PowerState: "Off"`) || m.Platform != "scaf" {
			t.Error("the machine file does not hold the host off, as the capture shows it")
		}
	})
}

func readFile(t *testing.T, dir, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A scaffold with a machine lists the capture first, its primary, and the machine beside it: compare holds the tree to the
// capture, and scenarios start the machine. Without one the set lists the capture alone.
func TestScaffoldMachineAndCapture(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-083", func(t *testing.T) {
		levels := map[string]string{"satellite": "L1"}
		for _, c := range []struct {
			machine string
			want    []platform.Capture
		}{
			{"mach", []platform.Capture{{Sanitized: "cap", Levels: levels}, {Machine: "mach", Levels: levels}}},
			{"", []platform.Capture{{Sanitized: "cap", Levels: levels}}},
		} {
			t.Run("machine "+c.machine, func(t *testing.T) {
				dir := authortest.Roost(t, "relay", "cap")
				_, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: c.machine})
				if err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				if got := tree(t, dir).Sets["bmc"].Captures; !reflect.DeepEqual(got, c.want) {
					t.Errorf("the set lists %+v, want %+v", got, c.want)
				}
				if got := gapsOf(t, dir, author.Untagged, author.Unlinked); len(got) != 0 {
					t.Errorf("gaps %v, want the capture followed through the set", got)
				}
				var stdout, stderr bytes.Buffer
				code := command.Main([]string{"roost", "compare", dir}, &stdout, &stderr)
				if code != 0 || stdout.String() != "scaf/bmc/L1: same\n" {
					t.Errorf("roost compare exited %d and printed %q, %q: want the set the same as its capture", code,
						stdout.String(), stderr.String())
				}
			})
		}
		t.Run("a capture beside a set of a machine and a capture is untagged, not unlinked, and its measures are listed",
			func(t *testing.T) {
				dir := authortest.Roost(t, "relay", "first")
				_, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "first", Platform: "scaf", Machine: "mach"})
				if err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				authortest.Capture(t, dir, "relay", "cap")
				got := gapsOf(t, dir, author.Untagged, author.Unlinked, author.Quantity)
				if !slices.Equal(gapsOf(t, dir, author.Untagged, author.Unlinked), []string{author.Untagged + " /captures"}) ||
					!slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, author.Quantity+" ") }) {
					t.Errorf("gaps %v, want the capture untagged with its measures, and no set unlinked", got)
				}
			})
	})
}

// A scaffold writes the controllers the capture shows: one that answered at the level it shows, and one dark in it, which
// shows a trace and no answer, at a stand-in level with its divergence. A relay the capture shows no trace of is of a
// machine without one, and the tree is the BMC's alone. A tree without a controller the capture answered for is still
// refused for it.
func TestScaffoldAnsweredControllers(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-084", func(t *testing.T) {
		const dark = "the relay answered nothing in the capture: its level is a stand-in no capture shows"
		for _, c := range []struct {
			name   string
			add    func(t *testing.T, dir string)
			want   []string
			levels map[string]string // the levels of the capture's entry
			dark   bool
		}{
			{"a capture whose relay answered", func(t *testing.T, dir string) { authortest.Capture(t, dir, "relay", "cap") },
				[]string{"bmc", "satellite"}, map[string]string{"satellite": "L1"}, false},
			{"a capture whose relay is dark with the host off", func(t *testing.T, dir string) {
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
			}, []string{"bmc", "satellite"}, nil, true},
			{"a capture that shows no trace of the relay", func(t *testing.T, dir string) {
				authortest.Capture(t, dir, "relay", "cap", "early")
			}, []string{"bmc"}, nil, false},
		} {
			for _, mach := range []string{"", "mach"} {
				t.Run(c.name+", machine "+mach, func(t *testing.T) {
					dir := authortest.Empty(t)
					c.add(t, dir)
					res, err := author.Scaffold(t.Context(),
						author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: mach})
					if err != nil {
						t.Fatalf("Scaffold = %v", err)
					}
					if code, said := check(t, dir); code != 0 {
						t.Fatalf("roost check exited %d: %s", code, said)
					}
					p := tree(t, dir)
					if got := slices.Sorted(maps.Keys(p.Topology.Controllers)); !slices.Equal(got, c.want) {
						t.Errorf("topology controllers %v, want %v", got, c.want)
					}
					if got := p.Sets["bmc"].Captures[0].Levels; !maps.Equal(got, c.levels) {
						t.Errorf("the capture's levels %v, want %v", got, c.levels)
					}
					divergences, _ := os.ReadFile(filepath.Join(dir, "platforms/scaf/divergences.yaml"))
					if got := bytes.Contains(divergences, []byte(dark)); got != c.dark {
						t.Errorf("divergences:\n%s\nwant the dark relay's stand-in %v", divergences, c.dark)
					}
					if len(c.want) == 1 && (len(p.Topology.Joins) != 0 || bytes.Contains(divergences, []byte("satellite")) ||
						slices.ContainsFunc(res.Files, func(f string) bool { return strings.Contains(f, "satellite") })) {
						t.Errorf("joins %v and files %v: want no relay, and no stand-in of one", p.Topology.Joins, res.Files)
					}
				})
			}
		}
		t.Run("a host-on capture is placed in the tree a host-off capture of its relay made, and the roost takes it",
			func(t *testing.T) {
				dir := authortest.Empty(t)
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "first")
				if _, err := author.Scaffold(t.Context(),
					author.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				authortest.Probed(t, dir, "", "relay", "cap")
				want := "- sanitized: cap\n  levels:\n    satellite: L1\n"
				if got := yamlOf(fragments(t, proposals(t, dir)), author.Untagged, "/captures"); got != want {
					t.Errorf("proposed %q, want %q", got, want)
				}
				closes(t, dir, author.Untagged)
			})
		t.Run("a tree that leaves the relay out is started only on a capture that shows no trace of it", func(t *testing.T) {
			dir := authortest.Empty(t)
			own := machines.Own(t)
			authortest.CaptureOf(t, dir, own, "relay", "absent", "early")
			authortest.CaptureOff(t, dir, own, "relay", "dark")
			authortest.Capture(t, dir, "relay", "answered")
			for tree, from := range map[string]string{"without": "absent", "with": "answered"} {
				if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: from, Platform: tree}); err != nil {
					t.Fatalf("Scaffold %s = %v", tree, err)
				}
			}
			r, err := roostdir.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for _, c := range []struct {
				tree, capture string
				refused       bool
			}{
				{"with", "absent", false}, {"with", "dark", false}, {"with", "answered", false},
				{"without", "absent", false}, {"without", "dark", true}, {"without", "answered", true},
			} {
				_, err := admission.Resolve(r, admission.Request{Platform: c.tree,
					Capture: &admission.Capture{Sanitized: c.capture}})
				var refusal *admission.Refusal
				if refused := errors.As(err, &refusal) && refusal.Kind == admission.KindRelays; refused != c.refused ||
					!refused && err != nil {
					t.Errorf("the %s capture on the tree %s the relay: %v, want refused for its relays %v", c.capture, c.tree,
						err, c.refused)
				}
			}
		})
		t.Run("a tree without the controller a capture answered for is refused as not serving it", func(t *testing.T) {
			dir, _ := scaffolded(t, "relay")
			const at = "platforms/scaf/"
			edited(t, dir, at+"topology.yaml", "  satellite:\n    levels: [L1]\n", "")
			edited(t, dir, at+"topology.yaml", "joins:\n  - from: bmc\n    to: satellite\n    mode: redirect\n"+
				"    readiness: host-boot-complete\n", "")
			edited(t, dir, at+"controllers/bmc/L1.yaml", "    levels:\n      satellite: L1\n", "")
			edited(t, dir, at+"bundles/b1.yaml", "  satellite: L1\n", "")
			edited(t, dir, at+"hardware.yaml", "  satellite:\n    power: host\n", "")
			if err := os.RemoveAll(filepath.Join(dir, at+"controllers/satellite")); err != nil {
				t.Fatal(err)
			}
			if code, said := check(t, dir); code == 0 || !strings.Contains(said, "relays a controller the node does not serve") {
				t.Errorf("roost check exited %d: %s; want the tree refused as not serving the relay", code, said)
			}
		})
	})
}

// A body strict JSON refuses that no set declares is declared in the set a scaffold writes, by its path and the one way it
// breaks, and said on standard error, so that the roost takes the capture; another path broken afterwards is not covered.
// A body the tree is built from, a system, chassis or manager of a controller, is no declaration's: the capture is refused.
func TestScaffoldDeclaresDefects(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-085", func(t *testing.T) {
		const at, other = "/redfish/v1/SessionService", "/redfish/v1/Systems/1"
		broken := func(t *testing.T) string {
			t.Helper()
			dir := authortest.Empty(t)
			authortest.Broken(t, dir, "", "plain", "cap", at)
			var stdout, stderr bytes.Buffer
			if code := command.Main([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"},
				&stdout, &stderr); code != 0 {
				t.Fatalf("roost scaffold exited %d: %s", code, stderr.String())
			}
			want := "tyto roost scaffold: declared a body strict JSON refuses: " + at + " duplicate-name\n"
			if stderr.String() != want {
				t.Errorf("roost scaffold said %q, want %q", stderr.String(), want)
			}
			return dir
		}
		t.Run("the body is declared, and check, gaps and compare take the capture", func(t *testing.T) {
			dir := broken(t)
			want := []platform.Defect{{Path: at, Breaks: redfish.DuplicateName}}
			if got := tree(t, dir).Sets["bmc"].Primary().Defects; !reflect.DeepEqual(got, want) {
				t.Errorf("the capture's entry declares %+v, want %+v", got, want)
			}
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d: %s", code, said)
			}
			if got := gapsOf(t, dir, author.Defect); len(got) != 0 {
				t.Errorf("gaps %v, want the body declared", got)
			}
			var stdout, stderr bytes.Buffer
			if code := command.Main([]string{"roost", "compare", dir}, &stdout, &stderr); code != 0 ||
				stdout.String() != "scaf/bmc/L1: same\n" {
				t.Errorf("roost compare exited %d and printed %q, %q", code, stdout.String(), stderr.String())
			}
		})
		t.Run("a body broken at another path afterwards is refused", func(t *testing.T) {
			dir := broken(t)
			authortest.Broken(t, dir, "", "plain", "cap", at, other)
			if code, said := check(t, dir); code == 0 {
				t.Errorf("roost check exited 0 on a body no set declares: %s", said)
			}
		})
		t.Run("a body the tree is built from is refused, and nothing is written", func(t *testing.T) {
			for _, c := range []struct{ machine, path string }{
				{"plain", "/redfish/v1/Systems/1"}, {"plain", "/redfish/v1/Chassis/1"}, {"plain", "/redfish/v1/Managers/1"},
				{"relay", "/redfish/v1/Systems/Board_0"}, {"relay", "/redfish/v1/Chassis/Board_0"},
			} {
				t.Run(c.path, func(t *testing.T) {
					dir := authortest.Empty(t)
					authortest.Broken(t, dir, "", c.machine, "cap", c.path)
					before := written(t, dir)
					if _, err := author.Scaffold(t.Context(),
						author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); !errors.Is(err,
						importer.ErrStrict) {
						t.Errorf("Scaffold = %v, want %v", err, importer.ErrStrict)
					}
					if after := written(t, dir); !slices.Equal(before, after) {
						t.Errorf("the roost holds %v, and held %v before", after, before)
					}
				})
			}
		})
		t.Run("a tree that is there already is refused", func(t *testing.T) {
			dir := broken(t)
			before := written(t, dir)
			if _, err := author.Scaffold(t.Context(),
				author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); !errors.Is(err,
				author.ErrExists) {
				t.Errorf("Scaffold = %v, want %v", err, author.ErrExists)
			}
			if after := written(t, dir); !slices.Equal(before, after) {
				t.Errorf("the roost holds %v, and held %v before", after, before)
			}
		})
	})
}

// A scaffold says of each relay it wrote whether its level is the one the capture's answer gives or a stand-in for a relay
// that answered nothing, on standard error beside the files it wrote.
func TestScaffoldSaysRelays(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-093", func(t *testing.T) {
		for _, c := range []struct {
			name string
			make func(t *testing.T, dir string)
			want author.Relayed
			line string
		}{
			{"a relay that answered", func(t *testing.T, dir string) { authortest.Capture(t, dir, "relay", "cap") },
				author.Relayed{ID: "satellite", Level: "L1"},
				"relay satellite at L1: the level its answer gives, as the family's key reads it"},
			{"a relay dark with the host off", func(t *testing.T, dir string) {
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
			}, author.Relayed{ID: "satellite", Level: "L1", Dark: true},
				"relay satellite at L1: a stand-in level, as it answered nothing"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Empty(t)
				c.make(t, dir)
				res, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
				if err != nil || !slices.Equal(res.Relays, []author.Relayed{c.want}) {
					t.Fatalf("Scaffold = %+v, %v, want the relay %+v", res, err, c.want)
				}
				var stdout, stderr bytes.Buffer
				code := command.Main([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "again"},
					&stdout, &stderr)
				if code != 0 || stderr.String() != "tyto roost scaffold: "+c.line+"\n" {
					t.Errorf("scaffold exited %d, saying %q, want %q", code, stderr.String(), c.line)
				}
			})
		}
	})
}
