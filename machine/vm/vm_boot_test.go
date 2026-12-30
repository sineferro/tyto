// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sineferro/libhootl/files/wholefile"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// netMAC is the address of the guest's network device.
var netMAC = [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}

// bootRig is a rig whose VM has two disks, a network device and the boot options that a controller shows: the first stands
// for the network, the second for the first disk, the third for nothing and the fourth for the second disk.
type bootRig struct {
	*rig
	v *VM
}

const (
	netOption, diskOption, strangeOption, secondOption = "Boot000A", "Boot000B", "Boot000C", "Boot000D"
	captured                                           = `["Boot000A","Boot000B","Boot000C","Boot000D"]`
	// asFirmware is the order of firmwareStore as the options have it.
	asFirmware = `["Boot000B","Boot000D","Boot000C","Boot000A"]`
)

func (r *rig) bootConfig() Config {
	c := r.config()
	c.Disks = []string{"one", "two"}
	c.Order = []string{netOption, diskOption, strangeOption, secondOption}
	c.Options = []BootOption{{netOption, DeviceNetwork}, {diskOption, DeviceDisk}, {strangeOption, ""},
		{secondOption, DeviceDisk}}
	return c
}

func newBootRig(t *testing.T, img []byte) *bootRig {
	t.Helper()
	r := newRig(t)
	if img != nil {
		must(t, os.MkdirAll(r.dir, 0o700))
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), img, 0o600))
	}
	return &bootRig{r, r.openWith(r.bootConfig())}
}

func (r *bootRig) file() []byte {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, varsFile))
	must(r.t, err)
	return b
}

// edit has a firmware or a guest change its store while its process runs: f is given what stands.
func (r *bootRig) edit(f func(vars []qemutest.NVVar) []qemutest.NVVar) {
	r.t.Helper()
	must(r.t, os.WriteFile(filepath.Join(r.dir, varsFile), edited(r.file(), f), 0o600))
}

func edited(img []byte, f func(vars []qemutest.NVVar) []qemutest.NVVar) []byte {
	var live []qemutest.NVVar
	for _, v := range qemutest.ReadNVRAM(img) {
		if v.State == qemutest.NVLive {
			live = append(live, v)
		}
	}
	return qemutest.NVRAM(f(live)...)
}

// without is vars without the one of the boot namespace named, and with given after it where that has data.
func without(vars []qemutest.NVVar, name string, data []byte) []qemutest.NVVar {
	vars = slices.DeleteFunc(slices.Clone(vars), func(v qemutest.NVVar) bool {
		return v.GUID == qemutest.GlobalGUID && v.Name == name
	})
	if data != nil {
		vars = append(vars, qemutest.Global(name, data))
	}
	return vars
}

// sets is a change that gives name data, or takes it away where there is none.
func sets(name string, data []byte) func([]qemutest.NVVar) []qemutest.NVVar {
	return func(vars []qemutest.NVVar) []qemutest.NVVar { return without(vars, name, data) }
}

func (r *bootRig) standing(name string) []byte { return qemutest.NVStanding(r.file(), name) }
func (r *bootRig) order() []uint16             { return qemutest.Numbers(r.standing("BootOrder")) }

func (r *bootRig) wantOrder(what string, want ...uint16) {
	r.t.Helper()
	if got := r.order(); !slices.Equal(got, want) {
		r.t.Errorf("%s: the order is %04x, want %04x", what, got, want)
	}
}

// begin gives start n with the boot, and returns the process that ran.
func (r *bootRig) begin(n uint64, b backend.Boot) *fake {
	r.t.Helper()
	r.v.Do(backend.Order{Op: backend.Start, Start: n, Boot: b})
	return r.next()
}

// forget lets all that the VM has told go.
func (r *bootRig) forget() {
	r.drained(r.v)
	for len(r.told) > 0 {
		<-r.told
	}
}

func (r *bootRig) kill(n uint64) { r.v.Do(order(backend.Kill, n)) }

// The entries of a store that a firmware made, under names that say something else, and one that an OS wrote. The numbers are
// what the tests below speak of.
const (
	setupNo, diskNo, secondNo, pxeNo, pxe6No, httpNo, usbNo, shellNo, osNo = 0, 1, 2, 3, 4, 5, 6, 7, 8
)

func firmwareStore() []byte {
	return qemutest.NVRAM(
		qemutest.Global("Timeout", []byte{0, 0}),
		qemutest.Global("Boot0000", qemutest.LoadOption("UEFI PXEv4", qemutest.FilePath(false))),
		qemutest.Global("Boot0001", qemutest.LoadOption("EFI Internal Shell", qemutest.DiskPath(0x11, 0, 5), 'a')),
		qemutest.Global("Boot0002", qemutest.LoadOption("the first disk", qemutest.DiskPath(0x11, 1, 5), 'a')),
		qemutest.Global("Boot0003", qemutest.LoadOption("UEFI HTTPv4", qemutest.PXEPath(0x10, netMAC), 'a')),
		qemutest.Global("Boot0004", qemutest.LoadOption("UEFI PXEv4", qemutest.PXE6Path(0x10, netMAC), 'a')),
		qemutest.Global("Boot0005", qemutest.LoadOption("UEFI HARDDRIVE", qemutest.HTTPPath(0x10, netMAC), 'a')),
		qemutest.Global("Boot0006", qemutest.LoadOption("USB HARDDRIVE", qemutest.USBPath(0x1d), 'a')),
		qemutest.Global("Boot0007", qemutest.LoadOption("UEFI QEMU NVMe Ctrl", qemutest.FilePath(true))),
		qemutest.Global("Boot0008", qemutest.LoadOption("UEFI PXEv4", qemutest.OSPath())),
		qemutest.Global("BootOrder", qemutest.NVOrder(firmwareOrder...)), known(firmwareOrder...))
}

// known is what a launch before left in a store: the order that it saw, and nothing asked.
func known(order ...uint16) qemutest.NVVar {
	return qemutest.NVVar{Attrs: 3, GUID: markGUID, Name: markName, Data: append(make([]byte, 3), qemutest.NVOrder(order...)...)}
}

// unmarked is vars as a launch that left nothing there has them.
func unmarked(vars []qemutest.NVVar) []qemutest.NVVar {
	return slices.DeleteFunc(vars, func(v qemutest.NVVar) bool { return v.Name == markName })
}

// handed has the firmware of f start an entry, and returns once that was told.
func (r *bootRig) handed(f *fake, entry string) machine.GuestBoot {
	r.t.Helper()
	f.Tell(map[string]any{"console": "BdsDxe: starting " + entry + " \"x\" from PciRoot(0x0)/Pci(0x10,0x0)\r\n"})
	for {
		select {
		case a := <-r.told:
			if w, ok := a.(machine.GuestBoot); ok {
				return w
			}
		case <-time.After(failsafe):
			r.t.Fatal("the handover was not told")
		}
	}
}

var firmwareOrder = []uint16{setupNo, osNo, diskNo, secondNo, pxeNo, pxe6No, httpNo, usbNo, shellNo}

