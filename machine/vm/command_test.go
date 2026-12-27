// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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
		if got := commandLine("kvm:tcg", "/fw/code.fd", "/node/vars.fd", nil, 512, 3, false); !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
	t.Run("each disk is a drive of its own controller, at the next address and with its serial", func(t *testing.T) {
		ds := []drive{{"/node/disk0.raw", "S0"}, {"/node/disk1.raw", "S 1"}}
		got := commandLine("kvm:tcg", "/c", "/v", ds, 1, 1, false)
		want := []string{"-drive", "if=none,id=disk0,format=raw,discard=unmap,detect-zeroes=unmap,file=/node/disk0.raw",
			"-device", "nvme,drive=disk0,serial=S0,addr=0x11.0,multifunction=on",
			"-drive", "if=none,id=disk1,format=raw,discard=unmap,detect-zeroes=unmap,file=/node/disk1.raw",
			"-device", "nvme,drive=disk1,serial=S 1,addr=0x11.1,multifunction=on"}
		if !slices.Equal(got[len(got)-len(want):], want) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("the disks' addresses are clear of the other devices' and each other's at the most", func(t *testing.T) {
		used := map[string]bool{}
		var addrs []string
		for _, a := range commandLine("kvm:tcg", "/c", "/v", make([]drive, MaxDisks), 1, 1, false) {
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
		got := commandLine("kvm:tcg", "/a,b/code", "/c,d/vars", []drive{{"/e,f/disk", "g,h"}}, 1, 1, false)
		for _, want := range []string{"if=pflash,unit=0,format=raw,readonly=on,file=/a,,b/code",
			"if=pflash,unit=1,format=raw,file=/c,,d/vars",
			"if=none,id=disk0,format=raw,discard=unmap,detect-zeroes=unmap,file=/e,,f/disk",
			"nvme,drive=disk0,serial=g,,h,addr=0x11.0,multifunction=on"} {
			if !slices.Contains(got, want) {
				t.Errorf("no %q in %q", want, got)
			}
		}
	})
	t.Run("accelerators: the hardware's where there is one, and software emulation last", func(t *testing.T) {
		for goos, want := range map[string]string{"linux": "kvm:tcg", "darwin": "hvf:tcg", "freebsd": "tcg", "openbsd": "tcg",
			"netbsd": "tcg"} {
			if got := accelerators(goos); got != want {
				t.Errorf("%s: %s", goos, got)
			}
		}
	})
	t.Run("sandboxed, the program may not spawn, raise privileges, set resources or use the obsolete", func(t *testing.T) {
		want := []string{"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"}
		got := commandLine("kvm:tcg", "/c", "/v", nil, 1, 1, true)
		if i := slices.Index(got, "-sandbox"); i < 0 || i+2 > len(got) || !slices.Equal(got[i:i+2], want) {
			t.Errorf("sandboxed: %q", got)
		}
		if got := commandLine("kvm:tcg", "/c", "/v", nil, 1, 1, false); slices.Contains(got, "-sandbox") {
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

// The whole command line of a guest that has every device there is, as each of its processes is given it: what the settings
// are proved with leads its redirected port nowhere and has no rule for the metadata address, which the program is asked about
// then, and a boot that finds nothing has the devices of no disk, card or port.
func TestWholeCommandLine(t *testing.T) {
	r := newRig(t)
	s := r.settings()
	s.Memory, s.Processors, s.NoSandbox = 512, 3, true
	c := r.disked("S-1", "S-2")
	c.Cards, c.Network, c.Redirects = cards(MaxCards), &Network{TFTP: r.root, Bootfile: "boot.efi"}, []string{"/e/usb1.sock"}
	c.SecondPort, c.Identity = true, shows(Identity{Product: "Box 1", ChassisSerial: "CH-1"})
	c.IPMI = &IPMI{Address: 0x10, Ask: func(context.Context, uint8, uint8, uint8, []byte) (uint8, []byte) { return 0, nil }}
	c.RTC = func() (time.Time, time.Duration) { return time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC), time.Hour }
	v, err := Open(s, c)
	must(t, err)
	t.Cleanup(v.Close)

	base := func(vars string) []string {
		return []string{"-serial", "null",
			"-machine", "q35,accel=" + accelerators(runtime.GOOS), "-cpu", "max", "-m", "512", "-smp", "3",
			"-nodefaults", "-no-user-config", "-display", "none", "-no-shutdown", "-S",
			"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=" + r.code,
			"-drive", "if=pflash,unit=1,format=raw,file=" + r.dir + "/" + vars,
			"-chardev", "socket,id=qmp,fd=3", "-object", "monitor-qmp,id=mon0,chardev=qmp",
			"-chardev", "socket,id=con,fd=4", "-serial", "chardev:con",
			"-device", "virtio-rng-pci,addr=0x1e", "-device", "qemu-xhci,id=usb,addr=0x1d"}
	}
	devices := func(rule, redirect string) []string {
		return []string{
			"-drive", "if=none,id=disk0,format=raw,discard=unmap,detect-zeroes=unmap,file=" + r.dir + "/disk0.raw",
			"-device", "nvme,drive=disk0,serial=S-1,addr=0x11.0,multifunction=on",
			"-drive", "if=none,id=disk1,format=raw,discard=unmap,detect-zeroes=unmap,file=" + r.dir + "/disk1.raw",
			"-device", "nvme,drive=disk1,serial=S-2,addr=0x11.1,multifunction=on",
			"-netdev", "user,id=net0,ipv6=off,tftp=" + r.root + ",bootfile=boot.efi" + rule,
			"-device", "virtio-net-pci,netdev=net0,id=nic0,mac=52:54:00:12:34:56,addr=0x10.0,multifunction=on",
			"-netdev", "user,id=net1,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net1,id=nic1,mac=52:54:00:12:34:57,addr=0x10.1,multifunction=on",
			"-netdev", "user,id=net2,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net2,id=nic2,mac=52:54:00:12:34:58,addr=0x10.2,multifunction=on",
			"-netdev", "user,id=net3,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net3,id=nic3,mac=52:54:00:12:34:59,addr=0x10.3,multifunction=on",
			"-netdev", "user,id=net4,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net4,id=nic4,mac=52:54:00:12:34:5a,addr=0x10.4,multifunction=on",
			"-netdev", "user,id=net5,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net5,id=nic5,mac=52:54:00:12:34:5b,addr=0x10.5,multifunction=on",
			"-netdev", "user,id=net6,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net6,id=nic6,mac=52:54:00:12:34:5c,addr=0x10.6,multifunction=on",
			"-netdev", "user,id=net7,ipv6=off,restrict=on",
			"-device", "virtio-net-pci,netdev=net7,id=nic7,mac=52:54:00:12:34:5d,addr=0x10.7,multifunction=on",
			"-device", "qemu-xhci,id=redir,addr=0x1c,p2=7,p3=7",
			"-chardev", redirect, "-device", "usb-redir,chardev=redir1,bus=redir.0,port=1"}
	}
	last := []string{"-smbios", "type=1,product=Box 1", "-smbios", "type=3,serial=CH-1",
		"-chardev", "socket,id=ipmi0,path=" + r.dir + "/ipmi.sock,server=on,wait=off",
		"-device", "ipmi-bmc-extern,id=bmc0,chardev=ipmi0", "-device", "smbus-ipmi,address=0x10,bmc=bmc0",
		"-rtc", "base=2031-02-03T05:05:06,clock=host"}
	holds := func(what string, want ...[]string) {
		t.Helper()
		if got, want := r.next().Args, slices.Concat(want...); !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", what, got, want)
		}
	}
	holds("the proof of the settings", base("vars.fd"), devices("", "null,id=redir1"), last)
	v.Do(order(backend.Start, 1))
	holds("a start", base("vars.fd"), devices(closedRule, "socket,id=redir1,path=/e/usb1.sock,reconnect-ms=500"), last)
	v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Nothing: true}})
	holds("a boot that finds nothing", base("vars-none.fd"), last)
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
			if got := ports(first); !slices.Equal(got, []string{"chardev:con", "null"}) {
				t.Errorf("%s: the ports of a host with its console on the first are %q", what, got)
			}
			if got := ports(second); !slices.Equal(got, []string{"null", "chardev:con"}) {
				t.Errorf("%s: the ports of a host with its console on the second are %q", what, got)
			}
			i, j := slices.Index(first, "null"), slices.Index(second, "null")
			if i < 1 || j < 1 || !slices.Equal(slices.Delete(second, j-1, j+1), slices.Delete(first, i-1, i+1)) {
				t.Errorf("%s: but for the port that leads nowhere the host is run with %q, want %q", what, second, first)
			}
		}
	})
}

