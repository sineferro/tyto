// SPDX-License-Identifier: BSD-3-Clause

// A run that emulates is taken on Linux alone, so these run there.

package serve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/node/nodetest"
)

const emuFile = "platforms/levels/emulation/bmc.yaml"

// emuSetup is what a run of serve that emulates the BMC is given: a roost whose levels platform has the emulation file, the
// image, the fake program, and the settings file that names it as the emulator.
type emuSetup struct {
	prog         *qemutest.Program
	roost, image string
	settings     string
	noFile       string
}

func emulating(t *testing.T, listed bool) emuSetup {
	t.Helper()
	t.Setenv("TYTO_TEST_FAMILY", "")
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	p := qemutest.NewProgram(t)
	gone(t, p)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	hash := hex.EncodeToString(sum[:])
	if !listed {
		other := sha256.Sum256([]byte("another image"))
		hash = hex.EncodeToString(other[:])
	}
	return emuSetup{prog: p, image: img, roost: machines.Crafted(t, machines.Write(emuFile, emutest.Recipe(hash))),
		settings: vmFile(t, "emulator: "+p.Path+"\ndirectory: "+filepath.Join(p.Root, "emu")+"\n"),
		noFile:   machines.Named(t, "levels").Roost}
}

// line is the command line that serves the levels machine's platform at b1 in the setup's roost, with extra after it.
func (e emuSetup) line(extra ...string) []string {
	return append([]string{"--roost", e.roost, "--platform", "levels", "--bundle", "b1", "--addr", testkit.Loopback(),
		"--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, extra...)
}

// emulates is the settings that have the BMC run from the setup's image, in the setup's settings file.
func (e emuSetup) emulates() []string {
	return []string{"--emulate", "bmc", "--image", "bmc=" + e.image, "--vm", e.settings}
}

// tripped is a standard output that ends the run the first time it is written to, which a node that serves does.
type tripped struct {
	cancel context.CancelFunc
	wrote  bool
}

func (w *tripped) Write(p []byte) (int, error) {
	w.wrote = true
	w.cancel()
	return len(p), nil
}

// refused runs tyto serve with args, which must end the run without serving: it gives the exit code and standard error.
func refused(t *testing.T, args ...string) (code int, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), failsafe)
	defer cancel()
	out, errs := &tripped{cancel: cancel}, &guardedBuffer{}
	err := invoked(ctx, Env{Stdout: out, Stderr: errs, Clock: clock.NewDriven(epoch)}, capturedAs(args)...)
	if out.wrote {
		t.Error("the node served")
	}
	return exit.Code(err), errs.String()
}