// entries are the boot entries that stand in img, by name.
func entries(img []byte) map[string]string {
	out := map[string]string{}
	for _, v := range qemutest.ReadNVRAM(img) {
		if v.State == qemutest.NVLive && v.GUID == qemutest.GlobalGUID && len(v.Name) == 8 && strings.HasPrefix(v.Name, "Boot") &&
			v.Name != "BootNext" {
			out[v.Name] = string(v.Data)
		}
	}
	return out
}

func sameEntries(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestBootTargets(t *testing.T) {
	t.Run("T-HOST-049", func(t *testing.T) {
		for _, c := range []struct {
			boot backend.Boot
			want uint16
		}{
			{backend.Boot{Target: "Hdd"}, diskNo}, {backend.Boot{Target: "Pxe"}, pxeNo},
			{backend.Boot{Target: "UefiHttp"}, httpNo},
			{backend.Boot{Target: "UefiBootNext", Next: secondOption}, secondNo},
			{backend.Boot{Target: "UefiBootNext", Next: netOption}, pxeNo},
		} {
			t.Run(c.boot.Target+" "+c.boot.Next+" finds its own entry", func(t *testing.T) {
				r := newBootRig(t, firmwareStore())
				r.begin(1, c.boot)
				if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{c.want}) {
					t.Errorf("BootNext is %04x, want %04x", got, c.want)
				}
				if !sameEntries(entries(r.file()), entries(firmwareStore())) {
					t.Error("the entries changed")
				}
				r.wantOrder("with a one-time request", firmwareOrder...)
				if got := r.v.Unmet(); len(got) != 0 {
					t.Errorf("unmet: %q", got)
				}
			})
		}
		for _, b := range []backend.Boot{{Target: "Cd"}, {Target: "Usb"}, {Target: "UefiShell"}, {Target: "Floppy"},
			{Target: "UefiBootNext", Next: strangeOption}, {Target: "UefiBootNext", Next: "Boot0001"}, {Target: "UefiBootNext"}} {
			t.Run(b.Target+" "+b.Next+" has no device: nothing is written and it is said", func(t *testing.T) {
				r := newBootRig(t, firmwareStore())
				r.begin(1, b)
				if !bytes.Equal(r.file(), firmwareStore()) {
					t.Error("the store changed")
				}
				if got := r.v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
					t.Errorf("unmet: %q", got)
				}
				r.kill(1)
				r.begin(2, backend.Boot{Target: "None"})
				if got := r.v.Unmet(); len(got) != 0 || !bytes.Equal(r.file(), firmwareStore()) {
					t.Errorf("a start that asks for nothing leaves %q", got)
				}
			})
		}
	})
	t.Run("entries of devices the machine does not have are no target's", func(t *testing.T) {
		img := qemutest.NVRAM(
			qemutest.Global("Boot0001", qemutest.LoadOption("a disk gone", qemutest.DiskPath(0x12, 0, 0))),
			qemutest.Global("Boot0002", qemutest.LoadOption("another address", qemutest.PXEPath(0x10, [6]byte{2}))),
			qemutest.Global("Boot0003", qemutest.LoadOption("another slot", qemutest.PXEPath(0x0f, netMAC))),
			qemutest.Global("Boot0004", qemutest.LoadOption("another protocol", qemutest.PXE6Path(0x10, netMAC))),
			qemutest.Global("BootOrder", qemutest.NVOrder(1, 2, 3, 4)))
		for target, path := range map[string][]byte{"Hdd": qemutest.DiskPath(0x11, 0, 0), "Pxe": qemutest.PXEPath(0x10, netMAC),
			"UefiHttp": qemutest.HTTPPath(0x10, netMAC)} {
			r := newBootRig(t, img)
			r.begin(1, backend.Boot{Target: target})
			r.wantMade(target, 0, path)
			r.wantOrder(target, 1, 2, 3, 4)
		}
	})
	t.Run("an option past the devices of its kind has none", func(t *testing.T) {
		r := newRig(t)
		c := r.bootConfig()
		c.Options = append(c.Options, BootOption{"Boot000E", DeviceDisk}, BootOption{"Boot000F", DeviceNetwork})
		b := &bootRig{r, r.openWith(c)}
		for i, option := range []string{"Boot000E", "Boot000F"} {
			b.begin(uint64(i)+1, backend.Boot{Target: "UefiBootNext", Next: option}) //nolint:gosec // small
			if got := b.v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
				t.Errorf("%s: unmet: %q", option, got)
			}
		}
	})
	t.Run("an entry that is not active is no request's, and an order has it where there is no other", func(t *testing.T) {
		off := qemutest.LoadOption("off", qemutest.PXEPath(0x10, netMAC))
		off[0] = 0
		vars := []qemutest.NVVar{qemutest.Global("Boot0001", off), qemutest.Global("Boot0002", qemutest.LoadOption("d",
			qemutest.DiskPath(0x11, 0, 0))), qemutest.Global("BootOrder", qemutest.NVOrder(1, 2))}
		on := qemutest.Global("Boot0003", qemutest.LoadOption("on", qemutest.PXEPath(0x10, netMAC)))
		for _, c := range []struct {
			name string
			img  []byte
			boot backend.Boot
			want []uint16
		}{
			{"none is, and an order is written", qemutest.NVRAM(vars...),
				backend.Boot{Entries: `["Boot000B","Boot000A"]`, Written: 1}, []uint16{2, 1}},
			{"one out of the order is, and an order is written", qemutest.NVRAM(append(vars, on)...),
				backend.Boot{Entries: `["Boot000B","Boot000A"]`, Written: 1}, []uint16{2, 3, 1}},
		} {
			r := newBootRig(t, c.img)
			r.begin(1, c.boot)
			r.wantOrder(c.name, c.want...)
		}
		for want, img := range map[uint16][]byte{3: qemutest.NVRAM(append(vars, on)...), 0: qemutest.NVRAM(vars...)} {
			r := newBootRig(t, img)
			r.begin(1, backend.Boot{Target: "Pxe"})
			r.wantMade("Pxe", want, qemutest.PXEPath(0x10, netMAC))
		}
		r := newBootRig(t, qemutest.NVRAM(vars[0], vars[1], qemutest.Global("BootOrder", qemutest.NVOrder(2, 1))))
		r.begin(1, backend.Boot{})
		r.wantTold(r.v, bootOrdered(1, 0, captured)) // the network has no rank, as the firmware passes its entry over
	})
	t.Run("a machine without a disk has none to boot", func(t *testing.T) {
		r := newRig(t)
		c := r.bootConfig()
		c.Disks = nil
		b := &bootRig{r, r.openWith(c)}
		b.begin(1, backend.Boot{Target: "Hdd"})
		if got := b.v.Unmet(); !slices.Equal(got, []string{NoTarget}) {
			t.Errorf("unmet: %q", got)
		}
	})
	t.Run("an entry that is out of the boot order is the target's still", func(t *testing.T) {
		r := newBootRig(t, edited(firmwareStore(), sets("BootOrder", qemutest.NVOrder(diskNo))))
		r.begin(1, backend.Boot{Target: "Pxe"})
		if got := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(got, []uint16{pxeNo}) {
			t.Errorf("BootNext is %04x", got)
		}
	})
	t.Run("a store never booted is given the target's entry, beside the one that the firmware will add", func(t *testing.T) {
		r := newBootRig(t, nil)
		r.begin(1, backend.Boot{Target: "Pxe"})
		r.wantMade("Pxe", 0, qemutest.PXEPath(0x10, netMAC))
		if r.standing("BootOrder") != nil {
			t.Error("an order was written")
		}
	})
}

