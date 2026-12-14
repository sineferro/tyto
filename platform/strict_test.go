// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// wide and many are limits no test tree reaches.
const wide, many = 1 << 20, 1 << 30

// sized is a divergence register of n entries.
func sized(n int) string {
	var b strings.Builder
	b.WriteString("apiVersion: tyto/v1\nkind: Divergences\nentries:\n")
	for i := range n {
		fmt.Fprintf(&b, "  dv-%d: {path: x, what: y, from: provisional}\n", i)
	}
	return b.String()
}

func TestStructureBounds(t *testing.T) {
	t.Run("a mapping or sequence at the width limit loads; one wider is refused for its width", func(t *testing.T) {
		// The widest collection of the base tree is the hardware model's ten top-level keys.
		defer platform.SetLimits(16<<20, 64<<20, 1024, 10, many)()
		if _, err := platform.Load(tree(map[string]string{"divergences.yaml": sized(10)}), b1); err != nil {
			t.Errorf("Load = %v at the width limit", err)
		}
		_, err := platform.Load(tree(map[string]string{"divergences.yaml": sized(11)}), b1)
		if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "divergences.yaml") ||
			!strings.Contains(err.Error(), "wide") {
			t.Errorf("Load = %v, want divergences.yaml refused as too wide", err)
		}
	})
	t.Run("a capture's levels wider than the width limit are refused for their width, not parsed into maps", func(t *testing.T) {
		defer platform.SetLimits(384<<10, 64<<20, 1024, 4096, 4<<20)()
		var b strings.Builder
		for i := range 5000 {
			fmt.Fprintf(&b, "x%d: y, ", i)
		}
		edits := edit(bmcSet, "levels: {rly: REL-1.0}", "levels: {"+b.String()+"rly: REL-1.0}")
		_, err := platform.Load(tree(edits), b1)
		if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "wide") {
			t.Errorf("Load = %v, want the levels refused as too wide", err)
		}
	})
	t.Run("the nodes of the whole tree are bounded", func(t *testing.T) {
		defer platform.SetLimits(16<<20, 64<<20, 1024, wide, 200)()
		_, err := platform.Load(tree(nil), b1)
		if !errors.Is(err, platform.ErrTooLarge) || !strings.Contains(err.Error(), "nodes") {
			t.Errorf("Load = %v, want the tree refused for its node count", err)
		}
	})
}

func TestNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	for name, body := range base {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := platform.Load(root.FS(), b1); err != nil {
		t.Fatalf("Load from an os.Root = %v", err)
	}
	fifo := filepath.Join(dir, "divergences.yaml")
	if err := os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := platform.Load(root.FS(), b1); !errors.Is(err, platform.ErrMalformed) {
		t.Errorf("Load = %v with a FIFO for a file, want it refused before it is opened", err)
	}
}

