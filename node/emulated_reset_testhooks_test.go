// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// ownReset has the firmware f reset the board of its own, and waits until the node has taken it.
func ownReset(t *testing.T, _ *emuNode, f *qemutest.Proc) {
	t.Helper()
	taken := make(chan struct{}, 1)
	board.OnRestartTaken(func() { taken <- struct{}{} })
	defer board.OnRestartTaken(nil)
	f.FirmwareReset()
	nodetest.Within(t, taken)
}

// partFlashed is a node whose BMC's firmware has sent version 3.1 to a part of the board, which realises it by the rule.
func partFlashed(t *testing.T, rule string) (*emuNode, *qemutest.Proc, endpoint.Part) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	cfg := levelRig(t, "stepped",
		machines.Write("platforms/stepped/emulation/bmc.yaml", emutest.Recipe(hex.EncodeToString(sum[:]))),
		machines.Replace("platforms/stepped/hardware.yaml", "bios.fw: {realisedBy: host-reset}", "bios.fw: "+rule))
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, f := emuUp(t, cfg, p)
	d := board.Device(e.n.board(answerer.BMC), answerer.BMC, platform.RecipeI2C{Of: "bios", Firmware: "fw"})
	if !d.Flash("3.1", stillWanted) {
		t.Fatal("the part refused the image")
	}
	return e, f, d
}

// An image that waits for its controller's reset becomes active as an emulated controller is reset, by the operator or by its
// own firmware, as it does with a simulated one. One the part is still applying goes on: the part has its own power.
func TestEmulatedResetRealises(t *testing.T) {
	for name, reset := range map[string]func(*testing.T, *emuNode, *qemutest.Proc){
		"the operator's reset": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			testkit.Must(t, e.n.call("bmc", operator.CallReset))
		},
		"the operator's reset to factory": func(t *testing.T, e *emuNode, _ *qemutest.Proc) {
			testkit.Must(t, e.n.call("bmc", operator.CallFactoryDefault))
			e.run(t)
		},
		"the firmware's own reset": ownReset,
	} {
		for _, c := range []struct {
			what, rule  string
			after, then endpoint.State
		}{
			{"makes a waiting image active", "{realisedBy: controller-reset}",
				endpoint.State{Active: "3.0", Pending: "3.1", Methods: 1 << 2}, endpoint.State{Active: "3.1", Methods: 1 << 2}},
			{"leaves an image that waits for another reset", "{realisedBy: host-reset}",
				endpoint.State{Active: "3.0", Pending: "3.1", Methods: 1 << 3},
				endpoint.State{Active: "3.0", Pending: "3.1", Methods: 1 << 3}},
			{"leaves an apply under way", "{realisedBy: controller-reset, applyFor: 30s}",
				endpoint.State{Active: "3.0", Applying: true, Methods: 1 << 2},
				endpoint.State{Active: "3.0", Applying: true, Methods: 1 << 2}},
		} {
			t.Run(name+" "+c.what, func(t *testing.T) {
				e, f, d := partFlashed(t, c.rule)
				if got := d.State(); got != c.after {
					t.Fatalf("flashed: %+v, want %+v", got, c.after)
				}
				reset(t, e, f)
				if got := d.State(); got != c.then {
					t.Errorf("after the reset: %+v, want %+v", got, c.then)
				}
			})
		}
	}
	t.Run("a reset told late, of a run before the one that waits with the image, makes nothing active", func(t *testing.T) {
		e, _, d := partFlashed(t, "{realisedBy: controller-reset}")
		e.n.bmc.(*emulatedBMC).Word(emulated.Word{Kind: emulated.Restarted, Run: e.startedRun() - 1})
		if got := d.State(); got.Active != "3.0" || got.Pending != "3.1" {
			t.Errorf("after the late word: %+v, want the image still waiting", got)
		}
	})
}