// wantMade requires an entry of ours of the number and path, which the next boot is to take.
func (r *bootRig) wantMade(what string, number uint16, path []byte) {
	r.t.Helper()
	if next := qemutest.Numbers(r.standing("BootNext")); !slices.Equal(next, []uint16{number}) {
		r.t.Errorf("%s: BootNext is %04x, want %04x", what, next, number)
	}
	e := entries(r.file())["Boot000"+string('0'+rune(number))]
	if !strings.HasSuffix(e, string(path)) || !strings.HasPrefix(e, "\x01\x00\x00\x00") {
		r.t.Errorf("%s: the entry is % x, want the path % x", what, e, path)
	}
}

func TestOneTimeBoot(t *testing.T) {
	t.Run("T-HOST-042", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.begin(1, backend.Boot{Target: "Pxe"})
		r.edit(sets("BootNext", nil)) // as the firmware does when it takes it
		r.kill(1)
		r.begin(2, backend.Boot{})
		if !sameEntries(entries(r.file()), entries(firmwareStore())) {
			t.Error("the entries changed, the OS's among them")
		}
		r.wantOrder("after the request", firmwareOrder...)
		if next := r.standing("BootNext"); next != nil {
			t.Errorf("BootNext is % x", next)
		}
		r.wantTold(r.v, bootOrdered(1, 0, asFirmware)) // at the first start, and no more
	})
	t.Run("one that the firmware never took is taken back where the request has gone, by another VM too", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.begin(1, backend.Boot{Target: "Pxe"})
		r.kill(1)
		r.v.Close()
		r.v = r.openWith(r.bootConfig())
		r.begin(1, backend.Boot{})
		if next := r.standing("BootNext"); next != nil {
			t.Errorf("BootNext is % x", next)
		}
	})
	t.Run("the guest's own next boot is left", func(t *testing.T) {
		r := newBootRig(t, edited(firmwareStore(), sets("BootNext", []byte{diskNo, 0})))
		r.begin(1, backend.Boot{})
		if next := r.standing("BootNext"); !bytes.Equal(next, []byte{diskNo, 0}) {
			t.Errorf("BootNext is % x", next)
		}
		r.kill(1)
		r.begin(2, backend.Boot{Target: "Pxe"})
		r.edit(sets("BootNext", []byte{secondNo, 0})) // an OS's, after the firmware took ours
		r.kill(2)
		r.begin(3, backend.Boot{})
		if next := r.standing("BootNext"); !bytes.Equal(next, []byte{secondNo, 0}) {
			t.Errorf("BootNext after ours was taken is % x", next)
		}
	})
	t.Run("setup is a bit that the firmware clears, the others of the word kept", func(t *testing.T) {
		r := newBootRig(t, edited(firmwareStore(), sets("OsIndications", []byte{4, 0, 0, 0, 0, 0, 0, 0x80})))
		r.begin(1, backend.Boot{Target: "BiosSetup"})
		if got := r.standing("OsIndications"); !bytes.Equal(got, []byte{5, 0, 0, 0, 0, 0, 0, 0x80}) {
			t.Errorf("the word is % x", got)
		}
		if r.standing("BootNext") != nil {
			t.Error("an entry was asked for too")
		}
		r.kill(1)
		r.begin(2, backend.Boot{})
		if got := r.standing("OsIndications"); !bytes.Equal(got, []byte{4, 0, 0, 0, 0, 0, 0, 0x80}) {
			t.Errorf("asked no more, the word is % x", got)
		}
	})
	t.Run("the guest asks for the same again once the firmware took it", func(t *testing.T) {
		for target, ask := range map[string]func([]qemutest.NVVar) []qemutest.NVVar{
			"Pxe": sets("BootNext", []byte{pxeNo, 0}), "BiosSetup": sets("OsIndications", []byte{1, 0, 0, 0, 0, 0, 0, 0}),
		} {
			r := newBootRig(t, firmwareStore())
			f := r.begin(1, backend.Boot{Target: target})
			r.handed(f, "Boot0003")
			r.edit(ask)
			r.kill(1)
			want := [2][]byte{r.standing("BootNext"), r.standing("OsIndications")}
			r.begin(2, backend.Boot{Nothing: true})
			b, err := os.ReadFile(filepath.Join(r.dir, noneFile))
			must(t, err)
			if !bytes.Equal(qemutest.NVStanding(b, "BootNext"), want[0]) ||
				!bytes.Equal(qemutest.NVStanding(b, "OsIndications"), want[1]) {
				t.Errorf("%s: the copy for a boot that finds nothing is without it", target)
			}
			r.kill(2)
			r.begin(3, backend.Boot{})
			if got := [2][]byte{r.standing("BootNext"), r.standing("OsIndications")}; !bytes.Equal(got[0], want[0]) ||
				!bytes.Equal(got[1], want[1]) {
				t.Errorf("%s: the guest asked for % x, and % x stands", target, want, got)
			}
		}
	})
	t.Run("a request that was put in for a process that did not start is taken back", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.handed(r.begin(1, backend.Boot{Target: "Pxe"}), "Boot0003")
		r.kill(1)
		qemu := r.v.set.QEMU
		r.v.set.QEMU = "/none"
		r.v.Do(backend.Order{Op: backend.Start, Start: 2, Boot: backend.Boot{Target: "Pxe"}})
		r.v.set.QEMU = qemu
		if r.standing("BootNext") == nil {
			t.Fatal("it was not put in")
		}
		r.begin(3, backend.Boot{})
		if got := r.standing("BootNext"); got != nil {
			t.Errorf("BootNext is % x", got)
		}
	})
	t.Run("the guest's own asking for setup is left", func(t *testing.T) {
		r := newBootRig(t, edited(firmwareStore(), sets("OsIndications", []byte{1, 0, 0, 0, 0, 0, 0, 0})))
		for i, b := range []backend.Boot{{}, {Target: "BiosSetup"}, {}} {
			r.begin(uint64(i)+1, b) //nolint:gosec // small
			if got := r.standing("OsIndications"); len(got) != 8 || got[0] != 1 {
				t.Errorf("start %d: the word is % x", i+1, got)
			}
		}
	})
}

