// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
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
	t.Run("each way the emulator does not open has its own word", func(t *testing.T) {
		said := map[string]error{emulatedRefused("bmc", errors.New("x"), false).Error(): nil}
		for _, err := range []error{emulated.ErrNoQEMU, emulated.ErrStart, emulated.ErrDirectory, emulated.ErrInUse,
			emulated.ErrImage, emulated.ErrImageSize, emulated.ErrSettings, emulated.ErrForward, emulated.ErrDefaults,
			emulated.ErrVersion} {
			got := emulatedRefused("bmc", fmt.Errorf("open: %w", err), false)
			if before, ok := said[got.Error()]; ok || exit.Code(got) != 2 {
				t.Errorf("%v: %v, as for %v", err, got, before)
			}
			said[got.Error()] = err
		}
	})
	t.Run("a refusal of the emulator other than its start does not name the flag", func(t *testing.T) {
		if err := emulatedRefused("bmc", emulated.ErrImage, true); strings.Contains(err.Error(), "--no-sandbox") {
			t.Errorf("the refusal names the flag: %v", err)
		}
	})
}
