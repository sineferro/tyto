// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/node"
)

func TestEmulationControllers(t *testing.T) {
	vm := vmFile(t, "emulator: /bin/true\ndirectory: d\n")
	given := func(emulate, image string) config.Effective {
		eff := config.Effective{"emulate": {Val: emulate, From: "flag"}, "vm": {Val: vm, From: "flag"}}
		if image != "" {
			eff["image"] = config.Value{Val: image, From: "flag"}
		}
		return eff
	}
	t.Run("the controllers named to run emulated", func(t *testing.T) {
		for name, tc := range map[string]struct{ emulate, image, bmc, hmc string }{
			"the HMC":     {"hmc", "hmc=h.bin", "", "h.bin"},
			"both":        {"bmc,hmc", "hmc=h,1.bin,bmc=b.bin", "b.bin", "h,1.bin"},
			"the BMC":     {"bmc", "bmc=b.bin", "b.bin", ""},
			"other order": {"hmc,bmc", "bmc=b.bin,hmc=h.bin", "b.bin", "h.bin"},
		} {
			_, bmc, hmc, err := emulation(given(tc.emulate, tc.image), false, "linux", false)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			for of, got := range map[string]struct {
				image string
				is    bool
			}{tc.bmc: {imageOf(bmc), bmc != nil}, tc.hmc: {imageOf(hmc), hmc != nil}} {
				if got.image != of || got.is != (of != "") {
					t.Errorf("%s: an image %q, emulated %t, want %q", name, got.image, got.is, of)
				}
			}
		}
		for name, tc := range map[string]struct{ emulate, image string }{
			"a controller that cannot be":   {"nic", "nic=a"},
			"one with no image":             {"bmc,hmc", "bmc=b.bin"},
			"an image for one not emulated": {"bmc", "bmc=b.bin,hmc=h.bin"},
			"one controller twice":          {"hmc,hmc", "hmc=h.bin"},
			"two images of one controller":  {"hmc", "hmc=a,hmc=b"},
		} {
			if _, _, _, err := emulation(given(tc.emulate, tc.image), false, "linux", false); err == nil {
				t.Errorf("%s: taken", name)
			}
		}
	})
}

func TestEmulationHMCAccount(t *testing.T) {
	t.Run("the HMC's account", func(t *testing.T) {
		const account = "emulator: /bin/true\ndirectory: d\nhmc-user: relay\nhmc-password: s3cret\n"
		eff := func(emulate, image, file string) config.Effective {
			return config.Effective{"emulate": {Val: emulate, From: "flag"}, "image": {Val: image, From: "flag"},
				"vm": {Val: vmFile(t, file), From: "flag"}}
		}
		_, bmc, hmc, err := emulation(eff("bmc,hmc", "bmc=b,hmc=h", account), false, "linux", false)
		if err != nil || hmc.User != "relay" || hmc.Password != "s3cret" || bmc.User != "" || bmc.Password != "" {
			t.Errorf("the HMC's account = %+v, the BMC's %+v, %v", hmc, bmc, err)
		}
		_, _, hmc, err = emulation(eff("hmc", "hmc=h", "emulator: /bin/true\ndirectory: d\n"), false, "linux", false)
		if err != nil || hmc.User != "" || hmc.Password != "" {
			t.Errorf("with no account: %+v, %v", hmc, err)
		}
		for name, file := range map[string]string{
			"a user with no password": "emulator: /bin/true\ndirectory: d\nhmc-user: relay\n",
			"a password with no user": "emulator: /bin/true\ndirectory: d\nhmc-password: s3cret\n",
		} {
			if _, _, _, err := emulation(eff("hmc", "hmc=h", file), false, "linux", false); exit.Code(err) != 2 ||
				strings.Contains(err.Error(), "s3cret") {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, _, _, err := emulation(eff("bmc", "bmc=b", account), false, "linux", false); exit.Code(err) != 2 ||
			!strings.Contains(err.Error(), "hmc-user") {
			t.Errorf("an account with no emulated HMC: %v", err)
		}
		host := vmFile(t, "qemu: q\ndirectory: d\nhmc-user: relay\nhmc-password: s3cret\n")
		if _, err := hostSettings(host); exit.Code(err) != 2 || !strings.Contains(err.Error(), "hmc-user") {
			t.Errorf("an account in a file of no emulation: %v", err)
		}
	})
}

func TestEmulationFileOpenToOthers(t *testing.T) {
	const held, none = "emulator: /bin/true\ndirectory: d\nhmc-user: relay\nhmc-password: s3cret\n",
		"emulator: /bin/true\ndirectory: d\n"
	for _, c := range []struct {
		name, file string
		mode       os.FileMode
		refused    bool
	}{
		{"its owner's alone", held, 0o600, false},
		{"readable by its group", held, 0o640, true},
		{"readable by others", held, 0o604, true},
		{"readable by others, with no password in it", none, 0o644, false},
	} {
		t.Run("a settings file "+c.name, func(t *testing.T) {
			path := vmFile(t, c.file)
			testkit.Must(t, os.Chmod(path, c.mode))
			eff := config.Effective{"emulate": {Val: "hmc", From: "flag"}, "image": {Val: "hmc=h", From: "flag"},
				"vm": {Val: path, From: "flag"}, "platform": {Val: "p", From: "flag"}, "no-sandbox": {Val: "true", From: "flag"}}
			err := guestSettings(Env{Stderr: io.Discard}, &node.Config{}, eff, node.Replicas{Count: 1, First: 1})
			if !c.refused {
				testkit.Must(t, err)
				return
			}
			want := "--vm " + path + ": the file holds hmc-password and " +
				"is open to its group or others: chmod 600, or give --insecure-files"
			if exit.Code(err) != 2 || err.Error() != want {
				t.Errorf("exit %d, %v; want 2 and %q", exit.Code(err), err, want)
			}
			eff["insecure-files"] = config.Value{Val: "true", From: "flag"}
			testkit.Must(t, guestSettings(Env{Stderr: io.Discard}, &node.Config{}, eff, node.Replicas{Count: 1, First: 1}))
		})
	}
}

func TestEmulatedRefusedNamesController(t *testing.T) {
	err := refusedNode(&node.EmulationError{Controller: "hmc", Err: errors.Join(node.ErrEmulated, emulated.ErrImage)}, false)
	if exit.Code(err) != 2 || !strings.Contains(err.Error(), "--emulate hmc: the image") {
		t.Errorf("the refusal = %v, want it to name the hmc", err)
	}
}

func imageOf(e *node.EmulatedBMC) string {
	if e == nil {
		return ""
	}
	return e.Image
}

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