// A continuous request is the next boot of every launch while it stands, and the guest's own order is never changed for it.
func TestContinuousBoot(t *testing.T) {
	always := backend.Boot{Target: "Pxe"}
	next := func(r *bootRig) []uint16 { return qemutest.Numbers(r.standing("BootNext")) }
	taken := func(r *bootRig, f *fake) { // as the firmware does
		r.t.Helper()
		r.edit(sets("BootNext", nil))
		r.handed(f, "Boot0003")
	}
	t.Run("it is asked for at each launch, and of none once it is withdrawn", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		for n := range uint64(2) {
			f := r.begin(n+1, always)
			if got := next(r); !slices.Equal(got, []uint16{pxeNo}) {
				t.Errorf("start %d: BootNext is %04x", n+1, got)
			}
			taken(r, f)
			r.kill(n + 1)
		}
		f := r.begin(3, always)
		r.v.Do(backend.Order{Op: backend.Reset, Start: 3, Resets: 1, Boot: always})
		r.next()
		if f.Alive() || next(r) == nil {
			t.Error("a reset under it is not given it")
		}
		r.kill(3) // before the firmware takes it
		r.begin(4, backend.Boot{})
		if !bytes.Equal(r.file(), firmwareStore()) {
			t.Error("it left something in the store")
		}
	})
	t.Run("what the guest does to its order stands, with the request and after it", func(t *testing.T) {
		for name, order := range map[string][]uint16{
			"a new entry first, as an installer puts it":            append([]uint16{9}, firmwareOrder...),
			"the entry first that a reinstall made anew":            {osNo, setupNo, diskNo, secondNo, pxeNo, shellNo},
			"the request's own entry moved down":                    {setupNo, pxeNo, osNo, diskNo, shellNo},
			"the request's own entry first":                         {pxeNo, setupNo, osNo, diskNo, shellNo},
			"the request's own entry gone, and others turned about": {secondNo, diskNo, osNo, shellNo},
		} {
			r := newBootRig(t, firmwareStore())
			f := r.begin(1, always)
			r.wantOrder(name+": before", firmwareOrder...)
			taken(r, f)
			r.edit(sets("BootOrder", qemutest.NVOrder(order...)))
			r.kill(1)
			r.begin(2, always)
			r.wantOrder(name+": with it", order...)
			r.v.Close()
			r.v = r.openWith(r.bootConfig())
			r.begin(1, backend.Boot{})
			r.wantOrder(name+": withdrawn", order...)
		}
	})
	t.Run("an entry that is made for it is in no order", func(t *testing.T) {
		r := newBootRig(t, qemutest.NVRAM(qemutest.Global("Boot0001", qemutest.LoadOption("d", qemutest.DiskPath(0x11, 0, 0))),
			qemutest.Global("BootOrder", qemutest.NVOrder(1))))
		r.begin(1, always)
		r.wantMade("Pxe", 0, qemutest.PXEPath(0x10, netMAC))
		r.wantOrder("with it", 1)
	})
	t.Run("the next boot that the guest asks for under it is lost, and one asked for at its end is kept", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		for n := range uint64(2) {
			r.handed(r.begin(n+1, always), "Boot0003")
			if got := next(r); !slices.Equal(got, []uint16{pxeNo}) {
				t.Errorf("start %d: BootNext is %04x", n+1, got)
			}
			r.edit(sets("BootNext", []byte{diskNo, 0}))
			r.kill(n + 1)
		}
		r.begin(3, backend.Boot{})
		if got := next(r); !slices.Equal(got, []uint16{diskNo}) {
			t.Errorf("BootNext is %04x once it is withdrawn", got)
		}
	})
	t.Run("an order written while it stands is the guest's at once", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.begin(1, always)
		r.kill(1)
		r.begin(2, backend.Boot{Target: "Pxe", Written: 1,
			Entries: `["Boot000D","Boot000B","Boot000C","Boot000A"]`})
		r.wantOrder("with it", secondNo, diskNo, pxeNo, setupNo, osNo, pxe6No, httpNo, usbNo, shellNo)
	})
}

// bootOrdered is the word of an order that the VM read back, of start n and as many orders written before.
func bootOrdered(n, written uint64, entries string) machine.GuestOrder {
	return machine.GuestOrder{Computer: "host", Start: n, Written: written, Entries: entries}
}

func TestBootOrderWritten(t *testing.T) {
	const asked = `["Boot000D","Boot000C","Boot000A","Boot000B"]`
	t.Run("an order is written by device, the entries no option stands for after them, and once", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		want := []uint16{secondNo, pxeNo, diskNo, setupNo, osNo, pxe6No, httpNo, usbNo, shellNo}
		r.begin(1, backend.Boot{Entries: asked, Written: 1})
		r.wantOrder("written", want...)
		if got := r.v.Unmet(); !slices.Equal(got, []string{NoOption}) {
			t.Errorf("unmet: %q", got)
		}
		r.wantTold(r.v, bootOrdered(1, 0, asFirmware)) // what was there, as of no order written; what is there now was asked for
		// The guest puts its OS's entry first, which no option stands for: the next boot leaves it there.
		guest := []uint16{osNo, secondNo, pxeNo, diskNo, setupNo, shellNo}
		r.edit(sets("BootOrder", qemutest.NVOrder(guest...)))
		r.kill(1)
		r.begin(2, backend.Boot{Entries: asked, Written: 1})
		r.wantOrder("the same order again", guest...)
		r.none(r.v)
		r.edit(sets("BootOrder", qemutest.NVOrder(shellNo, diskNo, secondNo, pxeNo)))
		r.kill(2)
		r.wantTold(r.v, bootOrdered(2, 1, `["Boot000B","Boot000C","Boot000D","Boot000A"]`))
		r.begin(3, backend.Boot{Entries: asked, Written: 1})
		r.wantOrder("the shell where the guest put it", shellNo, diskNo, secondNo, pxeNo)
	})
	t.Run("a store never booted is given an entry for each option that has a device", func(t *testing.T) {
		r := newBootRig(t, nil)
		r.begin(1, backend.Boot{Entries: asked, Written: 1})
		r.wantOrder("written", 0, 1, 2)
		got := entries(r.file())
		for i, path := range [][]byte{qemutest.DiskPath(0x11, 1, 0), qemutest.PXEPath(0x10, netMAC),
			qemutest.DiskPath(0x11, 0, 0)} {
			if e := got["Boot000"+string('0'+rune(i))]; !strings.HasSuffix(e, string(path)) {
				t.Errorf("entry %d is % x", i, e)
			}
		}
		r.none(r.v)
	})
	t.Run("an order that a dropped start carried is written by the next", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.begin(1, backend.Boot{})
		r.kill(2) // which took the place of the start 2 with the order
		r.begin(3, backend.Boot{Entries: asked, Written: 1})
		if got := r.order(); got[0] != secondNo {
			t.Errorf("the order is %04x", got)
		}
	})
	t.Run("with no order written the shell is last of what can boot, and the rest as it was", func(t *testing.T) {
		for _, c := range []struct{ was, want []uint16 }{
			{[]uint16{setupNo, shellNo, pxeNo, osNo, diskNo}, []uint16{setupNo, pxeNo, osNo, diskNo, shellNo}},
			{[]uint16{shellNo, setupNo, diskNo}, []uint16{diskNo, shellNo, setupNo}},
		} {
			r := newBootRig(t, edited(edited(firmwareStore(), unmarked), sets("BootOrder", qemutest.NVOrder(c.was...))))
			r.begin(1, backend.Boot{})
			r.wantOrder("no order", c.want...)
		}
	})
	t.Run("an entry that the firmware adds behind the shell is put ahead of it, and one that the guest put there is left",
		func(t *testing.T) {
			r := newBootRig(t, nil)
			img := edited(firmwareStore(), sets("BootOrder", qemutest.NVOrder(setupNo, diskNo, shellNo)))
			must(t, os.WriteFile(filepath.Join(r.dir, varsFile), img, 0o600))
			r.begin(1, backend.Boot{})
			r.edit(sets("BootOrder", qemutest.NVOrder(setupNo, diskNo, shellNo, pxeNo)))
			r.v.Close()
			r.v = r.openWith(r.bootConfig())
			r.begin(1, backend.Boot{})
			r.wantOrder("the firmware's addition", setupNo, diskNo, pxeNo, shellNo)
			r.edit(sets("BootOrder", qemutest.NVOrder(shellNo, diskNo, pxeNo, setupNo)))
			r.kill(1)
			r.begin(2, backend.Boot{})
			r.wantOrder("the guest's order", shellNo, diskNo, pxeNo, setupNo)
			r.v.Close()
			r.v = r.openWith(r.bootConfig())
			r.begin(1, backend.Boot{})
			r.wantOrder("the guest's order, for another VM", shellNo, diskNo, pxeNo, setupNo)
		})
	t.Run("a store of a VM that marked none has its order marked once", func(t *testing.T) {
		r := newBootRig(t, edited(firmwareStore(), unmarked))
		r.begin(1, backend.Boot{})
		if !bytes.Equal(r.file(), firmwareStore()) {
			t.Error("the store is not the one with its order known")
		}
	})
	t.Run("a text that is no order writes none", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		r.begin(1, backend.Boot{Entries: `{"a":`, Written: 1})
		if !bytes.Equal(r.file(), firmwareStore()) {
			t.Error("the store changed")
		}
	})
}

