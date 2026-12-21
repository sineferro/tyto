// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

func TestEmulateOnLinuxOnly(t *testing.T) {
	file := vmFile(t, "emulator: qemu-system-arm\ndirectory: emu\n")
	eff := config.Effective{"emulate": {Val: "bmc", From: "flag"}, "image": {Val: "bmc=image", From: "flag"},
		"vm": {Val: file, From: "flag"}}
	for _, goos := range []string{"darwin", "freebsd"} {
		_, _, err := emulation(eff, false, goos)
		if exit.Code(err) != 2 || !strings.Contains(err.Error(), "--emulate runs on Linux only") {
			t.Errorf("on %s: %v", goos, err)
		}
	}
	if _, emu, err := emulation(eff, false, "linux"); err != nil || emu == nil {
		t.Errorf("on linux: %v, %v", emu, err)
	}
}
