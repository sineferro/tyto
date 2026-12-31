// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
)

// inputAt is whether the last set of the first engine's input 3 that saw holds is of microvolts.
func inputAt(saw []string, microvolts string) bool {
	last := ""
	for _, s := range saw {
		if strings.HasPrefix(s, "qom-set ") && strings.Contains(s, `"adci[3]"`) {
			last = s
		}
	}
	return strings.Contains(last, `"value":`+microvolts+`}`)
}

func TestEmulatedAnalog(t *testing.T) {
	t.Run("T-EMUC-208", func(t *testing.T) {
		t.Run("an input has its signal's volts and none where the card has no power", func(t *testing.T) {
			p := qemutest.NewProgram(t)
			img := filepath.Join(t.TempDir(), "image")
			testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
			sum := sha256.Sum256(emutest.Image())
			file := emutest.Recipe(hex.EncodeToString(sum[:])) +
				"    adc: [{engine: 0, channels: [{channel: 3, signal: card1.temp0, ratio: 0.01}]}]\n"
			cfg := levelRig(t, "counted", machines.Write(countedEmulation, file))
			cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
			cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
			e, f := emuUp(t, cfg, p)
			settles := func(microvolts string) {
				for !inputAt(f.SyncFull(), microvolts) {
					f.Await("qom-set") // which fails the test where none comes
				}
			}
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.SetSignal{Quantity: "card1.temp0", Text: "55.5"}})
			settles("555000")
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
			// No further than the card's power goes: an advance while the set is under way would time the monitor's answer out.
			for v := (machine.Value{Validity: machine.Valid}); v.Validity == machine.Valid; {
				e.clk.Advance(time.Second)
				v, _ = e.n.Machine().View().Value(statekey.Quantity("card1.temp0"))
			}
			settles("0")
		})
		t.Run("the inputs of another controller are refused", func(t *testing.T) {
			r := &platform.Recipe{ADC: []platform.RecipeADC{{}}}
			var refused *emulated.RecipeError
			if err := Emulates("hmc", "/recipes/0", r); !errors.As(err, &refused) || refused.At != "/recipes/0/adc" {
				t.Errorf("the refusal is %v, want one of /recipes/0/adc", err)
			}
		})
	})
}