func TestBootOrderReadBack(t *testing.T) {
	turned := qemutest.NVOrder(osNo, secondNo, diskNo, pxeNo, shellNo)
	const told = `["Boot000D","Boot000B","Boot000C","Boot000A"]`
	// begun is a rig whose machine has heard the order that the store had at the start.
	begun := func(t *testing.T) (*bootRig, *fake) {
		r := newBootRig(t, firmwareStore())
		f := r.begin(1, backend.Boot{})
		r.wantTold(r.v, bootOrdered(1, 0, asFirmware))
		return r, f
	}
	t.Run("a store that has another order than the machine shows is told at the start", func(t *testing.T) { begun(t) })
	t.Run("at the guest's own reset, before it", func(t *testing.T) {
		r, f := begun(t)
		r.edit(sets("BootOrder", turned))
		f.GuestReset()
		r.wantTold(r.v, bootOrdered(1, 0, told), machine.GuestReset{Computer: "host", Start: 1})
		f.GuestReset()
		r.wantTold(r.v, machine.GuestReset{Computer: "host", Start: 1}) // told once
	})
	t.Run("at the firmware's handover", func(t *testing.T) {
		r, f := begun(t)
		r.edit(sets("BootOrder", turned))
		f.Tell(map[string]any{"console": "BdsDxe: starting Boot0001 \"x\" from PciRoot(0x0)/Pci(0x11,0x0)\r\n"})
		r.wantTold(r.v, booted(1, true), bootOrdered(1, 0, told))
	})
	t.Run("as the process ends by a kill, by a loss and by the guest's turning off", func(t *testing.T) {
		for name, end := range map[string]func(r *bootRig, f *fake){
			"kill": func(r *bootRig, _ *fake) { r.kill(1) },
			"loss": func(r *bootRig, f *fake) {
				f.Die()
				if got := <-r.told; got != (machine.GuestOff{Computer: "host", Start: 1, Lost: true}) {
					r.t.Errorf("told %+v", got)
				}
				r.kill(1)
			},
			"off": func(r *bootRig, f *fake) {
				f.GuestShutdown()
				if got := <-r.told; got != (machine.GuestOff{Computer: "host", Start: 1}) {
					r.t.Errorf("told %+v", got)
				}
				r.kill(1)
			},
		} {
			t.Run(name, func(t *testing.T) {
				r, f := begun(t)
				r.edit(sets("BootOrder", turned))
				end(r, f)
				r.wantTold(r.v, bootOrdered(1, 0, told))
			})
		}
	})
	t.Run("as a reset replaces the process, ahead of the order it is given", func(t *testing.T) {
		r, _ := begun(t)
		r.edit(sets("BootOrder", turned))
		r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Entries: captured, Written: 1}})
		r.next()
		r.wantTold(r.v, bootOrdered(1, 0, told))
		r.wantOrder("written", pxeNo, diskNo, secondNo, osNo, shellNo)
	})
	t.Run("a machine that is slow to take an order is told the last of those waiting, and the rest in order", func(t *testing.T) {
		r := newRig(t)
		held := make(chan struct{})
		first := true
		r.verdict = func(a machine.Act) machine.Result {
			if _, ordered := a.(machine.GuestOrder); ordered && first {
				first = false
				<-held
			}
			return machine.Result{Outcome: machine.Applied}
		}
		must(t, os.MkdirAll(r.dir, 0o700))
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), firmwareStore(), 0o600))
		b := &bootRig{r, r.openWith(r.bootConfig())}
		f := b.begin(1, backend.Boot{})
		if got := <-r.told; got != bootOrdered(1, 0, asFirmware) {
			t.Fatalf("told %+v", got)
		}
		b.edit(sets("BootOrder", turned))
		f.GuestReset()
		waitQueued(b.v, 2)
		b.edit(sets("BootOrder", qemutest.NVOrder(pxeNo, secondNo, osNo, diskNo, shellNo)))
		f.GuestReset()
		waitQueued(b.v, 3)
		close(held)
		b.wantTold(b.v, guestReset(1), bootOrdered(1, 0, `["Boot000A","Boot000D","Boot000C","Boot000B"]`), guestReset(1))
	})
	t.Run("a store in the middle of a write is not read", func(t *testing.T) {
		r, f := begun(t)
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), r.file()[:0x3000], 0o600))
		f.GuestReset()
		r.wantTold(r.v, machine.GuestReset{Computer: "host", Start: 1})
		if got := r.v.Unmet(); len(got) != 0 {
			t.Errorf("unmet: %q", got)
		}
	})
	t.Run("the order the machine shows is the one that is read back until another is known", func(t *testing.T) {
		r := newRig(t)
		must(t, os.MkdirAll(r.dir, 0o700))
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), firmwareStore(), 0o600))
		c := r.bootConfig()
		c.Order = []string{strangeOption, netOption, "Boot00FF", secondOption}
		b := &bootRig{r, r.openWith(c)}
		b.begin(1, backend.Boot{})
		b.wantTold(b.v, bootOrdered(1, 0, `["Boot000C","Boot000D","Boot00FF","Boot000A"]`))
		b.kill(1)
		b.begin(2, backend.Boot{Entries: `["Boot00FE","Boot000A","Boot000B"]`, Written: 1})
		b.edit(sets("BootOrder", qemutest.NVOrder(diskNo, pxeNo)))
		b.kill(2)
		b.wantTold(b.v, bootOrdered(2, 1, `["Boot00FE","Boot000B","Boot000A"]`))
	})
	t.Run("a VM that is given no options tells of none", func(t *testing.T) {
		r := newRig(t)
		must(t, os.MkdirAll(r.dir, 0o700))
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), firmwareStore(), 0o600))
		v := r.open()
		r.start(v, 1)
		v.Do(order(backend.Kill, 1))
		r.none(v)
	})
}

