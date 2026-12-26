// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

// inventedLayout is a PCI layout of the counted machine's computer: a root with a switch of two ports, the card behind the first
// and a device of two functions behind the second; a root with a port; and a port on bus 00, behind which is storage. On bus 00
// and on the first root a port with a device behind it is at function 1, beside a function 0 that is no port. Another domain has
// a bus 00 too, with a port where domain 0000 has none.
const inventedLayout = `apiVersion: roost/v1
kind: PCILayout
source:
  from: an invented computer
  listings: [{form: functions, sha256: 0000000000000000000000000000000000000000000000000000000000000000}]
functions:
  - {address: "0000:00:02.0", root: "0000:00", bus: "01", id: "aaaa:0001", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:01:00.0", parent: "0000:00:02.0", id: "bbbb:0001", class: "010802",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:00:08.0", root: "0000:00", id: "bbbb:0006", class: "060000", subsystem: "cccc:0006", revision: "02",
     unsaid: [numa, link, maxLink]}
  - {address: "0000:00:08.1", root: "0000:00", bus: "02", id: "aaaa:0001", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:02:00.0", parent: "0000:00:08.1", id: "bbbb:0007", class: "088000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:40:02.0", root: "0000:40", id: "bbbb:0006", class: "060000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:40:02.1", root: "0000:40", bus: "45", id: "aaaa:0002", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:45:00.0", parent: "0000:40:02.1", id: "bbbb:0008", class: "088000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:40:01.0", root: "0000:40", bus: "41", id: "aaaa:0002", class: "060400",
     maxLink: {speed: 32GT/s, width: 16}, unsaid: [subsystem, revision, numa, link]}
  - {address: "0000:41:00.0", parent: "0000:40:01.0", bus: "42", id: "aaaa:0003", class: "060400",
     maxLink: {speed: 32GT/s, width: 16}, unsaid: [subsystem, revision, numa, link]}
  - {address: "0000:42:04.0", parent: "0000:41:00.0", bus: "43", id: "aaaa:0003", class: "060400",
     maxLink: {speed: 32GT/s, width: 16}, unsaid: [subsystem, revision, numa, link]}
  - {address: "0000:42:10.0", parent: "0000:41:00.0", bus: "44", id: "aaaa:0003", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:43:00.0", parent: "0000:42:04.0", id: "bbbb:0002", class: "030200", subsystem: "cccc:0012", revision: "a1",
     part: card1, link: {speed: 16GT/s, width: 8}, maxLink: {speed: 32GT/s, width: 16}, unsaid: [numa]}
  - {address: "0000:44:00.0", parent: "0000:42:10.0", id: "bbbb:0003", class: "020000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:44:00.1", parent: "0000:42:10.0", id: "bbbb:0004", class: "020000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:a0:03.0", root: "0000:a0", bus: "a1", id: "aaaa:0002", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:a1:00.0", parent: "0000:a0:03.0", id: "bbbb:0005", class: "088000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0001:00:00.0", root: "0001:00", bus: "01", id: "aaaa:0002", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0001:01:00.0", parent: "0001:00:00.0", id: "bbbb:0009", class: "088000",
     unsaid: [subsystem, revision, numa, link, maxLink]}
`

// layout is the functions that the guest has but for those at the places of its own devices on bus 00, sorted: a port by its
// place, its class and its link, as its other numbers are the program's, and a stand-in by its place and all its numbers.
func (h *hosted) layout() []string {
	h.t.Helper()
	testkit.Must(h.t, h.n.Host().Type("pci\n"))
	var out []string
	for _, f := range h.console.wait("pci") {
		place, numbers, _ := strings.Cut(f, "=")
		if on00, ok := strings.CutPrefix(place, "0000:00/"); ok && (on00 < "01" || on00 >= "10") {
			continue
		}
		if n := strings.Split(numbers, ","); len(n) == 6 && n[1] == "060400" {
			numbers = strings.Join([]string{n[1], n[4], n[5]}, ",")
		}
		out = append(out, place+"="+numbers)
	}
	slices.Sort(out)
	return out
}

