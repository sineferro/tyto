// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
)

// usbRig is emuRig whose emulation file exports two ports of the firmware's virtual hub.
func usbRig(t *testing.T) (rig, *qemutest.Program) {
	t.Helper()
	return emuRig(t, true, machines.Replace(emuFile, "    ready: {within: 3m}\n",
		"    ready: {within: 3m}\n    usb: {hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 2}\n"))
}

// listened are the sockets that the emulator of node index listens at for its exported ports.
func listened(t *testing.T, e *emuNode) []string {
	t.Helper()
	var out []string
	for _, a := range e.run(t).Args {
		if rest, ok := strings.CutPrefix(a, "socket,id=usb"); ok {
			_, path, ok := strings.Cut(rest, ",path=")
			if !ok {
				t.Fatalf("no path in %q", a)
			}
			path, _, _ = strings.Cut(path, ",server=on")
			out = append(out, path)
		}
	}
	return out
}

func TestEmulatedUSB(t *testing.T) {
	t.Run("T-EMUC-071", func(t *testing.T) {
		t.Run("the host's virtual machine is given the sockets its controller listens at, in order", func(t *testing.T) {
			fs := hostsFaked(t)
			cfg, p := usbRig(t)
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
			e := emuServed(t, cfg, p)
			got := fs.opened()
			if len(got) != 1 {
				t.Fatalf("opened %d hosts", len(got))
			}
			var want []string
			for i := 1; i <= 2; i++ {
				want = append(want, filepath.Join(emuDir(cfg, 1), "usb"+strconv.Itoa(i)+".sock"))
			}
			if on := listened(t, e); !slices.Equal(on, want) || !slices.Equal(got[0].cfg.Redirects, want) {
				t.Errorf("the emulator listens at %q and the host joins %q, want %q", on, got[0].cfg.Redirects, want)
			}
		})
		t.Run("a BMC whose file states no usb gives the host none", func(t *testing.T) {
			fs := hostsFaked(t)
			cfg, p := emuRig(t, true)
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
			emuServed(t, cfg, p)
			if got := fs.opened()[0].cfg.Redirects; got != nil {
				t.Errorf("Redirects = %q", got)
			}
		})
		t.Run("with a simulated host the ports are built and the node lists no failure", func(t *testing.T) {
			cfg, p := usbRig(t)
			e := emuServed(t, cfg, p)
			if on := listened(t, e); len(on) != 2 {
				t.Errorf("the emulator listens at %q", on)
			}
			if f := e.n.Validity().Failures; len(f) != 0 {
				t.Errorf("failures = %v", f)
			}
		})
	})
	t.Run("a host that does not open ends the emulator that opened before it and frees its directory", func(t *testing.T) {
		openVMWith(func(vm.Settings, vm.Config) (vm.Host, error) { return nil, errNoVM })
		t.Cleanup(func() { openVMWith(nil) })
		cfg, p := usbRig(t)
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
		res, err := cfg.Resolved(t)
		testkit.Must(t, err)
		for try := 1; try <= 2; try++ {
			// A directory still held is waited for, so the open is bounded here.
			opened := make(chan error, 1)
			go func() {
				n, err := New(res, cfg.config(), clocktest.NewSpy(epoch))
				if err == nil {
					n.Close()
				}
				opened <- err
			}()
			select {
			case err := <-opened:
				if !errors.Is(err, ErrHost) || errors.Is(err, emulated.ErrInUse) {
					t.Fatalf("open %d: %v", try, err)
				}
			case <-time.After(failsafe):
				t.Fatalf("open %d waits for the directory", try)
			}
		}
		for len(p.Procs) > 0 {
			processGone(t, <-p.Procs)
		}
	})
}

var errNoVM = errors.New("no virtual machine")
