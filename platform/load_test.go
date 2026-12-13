// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sineferro/tyto/platform"
)

var (
	b1 = platform.Selection{Bundle: "b1"}
	b2 = platform.Selection{Bundle: "b2"}
)

const (
	bmcID  = "bmc/STD-1.0.1"
	rlyID  = "rly/REL-1.0"
	rly2ID = "rly/REL-2.0"
)

// bundle is a bundle file assigning levels.
func bundle(levels string) string {
	return "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {" + levels + "}\n"
}

// edit is the edit that replaces old with new in one base file.
func edit(name, old, new string) map[string]string {
	return map[string]string{name: with(name, old, new)}
}

func load(t *testing.T, fsys fstest.MapFS, sel platform.Selection) *platform.Platform {
	t.Helper()
	p, err := platform.Load(fsys, sel)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return p
}

func set(t *testing.T, p *platform.Platform, controller string) *platform.Set {
	t.Helper()
	s, ok := p.Sets[controller]
	if !ok || s == nil {
		t.Fatalf("no set selected for %s; sets %v", controller, p.Sets)
	}
	return s
}

func TestLoad(t *testing.T) {
	p := load(t, tree(nil), b1)
	t.Run("every file of the tree is read into its type", func(t *testing.T) {
		if p.Hardware.SKU != "sku-a" || p.Hardware.Components["bridge3"].Class != "x3" ||
			p.Hardware.FirmwareRules["bios.fw"].RealisedBy != "host-reset" || p.Hardware.Wiring["rly"].Flash[0] != "gpu*" ||
			p.Hardware.Statechart["gpu1"].Parent != "host" || p.Hardware.Power.Graph["feed-a"][0] != "psu1" ||
			p.Hardware.Signals["gpu1.temp"].From != "thermal(gpu1.power, ambient)" || len(p.Hardware.Computers) != 1 ||
			p.Hardware.Power.Constraints["psu-min"].For != "power-on" ||
			p.Hardware.Statechart["gpu1"].ParentEvents["dc-cycle"] != "perst" {
			t.Errorf("hardware = %+v", p.Hardware)
		}
		if c := p.Topology.Controllers["rly"]; c.Family != "" || len(c.Exposed) != 0 ||
			c.Levels[1] != "REL-2.0" ||
			p.Topology.Joins[0].Mode != "redirect" {
			t.Errorf("topology = %+v", p.Topology)
		}
		if p.Bundle.Components["bridge/x3.fw"] != "2.2" || p.Divergences.Entries["dv-1"].From != "provisional" {
			t.Errorf("bundle %+v, divergences %+v", p.Bundle, p.Divergences)
		}
	})
	t.Run("a set with its own captures takes its templates from them", func(t *testing.T) {
		s := set(t, p, "bmc")
		if s.ID != bmcID || s.CaptureSet != s.ID || s.CapturedIn != "" || s.TemplatesFrom != "" {
			t.Errorf("bmc set %q, templates from %q", s.ID, s.CaptureSet)
		}
		if want := (platform.Image{Line: "ALPHA", Channel: "STD", Version: "1.0.1"}); s.Key == nil || s.Key.Image != want {
			t.Errorf("bmc key %+v", s.Key)
		}
		if m := s.Capabilities.VirtualMedia; m == nil || !m.EjectKeepsImage ||
			!s.Stated[0].Stated {
			t.Errorf("bmc capabilities %+v, stated %+v", s.Capabilities, s.Stated)
		}
		ref := s.Primary()
		if ref.Machine != "bmc-1" || !slices.Equal(ref.On, []string{"sw1"}) || ref.Levels["rly"] != "REL-1.0" ||
			s.ReferenceKey != s.Key {
			t.Errorf("bmc reference %+v, key %+v", ref, s.ReferenceKey)
		}
	})
	t.Run("a joined set takes the reference of the exposing controller's capture", func(t *testing.T) {
		s := set(t, p, "rly")
		if s.ID != rlyID || s.CapturedIn != bmcID || s.CaptureSet != bmcID || s.Primary().Machine != "bmc-1" ||
			s.ReferenceKey.Image.Line != "ALPHA" || s.Key != nil {
			t.Errorf("rly set %+v", s)
		}
	})
	t.Run("a stand-in lends its templates and reference, not its capabilities or stated rows", func(t *testing.T) {
		fsys := tree(edit(rly2Set, "templatesFrom:", "capabilities: {boot-order: {}}\ntemplatesFrom:"))
		s := set(t, load(t, fsys, b2), "rly")
		if s.ID != rly2ID || s.TemplatesFrom != rlyID || s.CaptureSet != bmcID || s.Primary().Machine != "bmc-1" {
			t.Errorf("stand-in set %+v", s)
		}
		if s.Capabilities.BootOrder == nil || s.Key != nil {
			t.Errorf("the stand-in's own capabilities were not kept, or it has a key: %+v %+v", s.Capabilities, s.Key)
		}
	})
	t.Run("a joined set loads though its capture records no level for it", func(t *testing.T) {
		fsys := tree(map[string]string{bmcSet: with(bmcSet, ", levels: {rly: REL-1.0}", "")})
		p := load(t, fsys, b1)
		if s := set(t, p, "rly"); s.CaptureSet != bmcID || p.Covered() {
			t.Errorf("rly set from %q, covered %v; want the capturedIn capture, uncovered", s.CaptureSet, p.Covered())
		}
	})
	t.Run("a set without stated rows or capabilities, and a tree without divergences, load", func(t *testing.T) {
		noStated, _, _ := strings.Cut(base[bmcSet], "stated:\n")
		noCaps, _, _ := strings.Cut(noStated, "capabilities:\n")
		fsys := tree(map[string]string{bmcSet: noStated, rlySet: base[rlySet], "divergences.yaml": ""})
		s := set(t, load(t, fsys, b1), "bmc")
		if len(s.Stated) != 0 {
			t.Errorf("absent files read as %+v", s)
		}
		if s = set(t, load(t, tree(map[string]string{bmcSet: noCaps}), b1), "bmc"); len(s.Capabilities.On()) != 0 {
			t.Errorf("a set with no capabilities runs %v", s.Capabilities.On())
		}
	})
}