func TestResetWithBoot(t *testing.T) {
	reset := func(b backend.Boot) backend.Order {
		return backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: b}
	}
	took := "BdsDxe: starting Boot0003 \"x\" from PciRoot(0x0)/Pci(0x10,0x0)/MAC(525400123456,0x1)\r\n"
	for _, c := range []struct {
		name    string
		first   backend.Boot
		console string
		second  backend.Boot
		kept    bool
	}{
		{"nothing asked", backend.Boot{}, "", backend.Boot{}, true},
		{"the order written already", backend.Boot{Entries: captured, Written: 1}, "",
			backend.Boot{Entries: captured, Written: 1}, true},
		{"a one-time request that the firmware took, and none now", backend.Boot{Target: "Pxe"}, took, backend.Boot{}, true},
		{"a one-time request that it has not been seen to take", backend.Boot{Target: "Pxe"}, "", backend.Boot{}, false},
		{"one that it wrote of something else since", backend.Boot{Target: "Pxe"}, "BdsDxe: loading Boot0003\r\n", backend.Boot{},
			false},
		{"a request", backend.Boot{}, "", backend.Boot{Target: "Pxe"}, false},
		{"an order", backend.Boot{}, "", backend.Boot{Entries: captured, Written: 1}, false},
		{"a request that stands", backend.Boot{Target: "Pxe"}, took, backend.Boot{Target: "Pxe"}, false},
		{"nothing to be found", backend.Boot{}, "", backend.Boot{Nothing: true}, false},
		{"something to be found again", backend.Boot{Nothing: true}, "", backend.Boot{}, false},
		{"nothing to be found still", backend.Boot{Nothing: true}, "", backend.Boot{Nothing: true}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBootRig(t, firmwareStore())
			f := r.begin(1, c.first)
			if c.console != "" {
				f.Tell(map[string]any{"console": c.console})
				<-r.said
			}
			if c.console == took {
				for a := range r.told {
					if _, ok := a.(machine.GuestBoot); ok {
						break
					}
				}
			}
			f.Sync()
			r.v.Do(reset(c.second))
			if c.kept {
				if got := f.Sync(); !slices.Equal(got, []string{"system_reset"}) {
					t.Errorf("the process was asked %v", got)
				}
				return
			}
			g := r.next()
			if f.Alive() {
				t.Error("the process before it runs on")
			}
			if got := g.Sync(); !slices.Equal(got, []string{"qmp_capabilities", "cont"}) {
				t.Errorf("the new process was asked %v", got)
			}
			r.forget()
			g.GuestShutdown()
			r.wantTold(r.v, machine.GuestOff{Computer: "host", Start: 1, Resets: 1})
		})
	}
}

func TestNothingFound(t *testing.T) {
	r := newBootRig(t, firmwareStore())
	r.begin(1, backend.Boot{Target: "Cd"})
	r.kill(1)
	f := r.begin(2, backend.Boot{Nothing: true, Target: "Pxe"})
	if got := r.v.Unmet(); len(got) != 0 {
		t.Errorf("the launch before it is still said to lack %q", got)
	}
	args := strings.Join(f.Args, " ")
	if strings.Contains(args, "nvme") || strings.Contains(args, "netdev") {
		t.Errorf("the process has devices: %s", args)
	}
	if strings.Contains(args, filepath.Join(r.dir, varsFile)) {
		t.Error("the process has the machine's variables, which its firmware would strip of its entries")
	}
	if !bytes.Equal(r.file(), firmwareStore()) {
		t.Error("the store changed")
	}
	i := slices.IndexFunc(f.Args, func(a string) bool { return strings.HasPrefix(a, "if=pflash,unit=1,") })
	_, path, _ := strings.Cut(f.Args[i], "file=")
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, firmwareStore()) {
		t.Errorf("the process's variables are no copy of the machine's: %v", err)
	}
	must(t, os.WriteFile(path, qemutest.NVRAM(), 0o600))
	t.Run("what was asked of a boot before is not asked of it", func(t *testing.T) {
		for _, asked := range []backend.Boot{{Target: "BiosSetup"}, {Target: "Pxe"}} {
			r := newBootRig(t, firmwareStore())
			r.begin(1, asked)
			r.kill(1) // before the firmware took it
			r.begin(2, backend.Boot{Nothing: true})
			b, err := os.ReadFile(filepath.Join(r.dir, noneFile))
			must(t, err)
			if w := qemutest.NVStanding(b, "OsIndications"); len(w) > 0 && w[0] != 0 ||
				qemutest.NVStanding(b, "BootNext") != nil ||
				!slices.Equal(qemutest.Numbers(qemutest.NVStanding(b, "BootOrder")), firmwareOrder) {
				t.Errorf("%+v stands in the copy", asked)
			}
		}
	})
	r.forget()
	f.GuestReset()
	r.wantTold(r.v, machine.GuestReset{Computer: "host", Start: 2})
	r.kill(2)
	g := r.begin(3, backend.Boot{})
	args = strings.Join(g.Args, " ")
	for _, want := range []string{"nvme", "netdev", filepath.Join(r.dir, varsFile)} {
		if !strings.Contains(args, want) {
			t.Errorf("the next process lacks %s: %s", want, args)
		}
	}
	if !bytes.Equal(r.file(), firmwareStore()) {
		t.Error("the store of the machine changed")
	}
	r.v.Close()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the copy outlives the VM: %v", err)
	}
}

