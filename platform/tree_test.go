// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"io/fs"
	"maps"
	"strings"
	"testing/fstest"
)

// The base tree: a BMC exposed on its network with its own capture at STD-1.0.1, and a relay seen only
// through it, captured there at REL-1.0 and stood in for at REL-2.0. Bundle b1 is the captured
// combination; b2 runs the stand-in.
const (
	bmcSet  = "controllers/bmc/STD-1.0.1.yaml"
	rlySet  = "controllers/rly/REL-1.0.yaml"
	rly2Set = "controllers/rly/REL-2.0.yaml"
	bmc8Set = "controllers/bmc/STD-1.0.2.yaml"
)

var base = map[string]string{
	"hardware.yaml": `apiVersion: tyto/v1
kind: Hardware
sku: sku-a
computers:
  host: {}
components:
  baseboard: {kind: board}
  gpu1: {kind: gpu, board: baseboard, firmware: [fw]}
  bridge1: {kind: bridge, firmware: [fw]}
  bridge3: {kind: bridge, class: x3, firmware: [fw]}
  psu1: {kind: psu, firmware: [fw]}
  bios: {kind: bios, firmware: [fw]}
power:
  sources: {feed-a: {external: true}}
  graph: {feed-a: [psu1]}
  constraints:
    psu-min: {when: "has(gpu1)", require: "count(psu, healthy) >= 1", for: power-on}
signals:
  gpu1.temp: {from: "thermal(gpu1.power, ambient)"}
wiring:
  bmc: {sensors: ["psu*.*"], power: host, flash: [bios, "psu*"]}
  rly: {sensors: ["gpu*.*"], flash: ["gpu*", "bridge*"]}
firmwareRules:
  gpu.fw: {realisedBy: ac-cycle}
  bridge.fw: {realisedBy: ac-cycle}
  psu.fw: {realisedBy: ac-cycle}
  bios.fw: {realisedBy: host-reset}
statechart:
  host:
    regions: [power, boot-progress]
    parentEvents: {ac-loss: propagate, standby: propagate}
    guards: {power-on: "mirror(node.power) == main"}
  gpu1: {parent: host, regions: [power, firmware-activation], parentEvents: {ac-loss: propagate, dc-cycle: perst}}
`,
	"topology.yaml": `apiVersion: tyto/v1
kind: Topology
controllers:
  bmc:
    family: alpha
    exposed: [oob]
    levels: [STD-1.0.1, STD-1.0.2]
  rly:
    exposed: []
    levels: [REL-1.0, REL-2.0]
joins:
  - {from: bmc, to: rly, mode: redirect, readiness: host-boot-complete}
`,
	"bundles/b1.yaml": `apiVersion: tyto/v1
kind: Bundle
controllers: {bmc: STD-1.0.1, rly: REL-1.0}
components: {bios.fw: "0.0a", gpu.fw: "g-1.4", bridge.fw: "2.1", bridge/x3.fw: "2.2"}
`,
	"bundles/b2.yaml": `apiVersion: tyto/v1
kind: Bundle
controllers: {bmc: STD-1.0.1, rly: REL-2.0}
`,
	"divergences.yaml": `apiVersion: tyto/v1
kind: Divergences
entries:
  dv-1: {path: "/redfish/v1/Chassis/RELAY_*", what: "host-off relay form not captured", from: provisional}
`,
	bmcSet: `apiVersion: tyto/v1
kind: ControllerSet
key:
  image: {line: ALPHA, channel: STD, version: "1.0.1"}
captures: [{machine: bmc-1, on: [sw1], levels: {rly: REL-1.0}}]
capabilities:
  reset: {}
  virtual-media: {protocols: [HTTP], ejectKeepsImage: true}
stated:
  - at: /redfish/v1/Chassis/1/Thermal#/Temperatures/0/ReadingCelsius
    source: q:gpu1.temp0
    transform: floor
    form: int-string
`,
	rlySet: `apiVersion: tyto/v1
kind: ControllerSet
capturedIn: bmc/STD-1.0.1
`,
	rly2Set: `apiVersion: tyto/v1
kind: ControllerSet
templatesFrom: rly/REL-1.0
`,
}

// tree is the base tree with edits applied: a value replaces a file, "" removes it.
func tree(edits map[string]string) fstest.MapFS {
	files := maps.Clone(base)
	for name, body := range edits {
		if body == "" {
			delete(files, name)
			continue
		}
		files[name] = body
	}
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	return fsys
}

// with is a base file with old replaced by new, which must change it.
func with(name, old, new string) string {
	if !strings.Contains(base[name], old) {
		panic("with: " + name + " has no " + old)
	}
	return strings.Replace(base[name], old, new, 1)
}

// dir makes an empty directory in fsys.
func dir(fsys fstest.MapFS, name string) fstest.MapFS {
	fsys[name] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	return fsys
}

// bmcWith is the base BMC set file with its capabilities replaced by caps, a flow mapping.
func bmcWith(caps string) string {
	head, rest, _ := strings.Cut(base[bmcSet], "capabilities:\n")
	_, stated, _ := strings.Cut(rest, "stated:\n")
	return head + "capabilities: " + caps + "\nstated:\n" + stated
}

// captureLine is the list of captures of the base BMC set.
const captureLine = "captures: [{machine: bmc-1, on: [sw1], levels: {rly: REL-1.0}}]\n"

// standIn is the set file of the BMC at level 1.0.2 standing in for the captured one: no capture of its own.
func standIn() string { return standInWith("") }

// standInWith is standIn with capabilities caps, the base's where caps is empty.
func standInWith(caps string) string {
	s := strings.Replace(with(bmcSet, `"1.0.1"`, `"1.0.2"`), captureLine, "templatesFrom: bmc/STD-1.0.1\n", 1)
	if caps == "" {
		return s
	}
	head, rest, _ := strings.Cut(s, "capabilities:\n")
	_, stated, _ := strings.Cut(rest, "stated:\n")
	return head + "capabilities: " + caps + "\nstated:\n" + stated
}