func TestCombinations(t *testing.T) {
	// A second BMC level, captured with the relay at REL-1.0.
	at := func(rlyLevel string) map[string]string {
		edits := map[string]string{
			"bundles/b3.yaml": bundle("bmc: STD-1.0.2, rly: " + rlyLevel),
			"bundles/b4.yaml": bundle("bmc: STD-1.0.1, rly: REL-2.0"),
			bmc8Set:           with(bmcSet, `"1.0.1"`, `"1.0.2"`),
		}
		return edits
	}
	t.Run("a joined level captured behind the active level uses that capture", func(t *testing.T) {
		p := load(t, tree(at("REL-1.0")), platform.Selection{Bundle: "b3"})
		if s := set(t, p, "rly"); s.CaptureSet != "bmc/STD-1.0.2" || s.CapturedIn != bmcID {
			t.Errorf("rly set %q takes templates from %q, want the active BMC level's capture", s.ID, s.CaptureSet)
		}
		if !p.Covered() {
			t.Error("the active capture covers the combination, but it is not covered")
		}
	})
	t.Run("a joined level the active capture did not see uses its capturedIn", func(t *testing.T) {
		edits := at("REL-1.0")
		edits[bmc8Set] = strings.Replace(edits[bmc8Set], "rly: REL-1.0", "rly: REL-2.0", 1)
		p := load(t, tree(edits), platform.Selection{Bundle: "b3"})
		if s := set(t, p, "rly"); s.CaptureSet != bmcID {
			t.Errorf("rly set takes templates from %q, want its capturedIn", s.CaptureSet)
		}
		if p.Covered() {
			t.Error("no capture covers the combination, but it is covered")
		}
	})
	t.Run("each captured level runs its own set when no capture holds them together", func(t *testing.T) {
		edits := at("REL-2.0")
		edits[bmc8Set] = strings.Replace(edits[bmc8Set], "rly: REL-1.0", "rly: REL-2.0", 1)
		edits[rly2Set] = strings.Replace(base[rly2Set], "templatesFrom: rly/REL-1.0",
			"capturedIn: bmc/STD-1.0.2", 1)
		p := load(t, tree(edits), platform.Selection{Bundle: "b4"})
		if s := set(t, p, "rly"); s.CaptureSet != "bmc/STD-1.0.2" || set(t, p, "bmc").CaptureSet != bmcID {
			t.Errorf("sets %+v", p.Sets)
		}
		if p.Covered() {
			t.Error("levels captured apart are covered together")
		}
	})
}

