// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/vfiouser"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

// slotVendor makes the devices of the slots, whose memory is one page each.
const slotVendor, slotMemory = 0xfff1, 4096

// function is a function of a device in a slot: a virtual one, or one that has virtual functions.
func function(device uint16, virtual bool) *vfiouser.Device {
	d := vfiouser.Endpoint(slotVendor, device, 0xff0000)
	d.Memory = slotMemory
	if !virtual {
		// A capability for the program to put the one of the virtual functions behind, whose contents are the program's.
		const serial, functions = 0x100, 0x140
		binary.LittleEndian.PutUint32(d.Config[serial:], functions<<20|1<<16|0x0003)
		binary.LittleEndian.PutUint32(d.Config[functions:], 1<<16|0x0010)
	}
	return d
}

// serveFunction has the device answer each program that connects to the socket at path, until the test ends.
func serveFunction(t *testing.T, path string, d *vfiouser.Device) {
	t.Helper()
	l, err := net.Listen("unix", path)
	testkit.Must(t, err)
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = d.Serve(c)
			}()
		}
	}()
}

// takesFunctions skips the test where tyto refuses the program for want of virtual functions.
func takesFunctions(t *testing.T, qemu string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "host-") // short, for it holds the names of sockets
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	v, err := vm.Open(vm.Settings{QEMU: qemu, Memory: 512}, vm.Config{Directory: dir, Computer: hostComputer, Clock: clock.Real(),
		Tell:  func(machine.Act) machine.Result { return machine.Result{} },
		Slots: vm.Slots{1: {Socket: "/r/a", Functions: vm.Functions{Count: 1, Socket: "/r/b"}}}})
	if errors.Is(err, vm.ErrNoFunctions) {
		t.Skip("PENDING: the program's vfio-user device cannot be a virtual function")
	}
	testkit.Must(t, err)
	v.Close()
}

// The virtual functions of a device in a slot, more than a device number has functions, are there for the guest once its driver
// turns them on, each at the place of its number beside the physical one, and the device of the next slot stays where it was, as
// does the PCI layout that the guest is shown.
func TestHostSlotFunctions(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-102", func(t *testing.T) {
		takesFunctions(t, qemu)
		const count = 9
		cfg := hostRig(t, qemu, img, sentAtOnce(), machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`),
			machines.Write("platforms/counted/pci/host/invented.yaml", inventedLayout))
		cfg.Host.PCILayout = true
		dir := testkit.SocketDir(t)
		at := func(name string) string { return filepath.Join(dir, name) }
		for i := range count {
			serveFunction(t, at(fmt.Sprintf("card.vf%d", i+1)), function(2, true))
		}
		serveFunction(t, at("card"), function(1, false))
		serveFunction(t, at("other"), function(3, true))
		cfg.Host.Slots = vm.Slots{1: {Socket: at("card"), Functions: vm.Functions{Count: count, Socket: at("card.vf%f")}},
			2: {Socket: at("other")}}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		h.reset("On")
		h.booted()
		// slots are the places of what is behind the slots' ports, with its vendor and its device, and shown is what the layout
		// has on other buses.
		slots := func() (out, shown []string) {
			t.Helper()
			for _, f := range h.layout() {
				place, numbers, _ := strings.Cut(f, "=")
				switch id, _, _ := strings.Cut(numbers, ","); {
				case strings.HasPrefix(place, "0000:00/08.0/"), strings.HasPrefix(place, "0000:00/09.0/"):
					out = append(out, place+"="+id)
				case !strings.HasPrefix(place, "0000:00/"):
					shown = append(shown, f)
				}
			}
			return out, shown
		}
		want := []string{"0000:00/08.0/00.0=fff1:0001", "0000:00/09.0/00.0=fff1:0003"}
		got, shown := slots()
		if !slices.Equal(got, want) {
			t.Errorf("before its driver has turned any on the guest has %q, want %q", got, want)
		}
		const card = "0000:40/01.0/00.0/04.0/00.0=bbbb:0002,030200,cccc:0012,a1,16.0x8,32.0x16"
		if !slices.Contains(shown, card) {
			t.Errorf("of the layout the guest has %q, want %q among it", shown, card)
		}
		testkit.Must(t, h.n.Host().Type(fmt.Sprintf("functions 0000:00/08.0/00.0 %d\n", count)))
		if got := h.console.wait("functions"); !slices.Equal(got, []string{fmt.Sprint(count)}) {
			t.Fatalf("the guest turned on %q, want %d", got, count)
		}
		for i := range count {
			want = slices.Insert(want, i+1, fmt.Sprintf("0000:00/08.0/%02x.%d=fff1:0002", (i+1)/8, (i+1)%8))
		}
		got, still := slots()
		if !slices.Equal(got, want) {
			t.Errorf("with %d turned on the guest has %q, want %q", count, got, want)
		}
		if !slices.Equal(still, shown) {
			t.Errorf("with %d turned on the guest has %q of the layout, want %q as before", count, still, shown)
		}
	})
}
