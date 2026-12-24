// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/fixtures"
)

// Change is one edit to a copy of a roost, made in the directory of the copy.
type Change func(dir string) error

// within runs f over the roost copy at dir, as a root that no name given to a change leaves.
func within(dir string, f func(*os.Root) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return f(root)
}

// Replace is the change that puts new where the file holds old, which it must hold exactly once.
func Replace(file, old, new string) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			data, err := root.ReadFile(file)
			if err != nil {
				return err
			}
			if n := strings.Count(string(data), old); n != 1 {
				return fmt.Errorf("machines: %s holds the text %d times, not once", file, n)
			}
			return root.WriteFile(file, []byte(strings.Replace(string(data), old, new, 1)), 0o600)
		})
	}
}

// Cut is the change that removes the text of the file from the one place it holds from, to the one place it holds to,
// which stays.
func Cut(file, from, to string) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			data, err := root.ReadFile(file)
			if err != nil {
				return err
			}
			text := string(data)
			if strings.Count(text, from) != 1 || strings.Count(text, to) != 1 {
				return fmt.Errorf("machines: %s does not hold both bounds once", file)
			}
			i, j := strings.Index(text, from), strings.Index(text, to)
			if i > j {
				return fmt.Errorf("machines: %s holds the bounds the wrong way round", file)
			}
			return root.WriteFile(file, []byte(text[:i]+text[j:]), 0o600)
		})
	}
}

// Write is the change that makes the file, which the roost must not have, hold body.
func Write(file, body string) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			if err := root.MkdirAll(path.Dir(file), 0o750); err != nil {
				return err
			}
			f, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			if _, err := f.WriteString(body); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		})
	}
}

// Rename is the change that moves a file or directory of the roost to a place it does not have.
func Rename(from, to string) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			if _, err := root.Lstat(to); err == nil {
				return fmt.Errorf("machines: %s is there already", to)
			}
			return root.Rename(from, to)
		})
	}
}

// Remove is the change that deletes a file of the roost, which it must have.
func Remove(file string) Change {
	return func(dir string) error { return within(dir, func(root *os.Root) error { return root.Remove(file) }) }
}

// NoBMC is the changes that leave the tree without a controller named for the BMC, which a start of it refuses as a capture
// that holds no answer of a controller the tree selects.
func NoBMC(tree string) []Change {
	dir := "platforms/" + tree + "/"
	return []Change{Rename(dir+"controllers/bmc", dir+"controllers/mc"),
		Replace(dir+"hardware.yaml", "  bmc: {power: host}", "  mc: {power: host}"),
		Replace(dir+"topology.yaml", "  bmc: {family", "  mc: {family"),
		Replace(dir+"bundles/b1.yaml", "{bmc: L1}", "{mc: L1}")}
}

// Captured is the change that writes the crawl of the machine as the capture tool leaves it, in the roost's sanitized
// captures under name, recording family.
func Captured(machine, name, family string) Change { return captured(machine, name, family, false) }

// CapturedOn is Captured of the machine with the switches on turned on.
func CapturedOn(machine, name, family string, on ...string) Change {
	return captured(machine, name, family, false, on...)
}

// CapturedOff is Captured of the machine with its host off: the dark controllers' resources gone, and the host-off edits
// made. A machine with no host-off form fails the change.
func CapturedOff(machine, name, family string) Change { return captured(machine, name, family, true) }

func captured(machine, name, family string, off bool, on ...string) Change {
	return func(dir string) error {
		// The roost is read, and refused when it is broken, whether or not its crawl was built before.
		ms, err := Of(dir)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(ms, func(m *M) bool { return m.Name == machine })
		if i < 0 {
			return fmt.Errorf("machines: no machine %s", machine)
		}
		src, err := os.ReadFile(filepath.Join(dir, "machines", machine+".yaml"))
		if err != nil {
			return fmt.Errorf("machines: no machine %s", machine)
		}
		out := filepath.Join(dir, "captures", "sanitized")
		if err := os.MkdirAll(out, 0o750); err != nil {
			return err
		}
		sum := sha256.Sum256(src)
		key := fmt.Sprintf("captured %x %q %q %v %q", sum, name, family, off, on)
		return BuiltOnce(key, filepath.Join(out, name), func(out string) error { return crawled(ms[i], out, family, off, on) })
	}
}