func TestCovered(t *testing.T) {
	if !load(t, tree(nil), b1).Covered() {
		t.Error("the captured combination is not covered")
	}
	if load(t, tree(nil), b2).Covered() {
		t.Error("a run on a stand-in is covered")
	}
	standIn := tree(map[string]string{
		bmc8Set:           standIn(),
		"bundles/b5.yaml": bundle("bmc: STD-1.0.2, rly: REL-1.0"),
	})
	if p := load(t, standIn, platform.Selection{Bundle: "b5"}); p.Covered() || set(t, p, "bmc").CaptureSet != bmcID {
		t.Errorf("an exposing controller on a stand-in: covered %v, templates %q", p.Covered(), set(t, p, "bmc").CaptureSet)
	}
}

// dirs is the edit that leaves a file in directory name, which a map file system takes as the directory.
func dirs(name string) map[string]string { return map[string]string{name + "/leftover.json": "{}"} }

// secret marks input that no error may repeat.
const secret = "XYZZY"

func TestLoadErrors(t *testing.T) {
	const bmcImage = `image: {line: ALPHA, channel: STD, version: "1.0.1"}`
	for _, c := range []struct {
		name  string
		edits map[string]string
		sel   platform.Selection
		want  error
		names string // what the error must name, when anything
	}{
		{"an unknown apiVersion", edit("topology.yaml", "tyto/v1", "tyto/v9"), b1, platform.ErrVersion, "topology.yaml"},
		{"apiVersion tyto/v1alpha1", map[string]string{"topology.yaml": "apiVersion: tyto/v1alpha1\nkind: Topology\n"}, b1,
			platform.ErrVersion, "topology.yaml"},
		{"the wrong kind", edit("bundles/b1.yaml", "kind: Bundle", "kind: Topology"), b1, platform.ErrVersion, "bundles/b1.yaml"},
		{"an unknown field", map[string]string{"topology.yaml": base["topology.yaml"] + secret + ": 1\n"}, b1,
			platform.ErrMalformed, ""},
		{"a value of the wrong type", edit("topology.yaml", "levels: [STD-1.0.1, STD-1.0.2]",
			"levels: "+secret), b1, platform.ErrMalformed, ""},
		{"an empty version", edit(bmcSet, `version: "1.0.1"`, `version: ""`), b1, platform.ErrMalformed, ""},
		{"a key that names no image", edit(bmcSet, "key:\n  "+bmcImage, "key: {}"), b1, platform.ErrMalformed, ""},
		{"an image that spells the line imageFamily", edit(bmcSet, bmcImage,
			`image: {imageFamily: X, channel: STD, version: "1.0.1"}`), b1, platform.ErrMalformed, ""},
		{"an image with a part no image has", edit(bmcSet, bmcImage,
			`image: {line: X, colour: STD, version: "1.0.1"}`), b1, platform.ErrMalformed, ""},
		{"an image that still spells its version level", edit(bmcSet, bmcImage,
			`image: {level: "1.0.1"}`), b1, platform.ErrMalformed, ""},
		{"an image that is a text", edit(bmcSet, bmcImage, "image: STD-1.0.1"), b1, platform.ErrMalformed, ""},
		{"an image that is a list", edit(bmcSet, bmcImage, "image: ["+secret+"]"), b1, platform.ErrMalformed, ""},
		{"a key that still names a family", edit(bmcSet, "key:\n", "key:\n  family: alpha\n"), b1,
			platform.ErrMalformed, ""},
		{"a key that still names a configuration", edit(bmcSet, "key:\n", "key:\n  configuration: base\n"), b1,
			platform.ErrMalformed, ""},
		{"a key on a set seen only through a join", edit(rlySet, "capturedIn:", "key: {image: {version: REL-1.0}}\ncapturedIn:"),
			b1, platform.ErrMalformed, ""},
		{"a document that is no YAML", map[string]string{"bundles/b1.yaml": "a: [\n"}, b1, platform.ErrMalformed, ""},
		{"a document that is no mapping", map[string]string{"bundles/b1.yaml": "- a\n"}, b1, platform.ErrMalformed, ""},
		{"a second document", map[string]string{"bundles/b1.yaml": base["bundles/b1.yaml"] + "---\n" + base["bundles/b1.yaml"]},
			b1, platform.ErrMalformed, ""},
		{"a duplicate key", map[string]string{"bundles/b1.yaml": base["bundles/b1.yaml"] + "kind: Bundle\n"}, b1,
			platform.ErrMalformed, ""},
		{"no topology", map[string]string{"topology.yaml": ""}, b1, platform.ErrMissing, "topology.yaml"},
		{"no hardware model", map[string]string{"hardware.yaml": ""}, b1, platform.ErrMissing, "hardware.yaml"},
		{"an unknown bundle", nil, platform.Selection{Bundle: "b9"}, platform.ErrMissing, "bundles/b9.yaml"},
		{"a bundle name that is not an id", nil, platform.Selection{Bundle: "../" + secret}, platform.ErrMalformed, ""},
		{"a selected level with no set", map[string]string{rlySet: ""}, b1, platform.ErrMissing,
			rlySet},
		{"a bundle level not among the controller's levels", edit("bundles/b1.yaml", "rly: REL-1.0", "rly: REL-0.9"),
			b1, platform.ErrReference, ""},
		{"a bundle level that is not an id", edit("bundles/b1.yaml", "rly: REL-1.0", "rly: ../"+secret), b1,
			platform.ErrMalformed, ""},
		{"a bundle that leaves a controller out",
			edit("bundles/b1.yaml", ", rly: REL-1.0", ""), b1, platform.ErrReference, ""},
		{"a bundle that names an unknown controller", edit("bundles/b1.yaml", "rly: REL-1.0",
			"rly: REL-1.0, fpga: F1"), b1, platform.ErrReference, ""},
		{"a bundle version for no component's firmware", edit("bundles/b1.yaml", `bios.fw: "0.0a"`, `cpld.fw: "1"`), b1,
			platform.ErrReference, ""},
		{"a bundle version for an unknown class", edit("bundles/b1.yaml", "bridge/x3.fw", "bridge/x6.fw"), b1,
			platform.ErrReference, ""},
		{"a controller with no levels", edit("topology.yaml",
			"levels: [REL-1.0, REL-2.0]", "levels: []"), b1, platform.ErrMalformed, ""},
		{"a level listed twice", edit("topology.yaml", "levels: [REL-1.0, REL-2.0]",
			"levels: [REL-1.0, REL-2.0, REL-1.0]"), b1, platform.ErrMalformed, ""},
		{"a controller id that is not an id", edit("topology.yaml", "  rly:\n", "  h/"+secret+":\n"),
			b1, platform.ErrMalformed, ""},
		{"an exposed controller with no family", edit("topology.yaml", "family: alpha", "family: \"\""),
			b1, platform.ErrMalformed, ""},
		{"a controller seen only through a join that names a family", edit("topology.yaml", "  rly:\n",
			"  rly:\n    family: relay-ctl\n"), b1, platform.ErrMalformed, "topology.yaml"},
		{"an unknown join mode", edit("topology.yaml", "mode: redirect", "mode: "+secret), b1, platform.ErrMalformed, ""},
		{"a join to an unknown controller", edit("topology.yaml", "to: rly", "to: fpga"), b1, platform.ErrReference, ""},
		{"wiring for an unknown controller", edit("hardware.yaml", "  rly: {sensors",
			"  fpga: {sensors"), b1, platform.ErrReference, ""},
		{"firmware with no realising rule", edit("hardware.yaml", "  bios.fw: {realisedBy: host-reset}\n",
			""), b1, platform.ErrReference, ""},
		{"classless firmware with only a class rule", edit("hardware.yaml", "  bios.fw: {realisedBy: host-reset}\n",
			"  bios/.fw: {realisedBy: host-reset}\n"), b1, platform.ErrReference, ""},
		{"a statechart for nothing in the model", edit("hardware.yaml", "  gpu1: {parent: host",
			"  gpu9: {parent: host"), b1, platform.ErrReference, ""},
		{"a statechart parent that does not exist", edit("hardware.yaml", "parent: host",
			"parent: dpu0"), b1, platform.ErrReference, ""},
		{"a tree that holds variants", map[string]string{"variants/alt.yaml": "apiVersion: tyto/v1\nkind: Variant\npatch: {}\n"},
			b1, platform.ErrMalformed, "variants"},
		{"a stray file at the root", map[string]string{"notes.txt": "x"}, b1, platform.ErrMalformed, "notes.txt"},
		{"a stray file among the bundles", map[string]string{"bundles/b1.txt": "x"}, b1, platform.ErrMalformed, "b1.txt"},
		{"a stray file among a controller's levels", map[string]string{"controllers/bmc/README": "x"}, b1,
			platform.ErrMalformed, "README"},
		{"a set file of another extension", map[string]string{"controllers/bmc/STD-1.0.2.yml": "x"}, b1,
			platform.ErrMalformed, "STD-1.0.2.yml"},
		{"a directory where a set's file belongs", map[string]string{"controllers/bmc/STD-1.0.2.yaml/x": "x"}, b1,
			platform.ErrMalformed, "STD-1.0.2.yaml"},
		{"a set in a directory of its level, as three files", map[string]string{"controllers/bmc/STD-1.0.2/set.yaml": "x"}, b1,
			platform.ErrMalformed, "controllers/bmc/STD-1.0.2"},
		{"a set in a level directory, with a configuration", map[string]string{"controllers/bmc/STD-1.0.2/base/set.yaml": "x"},
			b1, platform.ErrMalformed, "controllers/bmc/STD-1.0.2"},
		{"a bundle that is a directory", map[string]string{"bundles/dir.yaml/x.yaml": "x"}, b1, platform.ErrMalformed,
			"dir.yaml"},
		{"an exposing set with no templates", edit(bmcSet, "captures: [{machine: bmc-1, on: [sw1], "+
			"levels: {rly: REL-1.0}}]\n", ""), b1, platform.ErrTemplates, bmcID},
		{"a joined set with no template source", edit(rlySet,
			"capturedIn: bmc/STD-1.0.1\n", ""), b1, platform.ErrTemplates, rlyID},
		{"a set with a capture and a stand-in", map[string]string{bmcSet: base[bmcSet] +
			"templatesFrom: bmc/STD-1.0.2\n"}, b1, platform.ErrTwoSources, bmcID},
		{"a set with capturedIn and a stand-in", map[string]string{rlySet: base[rlySet] +
			"templatesFrom: rly/REL-2.0\n"}, b1, platform.ErrTwoSources, rlyID},
		{"a capture in a set seen only through a join", map[string]string{rlySet: base[rlySet] +
			"captures: [{machine: bmc-1}]\n"}, b1, platform.ErrTwoSources, rlyID},
		{"a stand-in that is itself stood in for", edit(rlySet, "capturedIn: bmc/STD-1.0.1",
			"templatesFrom: rly/REL-2.0"), b2, platform.ErrChain, rly2ID},
		{"a capture alone in a set seen only through a join", edit(rlySet, "capturedIn: bmc/STD-1.0.1",
			"captures: [{machine: bmc-1}]"), b1, platform.ErrMalformed, rlyID},
		{"a stand-in with no templates of its own", edit(rlySet,
			"capturedIn: bmc/STD-1.0.1\n", ""), b2, platform.ErrChain, rly2ID},
		{"a stand-in of another controller", edit(rly2Set, "templatesFrom: rly/REL-1.0",
			"templatesFrom: bmc/STD-1.0.1"), b2, platform.ErrReference, rly2ID},
		{"a stand-in that does not exist", edit(rly2Set,
			"templatesFrom: rly/REL-1.0", "templatesFrom: rly/REL-0.9"), b2, platform.ErrReference, rly2ID},
		{"a stand-in that is not a set id", edit(rly2Set, "templatesFrom: rly/REL-1.0",
			"templatesFrom: rly/../"+secret), b2, platform.ErrMalformed, ""},
		{"capturedIn on an exposing controller", edit(bmcSet, "captures: [{machine: bmc-1, on: [sw1], "+
			"levels: {rly: REL-1.0}}]", "capturedIn: rly/REL-1.0"), b1, platform.ErrReference, bmcID},
		{"capturedIn a set of a controller that does not expose this one", edit(rlySet,
			"capturedIn: bmc/STD-1.0.1", "capturedIn: rly/REL-2.0"), b1, platform.ErrReference, rlyID},
		{"capturedIn a set with no capture", map[string]string{bmc8Set: standIn(),
			rlySet: with(rlySet,
				"capturedIn: bmc/STD-1.0.1", "capturedIn: bmc/STD-1.0.2")}, b1, platform.ErrChain, rlyID},
		{"capturedIn a set that does not exist", edit(rlySet,
			"capturedIn: bmc/STD-1.0.1", "capturedIn: bmc/STD-1.0.2"), b1, platform.ErrReference, rlyID},
		{"capturedIn a capture taken at another level of this controller", edit(bmcSet, "levels: {rly: REL-1.0}",
			"levels: {rly: REL-2.0}"), b1, platform.ErrKey, rlyID},

		{"a capture of a machine that is not an id", edit(bmcSet, "machine: bmc-1", "machine: ../"+secret), b1,
			platform.ErrMalformed, bmcID},
		{"a capture of no machine", edit(bmcSet, "machine: bmc-1, ", ""), b1, platform.ErrMalformed, bmcID},
		{"a capture on a switch that is not an id", edit(bmcSet, "on: [sw1]", "on: [../"+secret+"]"), b1,
			platform.ErrMalformed, bmcID},
		{"a capture on a switch twice", edit(bmcSet, "on: [sw1]", "on: [sw1, sw1]"), b1, platform.ErrMalformed,
			bmcID},
		{"a capture level of a controller the set does not join", edit(bmcSet, "levels: {rly: REL-1.0}",
			"levels: {fpga: F1}"), b1, platform.ErrReference, bmcID},
		{"a capture level of the set's own controller", edit(bmcSet, "levels: {rly: REL-1.0}",
			"levels: {bmc: STD-1.0.1}"), b1, platform.ErrReference, bmcID},
		{"a capture level the controller lacks", edit(bmcSet, "levels: {rly: REL-1.0}", "levels: {rly: REL-0.9}"),
			b1, platform.ErrReference, bmcID},
		{"a capture directory left in a set", dirs(bmcSet + "capture"), b1, platform.ErrMalformed, bmcID},
		{"an import directory left in a set", dirs(bmcSet + "import"), b1, platform.ErrMalformed, bmcID},

		{"a set of the old kind", edit(bmcSet, "kind: ControllerSet", "kind: Behaviours"), b1, platform.ErrVersion, bmcSet},
		{"stated rows under the old rows key", edit(bmcSet, "stated:\n  - at:", "stated:\n  rows:\n  - at:"), b1,
			platform.ErrMalformed, ""},
		{"a capabilities key that is a list", edit(bmcSet, "capabilities:\n  reset: {}", "capabilities: [reset]"), b1,
			platform.ErrMalformed, ""},
		{"a stated row that still says stated", edit(bmcSet,
			"    source: q:gpu1.temp0", "    stated: true\n    source: q:gpu1.temp0"), b1, platform.ErrMalformed, ""},
		{"a stated row of a form no row has", edit(bmcSet, "form: int-string", "form: surface"), b1,
			platform.ErrMalformed, ""},
		{"a stated row of a transform no row has", edit(bmcSet, "transform: floor", "transform: ceil"), b1,
			platform.ErrMalformed, ""},
		{"a topology that still lists what a controller reports", edit("topology.yaml", "    exposed: []\n",
			"    exposed: []\n    reports: [gpu]\n"), b1, platform.ErrMalformed, ""},
		{"a controller exposed on a network no tyto has", edit("topology.yaml", "exposed: [oob]", "exposed: [mgmt]"), b1,
			platform.ErrMalformed, ""},
		{"a parent written empty", edit("hardware.yaml", "gpu1: {parent: host,", "gpu1: {parent: '', "), b1,
			platform.ErrMalformed, ""},
		{"a constraint that holds when written empty", edit("hardware.yaml", `{when: "has(gpu1)"`, `{when: ''`), b1,
			platform.ErrMalformed, ""},
		{"a signal that still names its unit", edit("hardware.yaml", `from: "thermal(gpu1.power, ambient)"`,
			`from: "thermal(gpu1.power, ambient)", unit: Cel`), b1, platform.ErrMalformed, ""},
		{"a computer that still names its arch", edit("hardware.yaml", "  host: {}", "  host: {arch: x86_64}"), b1,
			platform.ErrMalformed, ""},
		{"a computer that still names its firmware", edit("hardware.yaml", "  host: {}", "  host: {firmware: uefi}"), b1,
			platform.ErrMalformed, ""},
		{"a component that still names its model", edit("hardware.yaml", "gpu1: {kind: gpu,", "gpu1: {kind: gpu, model: X,"), b1,
			platform.ErrMalformed, ""},
		{"a component that still names its label", edit("hardware.yaml", "gpu1: {kind: gpu,", "gpu1: {kind: gpu, label: X,"), b1,
			platform.ErrMalformed, ""},
		{"a divergence in the old list form", map[string]string{"divergences.yaml": "apiVersion: tyto/v1\nkind: Divergences\n" +
			"entries:\n  - {id: dv-1, where: /a, what: b, source: provisional}\n"}, b1, platform.ErrMalformed, ""},
		{"a divergence that still says where", map[string]string{"divergences.yaml": "apiVersion: tyto/v1\nkind: Divergences\n" +
			"entries:\n  dv-1: {where: /a, what: b, from: provisional}\n"}, b1, platform.ErrMalformed, ""},
		{"a divergence that still says source", map[string]string{"divergences.yaml": "apiVersion: tyto/v1\nkind: Divergences\n" +
			"entries:\n  dv-1: {path: /a, what: b, source: provisional}\n"}, b1, platform.ErrMalformed, ""},
		{"a divergence of a source no value has", map[string]string{"divergences.yaml": "apiVersion: tyto/v1\n" +
			"kind: Divergences\n" +
			"entries:\n  dv-1: {path: /a, what: b, from: guess}\n"}, b1, platform.ErrMalformed, ""},
		{"a divergence whose id is no name", map[string]string{"divergences.yaml": "apiVersion: tyto/v1\nkind: Divergences\n" +
			"entries:\n  \"a b\": {path: /a, what: b, from: manual}\n"}, b1, platform.ErrMalformed, ""},
		{"two stated rows at one place", map[string]string{bmcSet: base[bmcSet] +
			strings.SplitN(base[bmcSet], "stated:\n", 2)[1]}, b1, platform.ErrMalformed, ""},
		{"a capability it has not", edit(bmcSet, "reset: {}", "jobs: {}"), b1, platform.ErrMalformed, ""},
		{"a parameter a capability takes not", edit(bmcSet, "reset: {}", "reset: {speed: 9}"), b1,
			platform.ErrMalformed, ""},
		{"a capability named by a null", edit(bmcSet, "reset: {}", "reset:"), b1, platform.ErrMalformed, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(c.edits), c.sel)
			if !errors.Is(err, c.want) {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
			if p != nil {
				t.Errorf("Load refused the tree but returned %v", p)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("error %q does not name %s", err, c.names)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q quotes the input", err)
			}
		})
	}
}

