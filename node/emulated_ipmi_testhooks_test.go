// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// What the family states and tyto does not serve is nothing that an emulated node does without: its firmware answers IPMI.
func TestEmulatedServesAll(t *testing.T) {
	t.Parallel()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	cfg := levelRig(t, "surface",
		machines.Write("platforms/surface/emulation/bmc.yaml", emutest.Recipe(hex.EncodeToString(sum[:]))),
		machines.Replace("families/plain.yaml", "defaults:\n",
			"defaults:\n  ipmi: {cipherSuites: {value: [{id: 4}, {id: 19}], from: manual}}\n"))
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	for _, w := range e.n.Validity().Warnings {
		if strings.Contains(w, "does not serve") {
			t.Errorf("an emulated node warns %q", w)
		}
	}
}