func TestServeEmulate(t *testing.T) {
	t.Run("what --emulate serves and refuses", func(t *testing.T) {
		t.Run("a node serves its BMC from the image, in the directory of its node, and runs no host in a VM", func(t *testing.T) {
			e := emulating(t, true)
			redfish, _, stderr := launched(t, "", e.line(e.emulates()...)...)
			if len(e.prog.Procs) == 0 {
				t.Fatal("the BMC's emulator was not opened")
			}
			if proof := e.prog.Next(); proof.Alive() {
				t.Error("the proof of the command line left its process")
			}
			bmc := e.prog.Next()
			bmc.Await("cont")
			if !bmc.Alive() {
				t.Error("the emulator does not run")
			}
			if redfish == "" || strings.Contains(stderr, "not listed") {
				t.Errorf("the node serves at %q, and logged %q", redfish, stderr)
			}
			if fi, err := os.Stat(filepath.Join(e.prog.Root, "emu", "node-1", "bmc")); err != nil || !fi.IsDir() {
				t.Errorf("the controller's directory: %v", err)
			}
			if len(e.prog.Procs) != 0 {
				t.Error("a third process ran: the host is not to be run")
			}
		})
		for _, off := range []bool{false, true} {
			t.Run(fmt.Sprintf("the emulator runs sandboxed unless --no-sandbox: %v", off), func(t *testing.T) {
				e := emulating(t, true)
				extra := e.emulates()
				if off {
					extra = append(extra, "--no-sandbox")
				}
				launched(t, "", e.line(extra...)...)
				for _, what := range []string{"proof", "run"} {
					if f := e.prog.Next(); slices.Contains(f.Args, "-sandbox") == off {
						t.Errorf("with --no-sandbox %v, the %s runs with %q", off, what, f.Args)
					}
				}
			})
		}
		t.Run("an image the file does not list runs, with a warning in the log", func(t *testing.T) {
			e := emulating(t, false)
			_, _, stderr := launched(t, "", e.line(e.emulates()...)...)
			if len(e.prog.Procs) == 0 {
				t.Fatal("the BMC's emulator was not opened")
			}
			if !strings.Contains(stderr, "not listed") {
				t.Errorf("the log %q holds no warning", stderr)
			}
		})
		for name, c := range map[string]struct {
			line func(e emuSetup) []string
			want string
		}{
			"a platform with no emulation file for the BMC": {func(e emuSetup) []string {
				return append([]string{"--roost", e.noFile, "--platform", "levels", "--bundle", "b1", "--addr",
					testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, e.emulates()...)
			}, "emulation/bmc.yaml"},
			"no image for the BMC": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--vm", e.settings)
			}, "--image"},
			"an image for a controller that is not emulated": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "hmc="+e.image, "--vm", e.settings)
			}, "--image"},
			"an image without --emulate": {func(e emuSetup) []string {
				return e.line("--image", "bmc="+e.image, "--vm", e.settings)
			}, "--image"},
			"an image that names no controller": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", e.image, "--vm", e.settings)
			}, "--image"},
			"a controller that cannot be emulated": {func(e emuSetup) []string {
				return e.line("--emulate", "nic", "--image", "nic="+e.image, "--vm", e.settings)
			}, "--emulate"},
			"a replay": {func(e emuSetup) []string {
				return modelledFrom(t, machines.Named(t, "levels")).line(e.emulates()...)
			}, "--emulate"},
			"no settings file": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image)
			}, "--vm"},
			"a settings file that gives no emulator": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm",
					vmFile(t, "qemu: "+e.prog.Path+"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\n"))
			}, "emulator"},
			"a settings file without qemu that gives the host's firmware": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\ncode: code.fd\nvars: vars.fd\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's memory": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\nmemory: 4096\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's accelerator": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\naccelerator: tcg\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's network": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\nnetwork: {tap: tap0}\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's cards": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\ncards: {a: {}}\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's slots": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\nslots: {1: {vfio-user: s}}\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's state port": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\nstate-port: true\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's ports": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\nvirtio-ports: [{name: a, socket: /r/a}]\n"))
			}, "are the host's"},
			"a settings file without qemu that gives the host's PCI layout": {func(e emuSetup) []string {
				return e.line("--emulate", "bmc", "--image", "bmc="+e.image, "--vm", vmFile(t, "emulator: "+e.prog.Path+
					"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\npci-layout: true\n"))
			}, "are the host's"},
			"a level that no recipe holds for": {func(e emuSetup) []string {
				return append([]string{"--roost", e.roost, "--platform", "levels", "--bundle", "b2", "--addr", testkit.Loopback(),
					"--admin-addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback()}, e.emulates()...)
			}, "recipe"},
		} {
			t.Run(name+" refuses the start, naming it", func(t *testing.T) {
				e := emulating(t, true)
				code, stderr := refused(t, c.line(e)...)
				if code != 2 || !strings.Contains(stderr, c.want) {
					t.Errorf("exit %d, stderr %.300q; want 2 and %q", code, stderr, c.want)
				}
			})
		}
		t.Run("a settings file with an emulator and no qemu is still refused without --emulate", func(t *testing.T) {
			e := emulating(t, true)
			code, stderr := refused(t, e.line("--vm", e.settings)...)
			if code != 2 || !strings.Contains(stderr, "--vm") {
				t.Errorf("exit %d, stderr %.300q; want 2 and the settings file named", code, stderr)
			}
		})
		t.Run("a settings file that gives an emulator is refused without --emulate", func(t *testing.T) {
			e := emulating(t, true)
			code, stderr := refused(t, e.line("--vm", vmFile(t, "qemu: "+e.prog.Path+"\nemulator: "+e.prog.Path+
				"\ndirectory: "+filepath.Join(e.prog.Root, "emu")+"\n"))...)
			if code != 2 || !strings.Contains(stderr, "emulator is the program of a controller --emulate runs") {
				t.Errorf("exit %d, stderr %.300q; want 2 and the emulator named", code, stderr)
			}
		})
	})
}

func TestServeEmulateAccounts(t *testing.T) {
	const told = "no accounts given: generated"
	served := func(t *testing.T, e emuSetup, more ...string) (warned, inventory, status string) {
		t.Helper()
		inv := filepath.Join(t.TempDir(), "inventory.json")
		_, admin, warned := launched(t, "", e.line(append(more, "--inventory", inv)...)...)
		b, err := os.ReadFile(inv)
		testkit.Must(t, err)
		return warned, string(b), adminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/status")
	}
	t.Run("an emulated BMC has its firmware's accounts, so none is generated or named", func(t *testing.T) {
		e := emulating(t, true)
		warned, inv, status := served(t, e, e.emulates()...)
		if strings.Contains(warned, told) {
			t.Errorf("stderr %q names a generated account", warned)
		}
		if strings.Contains(inv, `"user"`) || strings.Contains(inv, `"password"`) || strings.Contains(status, "generated Admin") {
			t.Errorf("a login is offered: inventory %s, status %s", inv, status)
		}
	})
	t.Run("accounts that are given are kept in the inventory, which is how a tool learns the firmware's", func(t *testing.T) {
		e := emulating(t, true)
		_, inv, _ := served(t, e, append(e.emulates(), "--accounts", accountsFile(t, replayAccount))...)
		if !strings.Contains(inv, `"user": "`+replayAccount.UserName+`"`) {
			t.Errorf("inventory %s", inv)
		}
	})
	t.Run("the same node with a simulated BMC is given one", func(t *testing.T) {
		warned, inv, status := served(t, emulating(t, true))
		offered := strings.Contains(inv, `"password"`) && strings.Contains(status, "generated Admin")
		if !offered || !strings.Contains(warned, told) {
			t.Errorf("stderr %q, inventory %s, status %s", warned, inv, status)
		}
	})
}

func TestEmulateHMCKeepsAccounts(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	set := map[string]string{"platform": "levels", "roost": machines.Named(t, "levels").Roost, "emulate": "hmc",
		"image": "hmc=h", "vm": vmFile(t, "emulator: /bin/true\ndirectory: d\n")}
	cfg, _, _, _, err := settings(Env{Getenv: os.LookupEnv}, set)
	if err != nil || !cfg.Generated || len(cfg.Accounts) != 1 {
		t.Errorf("an emulated HMC alone leaves the BMC simulated: generated %t, %d accounts, %v", cfg.Generated,
			len(cfg.Accounts), err)
	}
}
