// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

func TestEmulateSandbox(t *testing.T) {
	file := vmFile(t, "emulator: qemu-system-arm\ndirectory: emu\n")
	eff := config.Effective{"emulate": {Val: "bmc", From: "flag"}, "image": {Val: "bmc=image", From: "flag"},
		"vm": {Val: file, From: "flag"}}
	t.Run("a system with no sandbox needs --no-sandbox", func(t *testing.T) {
		for _, goos := range []string{"darwin", "freebsd"} {
			_, _, _, err := emulation(eff, false, goos, false)
			if exit.Code(err) != 2 || !strings.Contains(err.Error(), "--no-sandbox") {
				t.Errorf("on %s: %v", goos, err)
			}
			if _, emu, _, err := emulation(eff, false, goos, true); err != nil || emu == nil || !emu.NoSandbox {
				t.Errorf("on %s without the sandbox: %v, %v", goos, emu, err)
			}
		}
		if _, emu, _, err := emulation(eff, false, "linux", false); err != nil || emu == nil || emu.NoSandbox {
			t.Errorf("on linux: %v, %v", emu, err)
		}
		if _, emu, _, err := emulation(eff, false, "linux", true); err != nil || emu == nil || !emu.NoSandbox {
			t.Errorf("on linux without the sandbox: %v, %v", emu, err)
		}
	})
	t.Run("a refusal of the emulator other than its start does not name the flag", func(t *testing.T) {
		if err := emulatedRefused("bmc", emulated.ErrImage, true); strings.Contains(err.Error(), "--no-sandbox") {
			t.Errorf("the refusal names the flag: %v", err)
		}
	})
}
