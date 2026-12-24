// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/backend"
)

func TestCommandLine(t *testing.T) {
	t.Run("the host: streams on descriptors, firmware pair, stopped and kept after shutdown", func(t *testing.T) {
		want := []string{
			"-machine", "q35,accel=kvm:tcg", "-cpu", "max", "-m", "512", "-smp", "3",
			"-nodefaults", "-no-user-config", "-display", "none", "-no-shutdown", "-S",
			"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=/fw/code.fd",
			"-drive", "if=pflash,unit=1,format=raw,file=/node/vars.fd",
			"-chardev", "socket,id=qmp,fd=3", "-object", "monitor-qmp,id=mon0,chardev=qmp",
			"-chardev", "socket,id=con,fd=4", "-serial", "chardev:con",
			"-device", "virtio-rng-pci,addr=0x1e", "-device", "qemu-xhci,id=usb,addr=0x1d",
		}
		if got := commandLine("linux", "/fw/code.fd", "/node/vars.fd", nil, 512, 3, false); !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("each disk is a drive of its own controller, at the next address and with its serial", func(t *testing.T) {
		ds := []drive{{"/node/disk0.raw", "S0"}, {"/node/disk1.raw", "S 1"}}
		got := commandLine("linux", "/c", "/v", ds, 1, 1, false)
		want := []string{"-drive", "if=none,id=disk0,format=raw,file=/node/disk0.raw",
			"-device", "nvme,drive=disk0,serial=S0,addr=0x11.0,multifunction=on",
			"-drive", "if=none,id=disk1,format=raw,file=/node/disk1.raw",
			"-device", "nvme,drive=disk1,serial=S 1,addr=0x11.1,multifunction=on"}
		if !slices.Equal(got[len(got)-len(want):], want) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("the disks' addresses are clear of the other devices' and each other's at the most", func(t *testing.T) {
		used := map[string]bool{}
		var addrs []string
		for _, a := range commandLine("linux", "/c", "/v", make([]drive, MaxDisks), 1, 1, false) {
			if _, at, ok := strings.Cut(a, ",addr="); ok && strings.HasPrefix(a, "nvme") {
				addr, _, _ := strings.Cut(at, ",")
				if slot, _, _ := strings.Cut(addr, "."); used[addr] || slices.Contains([]string{"0x1d", "0x1e", "0x1f"}, slot) {
					t.Errorf("address %s is taken", addr)
				}
				used[addr] = true
				addrs = append(addrs, addr)
			}
		}
		if len(addrs) != 64 || addrs[7] != "0x11.7" || addrs[8] != "0x12.0" || addrs[63] != "0x18.7" {
			t.Errorf("addresses %q", addrs)
		}
	})
	t.Run("a comma in a path or a serial is doubled", func(t *testing.T) {
		got := commandLine("linux", "/a,b/code", "/c,d/vars", []drive{{"/e,f/disk", "g,h"}}, 1, 1, false)
		for _, want := range []string{"if=pflash,unit=0,format=raw,readonly=on,file=/a,,b/code",
			"if=pflash,unit=1,format=raw,file=/c,,d/vars", "if=none,id=disk0,format=raw,file=/e,,f/disk",
			"nvme,drive=disk0,serial=g,,h,addr=0x11.0,multifunction=on"} {
			if !slices.Contains(got, want) {
				t.Errorf("no %q in %q", want, got)
			}
		}
	})
	t.Run("accelerators: the hardware's where there is one, and software emulation last", func(t *testing.T) {
		for goos, want := range map[string]string{"linux": "kvm:tcg", "darwin": "hvf:tcg", "freebsd": "tcg", "openbsd": "tcg",
			"netbsd": "tcg"} {
			if got := commandLine(goos, "/c", "/v", nil, 1, 1, false)[1]; got != "q35,accel="+want {
				t.Errorf("%s: %s", goos, got)
			}
		}
	})
	t.Run("sandboxed, the program may not spawn, raise privileges, set resources or use the obsolete", func(t *testing.T) {
		want := []string{"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"}
		got := commandLine("linux", "/c", "/v", nil, 1, 1, true)
		if i := slices.Index(got, "-sandbox"); i < 0 || i+2 > len(got) || !slices.Equal(got[i:i+2], want) {
			t.Errorf("sandboxed: %q", got)
		}
		if got := commandLine("linux", "/c", "/v", nil, 1, 1, false); slices.Contains(got, "-sandbox") {
			t.Errorf("unsandboxed: %q", got)
		}
	})
	t.Run("the fake program finds the streams where the command line puts them", func(t *testing.T) {
		if qemutest.MonitorFD != qmpFD || qemutest.ConsoleFD != consoleFD {
			t.Errorf("the fake reads descriptors %d and %d, the command line gives %d and %d", qemutest.MonitorFD,
				qemutest.ConsoleFD, qmpFD, consoleFD)
		}
	})
}

// A host whose console is on its second serial port has a first one that leads nowhere, however the program comes to be
// launched, and is else the same; every other host has the console's alone.
func TestConsolePort(t *testing.T) {
	t.Run("T-HOST-035", func(t *testing.T) {
		launches := []string{"the proof of the settings", "a start", "a reset to nothing to boot", "a reset to something again"}
		run := func(second bool) [][]string {
			r := newRig(t)
			c := r.config()
			c.SecondPort = second
			v, err := Open(r.settings(), c)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(v.Close)
			launched := []*fake{r.next()}
			for _, o := range []backend.Order{{Op: backend.Start, Start: 1},
				{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Nothing: true}},
				{Op: backend.Reset, Start: 1, Resets: 2}} {
				v.Do(o)
				launched = append(launched, r.next())
			}
			var out [][]string
			for _, f := range launched {
				var args []string
				for _, a := range f.Args {
					args = append(args, strings.ReplaceAll(a, r.root, "/root"))
				}
				out = append(out, args)
			}
			return out
		}
		ports := func(args []string) []string {
			var out []string
			for i, a := range args {
				if a == "-serial" {
					out = append(out, args[i+1])
				}
			}
			return out
		}
		firsts, seconds := run(false), run(true)
		for n, what := range launches {
			first, second := firsts[n], seconds[n]
			if got := ports(first); !slices.Equal(got, []string{"chardev:con"}) {
				t.Errorf("%s: the ports of a host with its console on the first are %q", what, got)
			}
			if got := ports(second); !slices.Equal(got, []string{"null", "chardev:con"}) {
				t.Errorf("%s: the ports of a host with its console on the second are %q", what, got)
			}
			if i := slices.Index(second, "null"); i < 1 || !slices.Equal(slices.Delete(second, i-1, i+1), first) {
				t.Errorf("%s: but for its first port the host is run with %q, want %q", what, second, first)
			}
		}
	})
}

func TestSandbox(t *testing.T) {
	t.Run("elsewhere than Linux the sandbox is refused, and turned off it is not; on Linux either is taken", func(t *testing.T) {
		opened := func(goos string, off bool) error {
			r := newRig(t)
			s := r.settings()
			s.NoSandbox = off
			v, err := open(s, r.config(), goos)
			if err == nil {
				v.Close()
			}
			return err
		}
		for _, goos := range []string{"darwin", "freebsd", "openbsd", "netbsd"} {
			if err := opened(goos, false); !errors.Is(err, ErrSandbox) {
				t.Errorf("%s, sandboxed: %v", goos, err)
			}
			if err := opened(goos, true); errors.Is(err, ErrSandbox) {
				t.Errorf("%s, unsandboxed: %v", goos, err)
			}
		}
		if runtime.GOOS != "linux" {
			return
		}
		for _, off := range []bool{false, true} {
			if err := opened("linux", off); err != nil {
				t.Errorf("linux, sandbox off %v: %v", off, err)
			}
		}
	})
}