// crawled writes the crawl of m with the switches on turned on to out, recording family; with off, of the host off.
func crawled(m *M, out, family string, off bool, on []string) error {
	tree, err := m.TreeOf(on...)
	if err != nil {
		return err
	}
	if off {
		if err := tree.Shut([]byte(`{"error":"off"}`)); err != nil {
			return err
		}
	}
	_, err = fixtures.BuildTree(out, fixtures.CrawlDir, tree, fixtures.Tree{Seed: 7, Now: Crawled, Family: family})
	return err
}

// Tagged is the change that records states in the capture.json of the sanitized capture name, as a run given them does.
func Tagged(name string, states ...string) Change {
	return recorded(name, func(c map[string]any) { c["states"] = states })
}

// Unitted is the change that records the unit in the capture.json of the sanitized capture name, as a run given it does.
func Unitted(name, unit string) Change {
	return recorded(name, func(c map[string]any) { c["unit"] = unit })
}

// Moved is the change that records the host's power as changed over the run, in the capture.json of the sanitized capture
// name.
func Moved(name string) Change {
	return recorded(name, func(c map[string]any) {
		c["hostState"] = map[string]any{"start": map[string]string{"/redfish/v1/Systems/1": "On"},
			"end": map[string]string{"/redfish/v1/Systems/1": "Off"}, "changed": true}
	})
}

// recorded edits the members of the capture.json of the sanitized capture name.
func recorded(name string, edit func(map[string]any)) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			file := path.Join("captures", "sanitized", name, "capture.json")
			data, err := root.ReadFile(file)
			if err != nil {
				return err
			}
			c := map[string]any{}
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.UseNumber()
			if err := dec.Decode(&c); err != nil {
				return err
			}
			edit(c)
			data, err = json.Marshal(c)
			if err != nil {
				return err
			}
			return root.WriteFile(file, append(data, '\n'), 0o600)
		})
	}
}

// RelayedAs is the changes that give the test roost's relayed controller the id, in its family's fingerprint, relays and
// key rule, and throughout its platform tree, the BMC set's capture reference included.
func RelayedAs(id string) []Change {
	const tree = "platforms/relay/"
	return []Change{
		Replace("families/relayed.yaml", "    satellite: {etag", "    "+id+": {etag"),
		Replace("families/relayed.yaml", "  relays:\n    satellite:", "  relays:\n    "+id+":"),
		Replace("families/relayed.yaml", "relays: {satellite: {role", "relays: {"+id+": {role"),
		Rename(tree+"controllers/satellite", tree+"controllers/"+id),
		Replace(tree+"topology.yaml", "  satellite: {exposed", "  "+id+": {exposed"),
		Replace(tree+"topology.yaml", "to: satellite,", "to: "+id+","),
		Replace(tree+"hardware.yaml", "  satellite: {power", "  "+id+": {power"),
		Replace(tree+"bundles/b1.yaml", "satellite: L1", id+": L1"),
		Replace(tree+"controllers/bmc/L1.yaml", "levels: {satellite: L1}", "levels: {"+id+": L1}"),
	}
}

// Crafted is a copy of tyto's own test roost, in a new directory under the test's, with the changes made in order. A
// change that cannot be made fails the test.
func Crafted(t testing.TB, changes ...Change) string {
	t.Helper()
	return crafted(t, func(string) bool { return true }, changes)
}