// A guest that is shown a PCI layout boots from its disk with its cards where they were, and has the layout's roots, one of
// another domain among them, device numbers, functions and links. A part that is pulled is there until the guest is next powered
// on, one put back likewise, and a switch goes with all that is behind it.
func TestHostLayoutJourney(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-100", func(t *testing.T) {
		const ofSwitch = `parent: "0000:40:01.0", `
		cfg := hostRig(t, qemu, img, machines.Replace("platforms/counted/hardware.yaml", "  chassis: {kind: chassis}\n",
			"  chassis: {kind: chassis}\n  switch1: {kind: switch}\n"), machines.Write("platforms/counted/pci/host/invented.yaml",
			strings.Replace(inventedLayout, ofSwitch, ofSwitch+"part: switch1, ", 1)))
		cfg.Host.PCILayout = true
		h := serveHostOn(t, cfg, img, "", journeyClock())
		card := "0000:40/01.0/00.0/04.0/00.0=bbbb:0002,030200,cccc:0012,a1,16.0x8,32.0x16"
		all := []string{
			"0000:00/02.0=060400,2.5x1,2.5x1",
			"0000:00/08.0=bbbb:0006,060000,cccc:0006,02,,",
			"0000:00/08.1/00.0=bbbb:0007,088000,0000:0000,00,2.5x1,2.5x1",
			"0000:00/08.1=060400,2.5x1,2.5x1",
			"0000:40/01.0=060400,32.0x16,32.0x16",
			"0000:40/02.0=060400,2.5x1,2.5x1",
			"0000:40/02.1/00.0=bbbb:0008,088000,0000:0000,00,2.5x1,2.5x1",
			"0000:40/02.1=060400,2.5x1,2.5x1",
			"0000:40/01.0/00.0=060400,32.0x16,32.0x16",
			"0000:40/01.0/00.0/04.0=060400,16.0x8,32.0x16",
			"0000:40/01.0/00.0/10.0=060400,2.5x1,2.5x1",
			card,
			"0000:40/01.0/00.0/10.0/00.0=bbbb:0003,020000,0000:0000,00,2.5x1,2.5x1",
			"0000:40/01.0/00.0/10.0/00.1=bbbb:0004,020000,0000:0000,00,2.5x1,2.5x1",
			"0000:a0/03.0=060400,2.5x1,2.5x1",
			"0000:a0/03.0/00.0=bbbb:0005,088000,0000:0000,00,2.5x1,2.5x1",
			"0000:0b/00.0=060400,2.5x1,2.5x1", // the first bus past those of the most slots and the two ports of bus 00
			"0000:0b/00.0/00.0=bbbb:0009,088000,0000:0000,00,2.5x1,2.5x1",
		}
		slices.Sort(all)
		has := func(t *testing.T, want []string) {
			h.use(t)
			if got := h.layout(); !slices.Equal(got, want) {
				t.Errorf("the guest has\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		}
		leg(t, "the boot is from the disk", func(t *testing.T) { h.use(t); h.bootedFrom("the first boot", "disk0") })
		leg(t, "the guest has the layout", func(t *testing.T) { has(t, all) })
		leg(t, "the cards have the model's MACs", h.macs)
		leg(t, "what is left out is listed", func(t *testing.T) {
			got := h.n.Validity().Divergences
			for _, what := range []string{"PCI functions left out, of storage or USB: 1",
				"PCI functions shown as an empty port, for the ports beside them: 1",
				"PCI root buses shown at another address than their own: 1"} {
				want := operator.Divergence{Kind: operator.HostBoot, Where: hostComputer, What: what}
				if !slices.Contains(got, want) {
					t.Errorf("the run's divergences are %+v, want %+v among them", got, want)
				}
			}
		})
		cycled := func() {
			h.off("ForceOff")
			h.reset("On")
			h.booted()
		}
		without := slices.DeleteFunc(slices.Clone(all), func(f string) bool { return f == card })
		without[slices.Index(without, "0000:40/01.0/00.0/04.0=060400,16.0x8,32.0x16")] =
			"0000:40/01.0/00.0/04.0=060400,32.0x16,32.0x16" // which is how a port with nothing behind it reads
		h.use(t)
		h.act("remove", `{"component":"card1"}`)
		leg(t, "a part that is pulled is there while the guest runs", func(t *testing.T) { has(t, all) })
		h.use(t)
		cycled()
		leg(t, "and is gone at the next power-on", func(t *testing.T) { has(t, without) })
		h.use(t)
		h.act("reseat", `{"component":"card1"}`)
		cycled()
		leg(t, "and is back after it is put back", func(t *testing.T) { has(t, all) })
		h.use(t)
		h.act("remove", `{"component":"switch1"}`)
		cycled()
		leg(t, "a switch that is out takes all that is behind it", func(t *testing.T) {
			has(t, slices.DeleteFunc(slices.Clone(all), func(f string) bool { return strings.HasPrefix(f, "0000:40/01.0/") }))
		})
	})
}