// A store that cannot be used is never replaced or changed, the boot goes on without what it was asked, and that is said.
func TestStoreUnusable(t *testing.T) {
	ask := backend.Boot{Target: "Pxe", Entries: captured, Written: 1}
	for name, c := range map[string]struct {
		img  []byte
		want string
	}{
		"broken":  {[]byte("no store"), NoStore},
		"pending": {qemutest.NVPending(firmwareStore(), false), StorePending},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBootRig(t, firmwareStore())
			path := filepath.Join(r.dir, varsFile)
			must(t, os.WriteFile(path, c.img, 0o600))
			f := r.begin(1, ask)
			if got := f.Sync(); !slices.Equal(got, []string{"qmp_capabilities", "cont"}) {
				t.Errorf("the process was asked %v", got)
			}
			if !bytes.Equal(r.file(), c.img) {
				t.Error("the store changed")
			}
			if got := r.v.Unmet(); !slices.Equal(got, []string{c.want}) {
				t.Errorf("unmet: %q", got)
			}
			if got := r.handed(f, "Boot0001"); !got.Ungiven || !got.OrderUngiven {
				t.Errorf("the boot is said to have been given what it was asked: %+v", got)
			}
			must(t, os.WriteFile(path, firmwareStore(), 0o600))
			r.kill(1)
			r.begin(2, ask)
			if got := r.order(); got[0] != pxeNo || !slices.Equal(qemutest.Numbers(r.standing("BootNext")), []uint16{pxeNo}) {
				t.Errorf("a store that can be used again was not given the order: %04x", got)
			}
		})
	}
	t.Run("full", func(t *testing.T) {
		room := qemutest.NVEnd - qemutest.NVFirst
		img := qemutest.NVRAM(qemutest.Global("big", make([]byte, room-60-8-40)))
		r := newBootRig(t, img)
		f := r.begin(1, backend.Boot{Target: "Pxe"})
		if got := r.v.Unmet(); !bytes.Equal(r.file(), img) || !slices.Equal(got, []string{NoStore}) {
			t.Errorf("unmet: %q", got)
		}
		if !r.handed(f, "Boot0001").Ungiven {
			t.Error("the boot is said to have been given its request")
		}
		r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1})
		if got := r.handed(f, "Boot0001"); got.Ungiven || got.OrderUngiven {
			t.Errorf("a boot that was asked nothing is said to lack it: %+v", got)
		}
	})
	t.Run("a boot that asks for the setup on one lacks it, and a store with no order is left as it is", func(t *testing.T) {
		r := newBootRig(t, nil)
		img := r.file()
		r.begin(1, backend.Boot{})
		if !bytes.Equal(r.file(), img) {
			t.Error("a store that nothing is put in was written")
		}
		r.kill(1)
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), []byte("no store"), 0o600))
		if !r.handed(r.begin(2, backend.Boot{Target: "BiosSetup"}), "Boot0001").Ungiven {
			t.Error("the boot is said to have been given its request")
		}
	})
	t.Run("a boot that was given its request, or asks for a device that there is none of, lacks nothing", func(t *testing.T) {
		for _, c := range []struct {
			img    []byte
			target string
		}{{firmwareStore(), "Pxe"}, {firmwareStore(), "Cd"}, {[]byte("no store"), "Cd"}, {[]byte("no store"), ""}} {
			r := newBootRig(t, firmwareStore())
			must(t, os.WriteFile(filepath.Join(r.dir, varsFile), c.img, 0o600))
			if r.handed(r.begin(1, backend.Boot{Target: c.target}), "Boot0003").Ungiven {
				t.Errorf("%q on a store of %d bytes is said not to be given", c.target, len(c.img))
			}
		}
	})
	t.Run("an order that the store has is not one that a boot lacks", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		order := backend.Boot{Entries: captured, Written: 1}
		if got := r.handed(r.begin(1, order), "Boot0001"); got.OrderUngiven {
			t.Error("the boot that put it in is said to lack it")
		}
		r.kill(1)
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), []byte("no store"), 0o600))
		if got := r.handed(r.begin(2, order), "Boot0001"); got.OrderUngiven {
			t.Error("a boot on a broken store is said to lack it")
		}
	})
	t.Run("not writable", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		must(t, os.Chmod(r.dir, 0o500))
		t.Cleanup(func() { os.Chmod(r.dir, 0o700) })
		r.begin(1, ask)
		if got := r.v.Unmet(); !bytes.Equal(r.file(), firmwareStore()) || !slices.Equal(got, []string{NoOption, NoStore}) {
			t.Errorf("unmet: %q", got)
		}
		must(t, os.Chmod(r.dir, 0o700))
		r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: ask})
		r.next()
		if got := r.order(); got[0] != pxeNo {
			t.Errorf("the order is %04x once the store can be written", got)
		}
	})
	t.Run("a store that nothing is put in is not written", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		was, err := os.Stat(filepath.Join(r.dir, varsFile))
		must(t, err)
		r.begin(1, backend.Boot{})
		if is, err := os.Stat(filepath.Join(r.dir, varsFile)); err != nil || !os.SameFile(was, is) {
			t.Errorf("it is another file: %v", err)
		}
	})
	t.Run("a store is written whole beside itself, and nothing is left of the writing", func(t *testing.T) {
		r := newBootRig(t, firmwareStore())
		path := filepath.Join(r.dir, varsFile)
		held, err := os.Open(path)
		must(t, err)
		defer held.Close()
		r.begin(1, backend.Boot{Target: "Pxe"})
		old := make([]byte, len(firmwareStore()))
		if _, err := held.ReadAt(old, 0); err != nil || !bytes.Equal(old, firmwareStore()) {
			t.Errorf("the store was written over in place: %v", err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("the new one is %v, %v", fi.Mode(), err)
		}
		ents, _ := os.ReadDir(r.dir)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, []string{"disk0.raw", "disk1.raw", varsFile}) {
			t.Errorf("the directory holds %q", names)
		}
	})
}

