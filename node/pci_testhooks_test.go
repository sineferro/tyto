// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"maps"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// bridged gives the machine a switch, and a card and a drive that the hardware file says nothing of the switch for.
var bridged = machines.Replace("platforms/levels/hardware.yaml", "  bmc: {kind: bmc, firmware: [image]}\n",
	"  bmc: {kind: bmc, firmware: [image]}\n  switch1: {kind: switch}\n  card1: {kind: card}\n  drive1: {kind: drive}\n"+
		"links:\n  switch1: {width: 16}\n  card1: {width: 16}\n  drive1: {width: 4}\n"+
		"signals:\n  card1.temp0: {from: \"40\"}\n")

// bridgedPCI is the layout, at the first level, of a port and that switch, with the card and the drive behind it.
const bridgedPCI = `apiVersion: roost/v1
kind: PCILayout
source:
  from: an invented computer
  listings: [{form: functions, sha256: 0000000000000000000000000000000000000000000000000000000000000000}]
firmware: {bmc.image: IMG-ALPHA-STD-L1.bin}
functions:
  - {address: "0000:40:01.0", root: "0000:40", bus: "41", id: "aaaa:0001", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:41:00.0", parent: "0000:40:01.0", bus: "42", id: "aaaa:0002", class: "060400", part: switch1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:42:00.0", parent: "0000:41:00.0", bus: "43", id: "aaaa:0002", class: "060400", part: switch1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:42:01.0", parent: "0000:41:00.0", bus: "44", id: "aaaa:0002", class: "060400", part: switch1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:43:00.0", parent: "0000:42:00.0", id: "bbbb:0002", class: "030200", part: card1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:44:00.0", parent: "0000:42:01.0", id: "bbbb:0003", class: "088000", part: drive1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
`

// The operator reads what a switch that is out takes from the host, and a move between a level with the layout and one without
// it goes through meanwhile.
func TestPCIBridge(t *testing.T) {
	t.Parallel()
	t.Run("T-HOST-113", func(t *testing.T) {
		cfg := levelRig(t, "levels", bridged, machines.Write("platforms/levels/pci/host/one.yaml", bridgedPCI))
		n := modelServed(t, cfg).n
		is := func(when string, links [3]string, more map[string]string) {
			t.Helper()
			_, held := machineHolds(t, n)
			want := map[string]string{"switch1.link-width": links[0], "card1.link-width": links[1],
				"drive1.link-width": links[2], "card1.link-set": "16", "drive1.link-set": "4", "q:card1.temp0": "40"}
			maps.Copy(want, more)
			got := map[string]string{}
			for _, k := range []string{"f:switch1.absent", "f:card1.absent", "f:drive1.absent", "switch1.link-width",
				"card1.link-width", "drive1.link-width", "card1.link-set", "drive1.link-set", "q:card1.temp0"} {
				if v, ok := held[k]; ok {
					got[k] = v
				}
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s: the machine holds %v, want %v", when, got, want)
			}
		}
		act := func(path, body string) {
			t.Helper()
			adminWant(t, n, 204, "POST", "/admin/v1/"+path, body)
		}
		out := map[string]string{"f:switch1.absent": ""}
		is("whole", [3]string{"16", "16", "4"}, nil)
		act("machine/remove", `{"component":"switch1"}`)
		is("the switch out", [3]string{"0", "0", "0"}, out)
		act("level", `{"bundle":"b2"}`)
		is("at a level without the layout", [3]string{"0", "16", "4"}, out)
		act("level", `{"bundle":"b1"}`)
		is("back at the first", [3]string{"0", "0", "0"}, out)
		act("machine/reseat", `{"component":"switch1"}`)
		is("the switch back", [3]string{"16", "16", "4"}, nil)
	})
}