func TestModelErrors(t *testing.T) {
	hw := func(old, new string) map[string]string { return edit("hardware.yaml", old, new) }
	for _, c := range []struct {
		name  string
		edits map[string]string
		want  error
		file  string // the file the refusal names, when another check could refuse the tree too
	}{
		{"a component name with a dot", hw("  bridge1:", "  bridge.1:"), platform.ErrMalformed, ""},
		{"a component named for the node", hw("  bridge1:", "  node:"), platform.ErrMalformed, ""},
		{"a computer and a component with one id", hw("  bridge1:", "  host:"), platform.ErrMalformed, ""},
		{"a class with a slash", hw("class: x3", "class: x/3"), platform.ErrMalformed, ""},
		{"a parent spelled node", hw("parent: host", "parent: node"), platform.ErrReference, ""},
		{"a component that is its own parent", hw("parent: host", "parent: gpu1"), platform.ErrMalformed, ""},
		{"a parent cycle", hw("  gpu1: {parent: host,",
			"  bridge1: {parent: gpu1, regions: [power]}\n  gpu1: {parent: bridge1,"),
			platform.ErrMalformed, ""},
		{"a computer under a component", hw("    regions: [power, boot-progress]\n",
			"    parent: bridge1\n    regions: [power, boot-progress]\n"),
			platform.ErrMalformed, ""},
		{"a flash pattern that matches nothing", hw(`flash: [bios, "psu*"]`, `flash: [bios, "psu*", "cpld*"]`),
			platform.ErrReference, ""},
		{"a sensor pattern that matches nothing", hw(`sensors: ["psu*.*"]`, `sensors: ["fan*.*"]`), platform.ErrReference, ""},
		{"a pattern that is not a pattern", hw(`sensors: ["psu*.*"]`, `sensors: ["psu[.*"]`), platform.ErrMalformed, ""},
		{"a flash two controllers report", hw(`flash: ["gpu*", "bridge*"]`, `flash: ["gpu*", "bridge*", bios]`),
			platform.ErrMalformed, ""},
		{"power wired to something that is not a computer", hw("power: host", "power: gpu1"), platform.ErrReference, ""},
		{"a power graph from an unknown feed", hw("graph: {feed-a: [psu1]}", "graph: {feed-b: [psu1]}"),
			platform.ErrReference, ""},
		{"a power graph to an unknown part", hw("graph: {feed-a: [psu1]}", "graph: {feed-a: [psu9]}"), platform.ErrReference, ""},
		{"a signal of no component", hw("  gpu1.temp:", "  gpu9.temp:"), platform.ErrReference, ""},
		{"a board that is not a component", hw("board: baseboard", "board: tray"), platform.ErrReference, ""},
		{"a part that is its own board", hw("baseboard: {kind: board}", "baseboard: {kind: board, board: baseboard}"),
			platform.ErrMalformed, ""},
		{"a part carried by a part it carries", hw("baseboard: {kind: board}", "baseboard: {kind: board, board: gpu1}"),
			platform.ErrMalformed, ""},
		{"a controller seen through no join", edit("topology.yaml",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n",
			"joins: []\n"), platform.ErrReference, "topology.yaml"},
		{"a join mode but redirect", edit("topology.yaml",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n",
			"joins:\n  - {from: bmc, to: rly, mode: aggregation-service, readiness: always}\n"),
			platform.ErrMalformed, "topology.yaml"},
		{"a join with no readiness", edit("topology.yaml",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n",
			"joins:\n  - {from: bmc, to: rly, mode: redirect}\n"), platform.ErrMalformed, "topology.yaml"},
		{"a join with an unknown readiness", edit("topology.yaml",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-ready}\n"),
			platform.ErrMalformed, "topology.yaml"},
		{"a join that names a link", edit("topology.yaml",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}\n",
			"joins:\n  - {from: bmc, to: rly, mode: redirect, link: usb-net, readiness: host-boot-complete}\n"),
			platform.ErrMalformed, "topology.yaml"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(c.edits), b1)
			if !errors.Is(err, c.want) || p != nil {
				t.Fatalf("Load = %v, %v; want %v", p, err, c.want)
			}
			if file := c.file; file != "" && !strings.Contains(err.Error(), file) {
				t.Errorf("Load = %v, want the refusal to name %s", err, file)
			}
		})
	}
	t.Run("both readiness words load", func(t *testing.T) {
		for _, word := range []string{"host-boot-complete", "always"} {
			p := load(t, tree(edit("topology.yaml", "readiness: host-boot-complete", "readiness: "+word)), b1)
			if got := p.Topology.Joins[0].Readiness; string(got) != word {
				t.Errorf("readiness %q, want %q", got, word)
			}
		}
	})
	t.Run("a component may sit under another, and a part may transform a parent event", func(t *testing.T) {
		p := load(t, tree(hw("  gpu1: {parent: host,",
			"  bridge1: {parent: gpu1, regions: [power], parentEvents: {ac-loss: propagate}}\n  gpu1: {parent: host,")), b1)
		if p.Hardware.Statechart["bridge1"].Parent != "gpu1" {
			t.Errorf("statechart %+v", p.Hardware.Statechart)
		}
	})
}