func TestOpenVariables(t *testing.T) {
	for name, c := range map[string]struct {
		template, store []byte
		want            error
	}{
		"a template that is none": {[]byte("variables"), nil, ErrVariables},
		"a store that is none":    {qemutest.NVRAM(), []byte("variables"), ErrVariables},
		"a write pending":         {qemutest.NVRAM(), qemutest.NVPending(qemutest.NVRAM(), false), nil},
	} {
		r := newRig(t)
		must(t, os.WriteFile(r.vars, c.template, 0o600))
		if c.store != nil {
			must(t, os.MkdirAll(r.dir, 0o700))
			must(t, os.WriteFile(filepath.Join(r.dir, varsFile), c.store, 0o600))
		}
		v, err := Open(r.settings(), r.config())
		if err != c.want { //nolint:errorlint // an error of the package's own, as it is
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if v != nil {
			v.Close()
		}
		if c.store != nil {
			if b, _ := os.ReadFile(filepath.Join(r.dir, varsFile)); !bytes.Equal(b, c.store) {
				t.Errorf("%s: the store changed", name)
			}
		}
		if _, err := os.Stat(filepath.Join(r.dir, varsFile)); c.store == nil && err == nil {
			t.Errorf("%s: it was copied", name)
		}
	}
}

// What a tyto that was killed left half written is cleared away as that file is written again, and nothing else of the directory.
func TestOpenClearsWhatWasHalfWritten(t *testing.T) {
	r := newRig(t)
	must(t, os.MkdirAll(r.dir, 0o700))
	// A user's backups are named as a person would name them, and are kept.
	kept := []string{"vars.fd.bak", "vars.fd.", "vars.fd.12x", "disk9.raw", "disk.raw.123", "disk0.raw.12x", "vars.fd2.7",
		"vars-none.fd.old", "disk0.raw.1", "vars.fd.20261221", "vars-none.fd.7"}
	for _, name := range append([]string{wholefile.Temp(varsFile), wholefile.Temp("disk0.raw")}, kept...) {
		must(t, os.WriteFile(filepath.Join(r.dir, name), []byte("x"), 0o600))
	}
	// A directory is nobody's half of a file, whatever its name.
	folder := wholefile.Temp(varsFile) + "9"
	must(t, os.Mkdir(filepath.Join(r.dir, folder), 0o700))
	v := r.openWith(r.disked("S-1"))
	ents, err := os.ReadDir(r.dir)
	must(t, err)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	want := append([]string{varsFile, folder, "disk0.raw"}, kept...)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the directory holds %q, want %q", names, want)
	}
	half := filepath.Join(r.dir, wholefile.Temp(varsFile))
	must(t, os.WriteFile(half, []byte("x"), 0o600))
	r.wantInUse()
	if _, err := os.Stat(half); err != nil {
		t.Errorf("a VM that has not the directory cleared it: %v", err)
	}
	v.Close()
	must(t, os.WriteFile(r.diskPath(0), []byte("an image of ours"), 0o600))
	v = r.openWith(r.disked("S-1"))
	if b, err := os.ReadFile(r.diskPath(0)); err != nil || string(b) != "an image of ours" {
		t.Errorf("the disk holds %q, %v", b, err)
	}
	none := filepath.Join(r.dir, wholefile.Temp(noneFile))
	must(t, os.WriteFile(none, []byte("x"), 0o600))
	v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Nothing: true}})
	if _, err := os.Stat(none); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the half of the variables of a boot that finds nothing is there still: %v", err)
	}
}

// Close keeps the directory until an order that is at the variables is done with them.
func TestCloseWaitsForTheStore(t *testing.T) {
	r := newBootRig(t, firmwareStore())
	r.v.st.mu.Lock() // the order is held where it is about to load the store
	release := sync.OnceFunc(r.v.st.mu.Unlock)
	defer release()
	done, closed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		r.v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "Pxe"}})
	}()
	r.v.mu.Lock()
	for r.v.number != 1 {
		r.v.mu.Unlock()
		runtime.Gosched()
		r.v.mu.Lock()
	}
	r.v.mu.Unlock()
	go func() { r.v.Close(); close(closed) }()
	for !r.v.isClosed() {
		runtime.Gosched()
	}
	r.wantInUse()
	release()
	<-done
	<-closed
	next := r.openWith(r.bootConfig())
	next.Close()
}

// The firmware's setup, opened as it was asked for, is a word of its own, once for a boot that asked; a setup or a menu that a
// person opens is none.
func TestSetupOpened(t *testing.T) {
	const setup = "BdsDxe: starting Boot0000 \"x\" from Fv(7CB8BDC9)/FvFile(462CAA21-7614-4503-836E-8AB6F4662331)\r\n"
	opened := machine.GuestBoot{Computer: "host", Start: 1, Setup: true}
	t.Run("asked", func(t *testing.T) {
		r := newBootRig(t, nil)
		f := r.begin(1, backend.Boot{Target: "BiosSetup"})
		f.Tell(map[string]any{"console": setup + setup})
		r.wantTold(r.v, opened)
		f.Tell(map[string]any{"console": "BdsDxe: starting Boot0001 \"x\" from PciRoot(0x0)/Pci(0x11,0x0)\r\n"})
		r.wantTold(r.v, booted(1, true))
	})
	t.Run("not asked", func(t *testing.T) {
		r := newBootRig(t, nil)
		f := r.begin(1, backend.Boot{Target: "Pxe"})
		f.Tell(map[string]any{"console": setup + "BdsDxe: starting Boot0001 \"x\" from PciRoot(0x0)/Pci(0x11,0x0)\r\n"})
		r.wantTold(r.v, booted(1, true))
	})
	t.Run("a reset after it keeps the process", func(t *testing.T) {
		r := newBootRig(t, nil)
		f := r.begin(1, backend.Boot{Target: "BiosSetup"})
		f.Tell(map[string]any{"console": setup})
		r.wantTold(r.v, opened)
		f.Sync()
		r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1})
		if got := f.Sync(); !slices.Equal(got, []string{"system_reset"}) {
			t.Errorf("the process was asked %v", got)
		}
	})
}

// A firmware may keep its store at the start of a flash of 64 MiB, whose size is the machine's.
func TestStoreInLargerFlash(t *testing.T) {
	const size = 64 << 20
	tail := []byte("behind the volume")
	r := newRig(t)
	img := qemutest.NVRAM(qemutest.Global("Timeout", []byte{5, 0}))
	f, err := os.OpenFile(r.vars, os.O_WRONLY|os.O_TRUNC, 0)
	must(t, err)
	_, err = f.Write(img)
	must(t, err)
	_, err = f.WriteAt(tail, size/2)
	must(t, err)
	must(t, f.Truncate(size))
	must(t, f.Close())
	whole := func(when, name string) []byte {
		t.Helper()
		path := filepath.Join(r.dir, name)
		got, err := os.ReadFile(path)
		must(t, err)
		if len(got) != size || !bytes.HasPrefix(got[size/2:], tail) {
			t.Fatalf("%s: the flash is %d bytes, or has lost what was behind the volume", when, len(got))
		}
		fi, err := os.Stat(path)
		must(t, err)
		if used := fi.Sys().(*syscall.Stat_t).Blocks * 512; used > size/2 {
			t.Errorf("%s: the file takes %d bytes of the disk", when, used)
		}
		return got
	}
	v := r.openWith(r.bootConfig())
	whole("the directory's copy", varsFile)
	v.Do(backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "Pxe"}})
	r.next().Sync()
	if qemutest.NVStanding(whole("a boot that is asked something", varsFile)[:len(img)], "BootNext") == nil {
		t.Error("the store was not given what the boot was asked")
	}
	v.Do(backend.Order{Op: backend.Kill, Start: 1})
	v.Do(backend.Order{Op: backend.Start, Start: 2, Boot: backend.Boot{Nothing: true}})
	r.next().Sync()
	whole("a boot that finds nothing", noneFile)
}

func TestCopyOfWhatCannotBeRead(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "copy"))
	must(t, err)
	defer f.Close()
	broken := errors.New("broken")
	if err := copySparse(f, io.MultiReader(strings.NewReader("some"), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Errorf("copied, with %v", err)
	}
}

// A boot that finds nothing runs on a copy of the store: where there is no room for one, that is said as the host is lost.
func TestNoCopyOfStore(t *testing.T) {
	r := newBootRig(t, firmwareStore())
	must(t, os.MkdirAll(filepath.Join(r.dir, noneFile, "full"), 0o700))
	r.begin(1, backend.Boot{Nothing: true})
	if got := r.v.Unmet(); !slices.Equal(got, []string{NoStore}) {
		t.Errorf("unmet: %q", got)
	}
}