// CraftedNamed is the machine Named, of a copy of tyto's own test roost with the changes made, where any are given. The copy
// holds the machine's platform tree and the machines of that alone, and every family, so that a case about one machine
// neither reads nor checks the rest. A change to a file it leaves out cannot be made: it needs Crafted.
func CraftedNamed(t testing.TB, name string, changes ...Change) *M {
	t.Helper()
	own := Named(t, name)
	if len(changes) == 0 {
		return own
	}
	ms, err := Of(crafted(t, func(file string) bool {
		kind, rest, _ := strings.Cut(file, "/")
		entry, _, _ := strings.Cut(rest, "/")
		switch kind {
		case "machines":
			entry = strings.TrimSuffix(entry, ".yaml")
			return entry == name || own.Machine.Platform != "" && Named(t, entry).Machine.Platform == own.Machine.Platform
		case "platforms":
			return entry == own.Machine.Platform
		}
		return kind == "families" || kind == "roost.yaml"
	}, changes))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m *M) bool { return m.Name == name })
	if i < 0 {
		t.Fatalf("machines: the changes leave no machine %s", name)
	}
	return ms[i]
}

// crafted is a copy of the files of tyto's own test roost that keep takes, with the changes made.
func crafted(t testing.TB, keep func(file string) bool, changes []Change) string {
	t.Helper()
	dir, from := filepath.Join(t.TempDir(), "roost"), os.DirFS(Own(t))
	err := fs.WalkDir(from, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !keep(file) {
			return err
		}
		data, err := fs.ReadFile(from, file)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		to := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		return os.WriteFile(to, data, info.Mode().Perm()|0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range changes {
		if err := c(dir); err != nil {
			t.Fatalf("machines: change %d: %v", i, err)
		}
	}
	return dir
}

// WithLevels is a copy of the roost at base in a new directory, with the levels machine, its family and its platform tree
// of tyto's own roost added, so a hand-written roost of scenarios need not copy them.
func WithLevels(t testing.TB, base string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	if err := os.CopyFS(dir, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"families/levels.yaml", "machines/levels.yaml"} {
		body, err := fs.ReadFile(os.DirFS(own()), rel)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, rel), body, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	levels := os.DirFS(filepath.Join(own(), "platforms", "levels"))
	if err := os.CopyFS(filepath.Join(dir, "platforms", "levels"), levels); err != nil {
		t.Fatal(err)
	}
	return dir
}

// What a node does with a machine's capture, at some bundle of its platform tree: starts, refuses it as one its platform
// cannot model, or refuses it for what its family's profile gives: its write forms or its relays.
// Each is the word of the kind of refusal a node gives, which admission keeps: the machines import nothing of it.
type Refusal string

const (
	Taken  Refusal = ""
	Model  Refusal = "model"
	Writes Refusal = "writes"
	Relays Refusal = "relays"
	Join   Refusal = "join"
	// Templates is a capture a controller the tree exposes does not answer in.
	Templates Refusal = "templates"
)

// ModelCase is a change to tyto's own roost, and what a node says of the capture of the machine it names, at some
// bundle of its platform tree in the machine's default switches.
type ModelCase struct {
	Name, Machine string
	Changes       []Change
	Refusal       Refusal // Taken, Model, Writes, Relays, Join or Templates
	Where         string  // the layout path refused, where it is not the machine's file
}

// Refused is the layout path a refusal of the case names.
func (c ModelCase) Refused() string { return cmp.Or(c.Where, "machines/"+c.Machine+".yaml") }

// ModelCases are the crafted roosts the model check is held to a node's start over.
func ModelCases() []ModelCase {
	const stage, bmc = "platforms/stage/", "platforms/stage/controllers/bmc/"
	const dimm = "    path: /redfish/v1/Systems/Board_0/Memory/Dimm_0\n"
	const relayStated = "platforms/relay/controllers/satellite/L1.yaml"
	const unknownForm = "  writes:\n    limit: {value: {status: 400, form: redfish, messageId: NoSuchMessage}, from: manual}\n"
	noRelays := Cut("families/relayed.yaml", "  relays:\n", "  writes:\n")
	dimmByBMC := Replace("machines/relay.yaml", dimm+"    style: relay\n", dimm+"    style: bmc\n")
	legacy := Replace("machines/relay.yaml", `{MemberId: "0", Name: Exhaust Temp, ReadingCelsius: 30.0,`,
		`{MemberId: "0", SensorNumber: 1, Name: Exhaust Temp, ReadingCelsius: 24.5,`)
	numbered := Replace("machines/relay.yaml", "    body: {Name: Inlet Temp,",
		"    body: {Oem: {Vendor: {SensorNumber: 1}}, Name: Inlet Temp,")
	same := Replace("platforms/relay/controllers/bmc/L1.yaml", "q:chassis.exhaust0", "q:chassis.inlet0")
	joined := Replace("families/relayed.yaml", "nameContains: Board_}\n",
		"nameContains: Board_}\naliases: {sensorNumber: /Oem/Vendor/SensorNumber}\n")
	flipped := Replace("families/relayed.yaml", "  relays:\n    satellite:", "  relays:\n    other:")
	const topology = "platforms/relay/topology.yaml"
	const joined1 = "  - {from: bmc, to: satellite, mode: redirect, readiness: host-boot-complete}\n"
	return []ModelCase{
		{"a join that goes to a controller the family does not relay", "relay", []Change{
			Replace(topology, joined1, joined1+"  - {from: bmc, to: extra, mode: redirect, readiness: always}\n"),
			Replace(topology, "joins:", "  extra: {exposed: [], levels: [L1]}\njoins:"),
			Replace("platforms/relay/bundles/b1.yaml", "satellite: L1", "satellite: L1, extra: L1"),
			Replace("platforms/relay/hardware.yaml", "firmwareRules:", "  extra: {}\nfirmwareRules:"),
			Write("platforms/relay/controllers/extra/L1.yaml", "apiVersion: tyto/v1\nkind: ControllerSet\n"+
				"capturedIn: bmc/L1\n")},
			Relays, "platforms/relay"},
		{"a relay that opens with the host, of a tree whose BMC powers no computer that boots", "relay", []Change{
			Replace("platforms/relay/hardware.yaml", "regions: [power, boot-progress]", "regions: [power]")}, Join,
			"platforms/relay"},
		{"a relay that always answers, of that same tree", "relay", []Change{
			Replace(topology, "readiness: host-boot-complete", "readiness: always"),
			Replace("platforms/relay/hardware.yaml", "regions: [power, boot-progress]", "regions: [power]")}, Model, ""},
		{"a part a flash may leave dark, whose serial nothing binds for a replace", "update", []Change{
			Replace("platforms/update/hardware.yaml", "  bios.fw: {realisedBy: host-reset}",
				"  bios.fw: {realisedBy: host-reset, interrupted: dark}")}, Model, ""},
		{"a chart that takes the host's power-off to the part holding the BMC's image, which is on standby", "update",
			[]Change{Replace("platforms/update/hardware.yaml", "      dc-cycle: propagate, ac-cycle: propagate}\n",
				"      dc-cycle: propagate, ac-cycle: propagate}\n  bmc:\n    parent: host\n"+
					"    parentEvents: {power-off: propagate}\n")}, Model, ""},
		{"hardware with no boot progress, which the post code reads", "stage", []Change{
			Replace(stage+"hardware.yaml", "regions: [power, boot-progress]", "regions: [power]")}, Model, ""},
		{"a row stated where the staged settings show the live values", "stage", []Change{
			Replace(bmc+"L1.yaml", "source: host.power}\n", "source: host.power}\n"+
				"  - {at: \"/redfish/v1/Systems/1/Bios#/Attributes/BootMode\", source: host.power}\n")}, Model, ""},
		{"a row for each attribute where the staged settings show the live values", "stage", []Change{
			Replace(bmc+"L1.yaml", "source: host.power}\n", "source: host.power}\n"+
				"  - {at: \"/redfish/v1/Systems/1/Bios#/Attributes/{name}\", source: \"host.setting.{name}\"}\n")}, Model, ""},
		{"a row for each attribute where the staged settings of a refusing tree show the live values", "refuse", []Change{
			Replace("platforms/refuse/controllers/bmc/L1.yaml", "source: host.power}\n", "source: host.power}\n"+
				"  - {at: \"/redfish/v1/Systems/1/Bios#/Attributes/{name}\", source: \"host.setting.{name}\"}\n")}, Model, ""},
		{"a tree with no controller named for the BMC", "stage", []Change{
			Rename(bmc[:len(bmc)-1], stage+"controllers/mc"),
			Replace(stage+"hardware.yaml", "  bmc: {power: host}", "  mc: {power: host}"),
			Replace(stage+"topology.yaml", "  bmc: {family", "  mc: {family"),
			Replace(stage+"bundles/b1.yaml", "{bmc: L1}", "{mc: L1}")}, Templates, "platforms/stage"},
		{"a capability the tree names at one of its bundles only, which its machine's capture lacks", "levels", []Change{
			Replace("platforms/levels/controllers/bmc/L2.yaml", "ForceRestart: restart}}\n",
				"ForceRestart: restart}}\n  post-code: {resource: \"{system}/Oem/Synthetic/PostCode\", pointer: /PostCode, "+
					"\"off\": \"00\", init: [\"01\"]}\n")},
			Model, ""},
		{"a relayed machine whose host-off list is empty, the capture saying who answered", "relay", []Change{
			Replace("machines/relay.yaml", "  dark: [relay]\n", "  dark: []\n")}, Taken, ""},
		{"a resource the relayed controller's capability reads, answered by the BMC", "relay", []Change{dimmByBMC}, Model, ""},
		{"a relayed controller whose answers the family's fingerprint does not tell from the BMC's", "relay", []Change{
			Replace("machines/relay.yaml", "      - [Pragma, no-cache]\n", "")}, Model, ""},
		{"a capture no controller relays, of a tree whose relayed set names a capability", "relay", []Change{
			Replace(relayStated, "stated:\n"+
				"  - {at: \"/redfish/v1/Systems/Board_0#/PowerState\", source: host.power, shared: true}\n"+
				"  - {at: \"/redfish/v1/UpdateService/FirmwareInventory/Board_0#/Version\", "+
				"source: relayctl.fw.active}\n"+
				"  - {at: \"/redfish/v1/Systems/Board_0/Processors/Accel_1#/SerialNumber\", "+
				"source: \"q:accel1.serial\"}\n"+
				"  - {at: \"/redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/RXBytes\", "+
				"source: \"q:chassis.rxbytes0\"}\n", "stated: []\n"),
			Replace("platforms/relay/controllers/bmc/L1.yaml", "captures: [{machine: relay, ",
				"captures: [{machine: relay, on: [early], ")}, Taken, ""},
		{"a family that joins a legacy member to its sensor by number, and a row that names the member as it names the sensor",
			"relay", []Change{numbered, legacy, same, joined}, Taken, ""},
		{"the same member and row where the family joins nothing: one name over two quantities", "relay", []Change{
			numbered, legacy, same}, Model, ""},
		{"a family whose form for a write the node must answer names no Base message", "boot", []Change{
			Replace("families/plain.yaml", "  writes:\n", unknownForm)}, Writes, ""},
		{"a family that removes the baseline's form for a write the node must answer", "boot", []Change{
			Replace("families/plain.yaml", "  writes:\n", "  writes:\n    limit: null\n")}, Writes, ""},
		{"a family that gives no relay to a capture that relays", "relay", []Change{noRelays}, Relays, ""},
		{"a family whose relay is keyed by another id than the fingerprint names", "relay", []Change{flipped}, Relays, ""},
		{"a relayed controller of another id, one that sorts after the BMC", "relay", RelayedAs("zz1"), Taken, ""},
		{"a relayed controller of another id, one that sorts before the BMC", "relay", RelayedAs("aa1"), Taken, ""},
		{"a family with no relay, and a relayed capability read from the BMC: the relay is refused first", "relay", []Change{
			noRelays, dimmByBMC}, Relays, ""},
	}
}
