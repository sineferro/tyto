// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// The emulator is killed and unlinks none of the sockets it listened at, so Close does.
func TestCloseRemovesSockets(t *testing.T) {
	r := newRig(t)
	rec := pldmBoard()
	rec.SSIF = &platform.RecipeSSIF{Bus: "aspeed.i2c.bus.2", Address: 0x10}
	rec.Clock = &platform.RecipeClock{RTC: layoutTwoCounter, At: 0x1e781000}
	rec.USB = &platform.RecipeUSB{Hub: "/machine/soc/vhub", Driver: "usb-export", Ports: 2}
	rec.Console = "ttyS0"
	cfg := r.config(rec)
	cfg.MACs, cfg.Forwards = func() map[string][6]byte { return macs }, []int{10080}
	c := r.openWith(cfg)
	var paths []string
	for _, a := range c.args {
		for _, f := range strings.Split(a, ",") {
			p, ok := strings.CutPrefix(f, "path=")
			if fwd, is := strings.CutPrefix(f, "hostfwd=unix:"); is {
				p, _, ok = strings.Cut(fwd, "-:")
			}
			p = strings.TrimPrefix(p, "unix:")
			if ok && strings.HasSuffix(p, ".sock") {
				paths = append(paths, p)
			}
		}
		if p, ok := strings.CutPrefix(a, "unix:"); ok {
			p, _, _ = strings.Cut(p, ",")
			paths = append(paths, p)
		}
	}
	// https, a forward, console, gdb, ssif, two parts' ends and two USB ports
	if len(paths) != 9 {
		t.Fatalf("the command line names the sockets %q", paths)
	}
	plant := func() {
		for _, p := range paths {
			if err := os.Remove(p); !errors.Is(err, fs.ErrNotExist) {
				testkit.Must(t, err)
			}
			testkit.Must(t, os.WriteFile(p, nil, 0o600))
		}
	}
	gone := func(after string) {
		for _, p := range paths {
			if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s left %s (%v)", after, p, err)
			}
		}
	}
	plant()
	c.Close()
	gone("Close")
	plant()
	r.prog.Configure(r.prog.Path, qemutest.Conf{Die: "no\n"})
	if _, err := Open(cfg); !errors.Is(err, ErrStart) {
		t.Fatalf("Open of an emulator that dies = %v", err)
	}
	gone("an Open that failed")
}