func TestAccelerator(t *testing.T) {
	dir := t.TempDir()
	usable, absent := filepath.Join(dir, "kvm"), filepath.Join(dir, "absent")
	must(t, os.WriteFile(usable, nil, 0o600))
	for _, c := range []struct {
		name, stated, goos, device string
		want                       string // what the program is asked to run with, none where the start is refused
		err                        error
	}{
		{"kvm alone, with nothing to fall back to", AcceleratorKVM, "linux", usable, "kvm", nil},
		{"kvm without its device", AcceleratorKVM, "linux", absent, "", ErrNoKVM},
		{"kvm where what is there opens for reading alone, as a directory does", AcceleratorKVM, "linux", dir, "", ErrNoKVM},
		{"kvm on another system", AcceleratorKVM, "darwin", usable, "", ErrNoKVM},
		{"tcg on a system that has kvm, whose device it does not need", AcceleratorTCG, "linux", absent, "tcg", nil},
		{"none stated, without the device", "", "linux", absent, "kvm:tcg", nil},
		{"a word that is no accelerator", "kvm:tcg", "linux", usable, "", ErrSettings},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			s := r.settings()
			s.Accelerator, s.NoSandbox = c.stated, true
			v, err := open(s, r.config(), c.goos, c.device)
			if err == nil {
				t.Cleanup(v.Close)
			}
			if !errors.Is(err, c.err) {
				t.Fatalf("open: %v, want %v", err, c.err)
			}
			if c.err != nil {
				return
			}
			r.next() // the proof
			if args := r.start(v, 1).Args; !slices.Contains(args, "q35,accel="+c.want) {
				t.Errorf("the host is run with %q, want accel=%s", args, c.want)
			}
		})
	}
}

func TestSandbox(t *testing.T) {
	t.Run("elsewhere than Linux the sandbox is refused, and turned off it is not; on Linux either is taken", func(t *testing.T) {
		opened := func(goos string, off bool) error {
			r := newRig(t)
			s := r.settings()
			s.NoSandbox = off
			v, err := open(s, r.config(), goos, kvmDevice)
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