// read lists the files a load of b1 reads.
var read = []string{"hardware.yaml", "topology.yaml", "bundles/b1.yaml", "divergences.yaml", bmcSet, rlySet}

func TestLoadBounds(t *testing.T) {
	total := 0
	for _, f := range read {
		total += len(base[f])
	}
	largest := len(base["hardware.yaml"])
	t.Run("the bytes read together are bounded", func(t *testing.T) {
		defer platform.SetLimits(largest, total, len(read), wide, many)()
		if _, err := platform.Load(tree(nil), b1); err != nil {
			t.Errorf("Load = %v with every limit exactly met", err)
		}
		platform.SetLimits(largest, total-1, len(read), wide, many)
		_, err := platform.Load(tree(nil), b1)
		if !errors.Is(err, platform.ErrTooLarge) {
			t.Errorf("Load = %v one byte over the total, want too large", err)
		}
	})
	t.Run("the files read are bounded by count", func(t *testing.T) {
		defer platform.SetLimits(largest, total, len(read)-1, wide, many)()
		if _, err := platform.Load(tree(nil), b1); !errors.Is(err, platform.ErrTooLarge) {
			t.Errorf("Load = %v reading one file over the count, want too large", err)
		}
	})
	t.Run("each file is bounded", func(t *testing.T) {
		defer platform.SetLimits(largest-1, total, len(read), wide, many)()
		_, err := platform.Load(tree(map[string]string{"hardware.yaml": base["hardware.yaml"][:largest-1] + secret}), b1)
		if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "hardware.yaml") ||
			strings.Contains(err.Error(), secret) {
			t.Errorf("Load = %v for a file one byte over the limit, want too large, naming the file", err)
		}
	})
	t.Run("a directory where a file should be is refused", func(t *testing.T) {
		fsys := dir(tree(map[string]string{"divergences.yaml": ""}), "divergences.yaml")
		if _, err := platform.Load(fsys, b1); !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("Load = %v, want malformed", err)
		}
	})
}

