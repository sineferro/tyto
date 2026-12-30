// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/qemu/devices/espi/espitest"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const withESPI = `apiVersion: roost/v1
kind: Emulation
recipes:
  - machine: {type: ast2600-evb}
    storage:
      - {as: flash, size: 32KiB, pieces: [{at: 0}]}
    network:
      - {port: eth0, serves: true}
    espi: {}
`

func TestReadied(t *testing.T) {
	wired := func(t *testing.T) *bench {
		t.Helper()
		e, err := platform.ParseEmulation([]byte(withESPI))
		if err != nil {
			t.Fatal(err)
		}
		b := newBench(t)
		b.cfg.Recipe = &e.Recipes[0]
		return b
	}
	t.Run("T-EMUC-200", func(t *testing.T) {
		t.Run("the channels that the firmware was ready for are told", func(t *testing.T) {
			b := wired(t)
			b.start()
			m := regexp.MustCompile(`path=([^, ]*espi\.sock)`).FindStringSubmatch(strings.Join(b.proc.Args, " "))
			if m == nil {
				t.Fatalf("no bus in %q", b.proc.Args)
			}
			bus := espitest.NewBus(7)
			bus.Listen(t, m[1])
			for bus.Hellos() == 0 { // the controller dials again as the clock moves
				b.sweep()
			}
			bus.Await(t, "the host's configuration", func() bool { return bus.Register(0x30)&1 != 0 })
			bus.Send(t, []byte{0x21, 0, 4, 2, 2, 1, 0x0f})
			bus.Await(t, "the host to have met the state before it", func() bool { return !bus.Waiting() })
			out := text(b.finish())
			if want := readiedHead + ":\n  peripheral\n  virtual wires\n  OOB messages\n"; !strings.Contains(out, want) {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("the chipset's flash needs the tree: it is left out of the run, said so, and printed", func(t *testing.T) {
			b := wired(t)
			b.cfg.Recipe.ESPI.Flash = &platform.RecipeESPIFlash{Size: 16 << 10,
				Holds: platform.RecipeHolds{Component: "bios", Firmware: "fw", Format: "ffs"}}
			b.start()
			r := b.finish()
			if out := text(r); !strings.Contains(out, ignoredHead+":\n  chipset's flash at espi/flash\n") {
				t.Errorf("the report:\n%s", out)
			}
			e, err := platform.ParseEmulation(r.File())
			if err != nil {
				t.Fatal(err)
			}
			if bus := e.Recipes[0].ESPI; bus == nil || bus.Flash == nil || bus.Flash.Size != 16<<10 {
				t.Errorf("the printed file has the bus %+v", bus)
			}
		})
		t.Run("a firmware that never readied one is told of", func(t *testing.T) {
			b := wired(t)
			b.start()
			if out := text(b.finish()); !strings.Contains(out, readiedHead+": none\n") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("an emulator without the device knows nothing of them", func(t *testing.T) {
			b := wired(t)
			b.prog.Configure(b.prog.Path, qemutest.Conf{NoType: "espi-extern"})
			b.start()
			if out := text(b.finish()); !strings.Contains(out, readiedHead+": not known: this emulator") {
				t.Errorf("the report:\n%s", out)
			}
		})
		t.Run("a recipe without the bus has none told", func(t *testing.T) {
			b := newBench(t)
			b.start()
			if out := text(b.finish()); strings.Contains(out, "eSPI") {
				t.Errorf("the report:\n%s", out)
			}
		})
	})
}