func TestLayout(t *testing.T) {
	t.Run("a name that starts with a dot is skipped, a file or a directory", func(t *testing.T) {
		fsys := tree(map[string]string{".gitkeep": "", ".notes/x.txt": "x", "bundles/.b1.swp": "x", "controllers/.hidden": "x"})
		if _, err := platform.Load(fsys, b1); err != nil {
			t.Errorf("Load = %v", err)
		}
	})
	t.Run("a file with no extension where a set's file belongs is refused", func(t *testing.T) {
		fsys := tree(map[string]string{"controllers/bmc/STD-1.0.2": "x"})
		if _, err := platform.Load(fsys, b1); !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("Load = %v, want malformed", err)
		}
	})
	t.Run("an empty directory the layout does not name is refused", func(t *testing.T) {
		if _, err := platform.Load(dir(tree(nil), "controllers/bmc/capture"), b1); !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("Load = %v, want malformed", err)
		}
	})
	t.Run("a listed controller may hold a level no bundle selects; an unlisted one is refused", func(t *testing.T) {
		if _, err := platform.Load(tree(map[string]string{"controllers/bmc/STD-9.yaml": "x"}), b1); err != nil {
			t.Errorf("Load = %v for an unselected level of a listed controller", err)
		}
		_, err := platform.Load(tree(map[string]string{"controllers/zzz/STD-9.yaml": "x"}), b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), "controllers/zzz") {
			t.Errorf("Load = %v for a controller the topology does not list, want malformed, naming it", err)
		}
	})
	t.Run("a link to a file stands where a file belongs; a link where a directory belongs is refused", func(t *testing.T) {
		fsys := tree(map[string]string{"controllers/bmc/.set": base[bmcSet]})
		fsys[bmcSet] = &fstest.MapFile{Data: []byte(".set"), Mode: fs.ModeSymlink}
		if _, err := platform.Load(fsys, b1); err != nil {
			t.Errorf("Load = %v for a link to a set's file", err)
		}
		fsys = tree(nil)
		fsys["controllers/zzz"] = &fstest.MapFile{Data: []byte("bmc"), Mode: fs.ModeSymlink}
		_, err := platform.Load(fsys, b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), "zzz") {
			t.Errorf("Load = %v for a link to a controller's directory, want malformed, naming it", err)
		}
	})
	t.Run("the entries of a tree are bounded, its dotfiles not counted", func(t *testing.T) {
		entries := 0
		if err := fs.WalkDir(tree(nil), ".", func(name string, _ fs.DirEntry, err error) error {
			entries++
			return err
		}); err != nil {
			t.Fatal(err)
		}
		entries-- // the root
		defer platform.SetEntries(entries)()
		if _, err := platform.Load(tree(map[string]string{".notes": "x", "bundles/.b9.yaml": "x"}), b1); err != nil {
			t.Errorf("Load = %v with the entries exactly met", err)
		}
		platform.SetEntries(entries - 1)
		if _, err := platform.Load(tree(nil), b1); !errors.Is(err, platform.ErrTooLarge) {
			t.Errorf("Load = %v one entry over, want too large", err)
		}
	})
}

// denying refuses to open one file.
type denying struct {
	fstest.MapFS
	name string
}

func (d denying) Open(name string) (fs.File, error) {
	if name == d.name {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return d.MapFS.Open(name)
}

func TestUnreadable(t *testing.T) {
	_, err := platform.Load(denying{tree(nil), "divergences.yaml"}, b1)
	if !errors.Is(err, platform.ErrRead) || !strings.Contains(err.Error(), "divergences.yaml") {
		t.Errorf("Load = %v, want the optional file that cannot be read refused, by name", err)
	}
}
