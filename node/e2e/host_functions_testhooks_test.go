// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/pcie/configspace"
	"github.com/sineferro/libhootl/pcie/vfiouser"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
)

// slotVendor makes the devices of the slots, whose memory is one page each.
const slotVendor, slotMemory = 0xfff1, 4096

// function is a function of a device in a slot: a virtual one, or one that has virtual functions.
func function(device uint16, virtual bool) configspace.Description {
	f := configspace.Description{Vendor: slotVendor, Device: device, Class: 0xff0000, Speed: 1, Width: 1,
		BARs: []configspace.BAR{{Size: slotMemory}}}
	if !virtual {
		// The program puts one of its own in the place of the capability.
		f.VFs = &configspace.VFs{Count: 1, Device: device, BAR: slotMemory}
	}
	return f
}

// countedDevice is a device that tells its server of each program that has it.
type countedDevice struct {
	vfiouser.Nothing
	s *slotServer
}

func (c countedDevice) OnAttach(*vfiouser.Host) {
	c.s.joined()
	c.s.connected.Add(1)
}

func (c countedDevice) OnDetach() {
	c.s.gone()
	select {
	case c.s.left <- struct{}{}:
	default:
	}
}

// slotServer is a function that is served: how many programs have connected, and a word for one that has left.
type slotServer struct {
	connected atomic.Int32
	left      chan struct{}

	mu       sync.Mutex
	attached int      // how many programs are connected
	identity string   // what the device was last told that it is
	had      []string // the identity that it had at each connection
}

// tells has the function take an identity at the control socket at path, and another than it has only while nobody is connected.
func (s *slotServer) tells(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	testkit.Must(t, err)
	server := &http.Server{ReadHeaderTimeout: failsafe, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.attached > 0 && string(b) != s.identity {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.identity = string(b)
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { server.Close() })
}

// is requires that the function was the part of this serial number as the last program connected.
func (s *slotServer) is(t *testing.T, serial string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if last := s.had[len(s.had)-1]; !strings.Contains(last, `"serialNumber":"`+serial+`"`) {
		t.Errorf("the device was %s as the last program connected, want the serial number %s", last, serial)
	}
}

// joined counts a program that has connected, and gone one that has left.
func (s *slotServer) joined() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attached++
	s.had = append(s.had, s.identity)
}

func (s *slotServer) gone() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attached--
}

// serveFunction has the device answer each program that connects to the socket at path, until the test ends.
func serveFunction(t *testing.T, path string, f configspace.Description) *slotServer {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	testkit.Must(t, err)
	t.Cleanup(func() { l.Close() })
	s := &slotServer{left: make(chan struct{}, 1)}
	go func() { _ = vfiouser.Serve(context.Background(), l, vfiouser.NewFunction(f, countedDevice{s: s}), nil) }()
	return s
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

// The device of a slot that names a part goes and comes with the part while the guest runs: it answers until the guest has let go
// of it, which ends the connection to the program that serves it, and is back by a new one. The next power-on has it as the part
// is by then. The PCI layout does not show the part a second time. The program is told which part it is ahead of each connection.
func TestHostSlotPart(t *testing.T) {
	qemu, img := realHost(t)
	t.Run("T-HOST-106", func(t *testing.T) {
		cfg := hostRig(t, qemu, img, sentAtOnce(), machines.Replace(countedFile, `PowerState: "On"`, `PowerState: "Off"`),
			machines.Write("platforms/counted/pci/host/invented.yaml", inventedLayout))
		cfg.Host.PCILayout = true
		path := filepath.Join(testkit.SocketDir(t), "card")
		card := serveFunction(t, path, function(1, true))
		card.tells(t, path+".control")
		cfg.Host.Slots = vm.Slots{1: {Socket: path, Part: "card1", Control: path + ".control"}}
		h := serveHostOn(t, cfg, img, "", journeyClock())
		// has waits until the guest has the device or has not, and wants as many connections as there have been by then.
		const uncounted = -1
		has := func(when string, there bool, connections int32) {
			t.Helper()
			const slot, layouts = "0000:00/08.0/00.0=fff1:0001,", "=bbbb:0002,"
			for until := time.Now().Add(failsafe); ; {
				got := h.layout()
				if slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, layouts) }) {
					t.Fatalf("%s: the layout shows the part too: %q", when, got)
				}
				if slices.ContainsFunc(got, func(f string) bool { return strings.HasPrefix(f, slot) }) == there {
					break
				}
				if time.Now().After(until) {
					t.Fatalf("%s: the guest has %q, want the device there = %t", when, got, there)
				}
			}
			if got := card.connected.Load(); got != connections && connections != uncounted {
				t.Errorf("%s: the program had %d connections, want %d", when, got, connections)
			}
		}
		h.reset("On")
		h.booted()
		has("at the start", true, 1)
		card.is(t, "SYN-CRD-0001")
		pid := h.pid()
		testkit.Must(t, h.n.Host().Type("watch 0000:00/08.0/00.0\n"))
		h.console.wait("watching")
		h.act("remove", `{"component":"card1"}`)
		if got := h.console.wait("watched"); len(got) != 0 {
			t.Error("the device stopped answering before the guest let go of it")
		}
		has("with the part out", false, 1)
		select {
		case <-card.left:
		case <-time.After(failsafe):
			t.Error("the program's connection goes on once the guest has let go of the device")
		}
		h.act("reseat", `{"component":"card1"}`)
		has("with the part back", true, 2)
		h.act("replace", `{"component":"card1","serial":"SYN-CARD-0003"}`)
		for until := time.Now().Add(failsafe); card.connected.Load() < 3 && time.Now().Before(until); {
			h.layout()
		}
		has("with another part", true, 3)
		card.is(t, "SYN-CARD-0003")
		h.act("replace", `{"component":"card1","serial":"SYN-CARD-0002"}`)
		h.act("remove", `{"component":"card1"}`)
		has("with the part out again, right after it was replaced", false, uncounted)
		if got := h.pid(); got != pid {
			t.Errorf("the host's process is %d, want %d still", got, pid)
		}
		h.off("ForceOff")
		h.act("reseat", `{"component":"card1"}`)
		before := card.connected.Load()
		h.reset("On")
		h.booted()
		has("after a power cycle", true, before+1)
		card.is(t, "SYN-CARD-0002")
		if got := h.n.Validity().Divergences; slices.ContainsFunc(got, func(d operator.Divergence) bool {
			return d.Kind == operator.HostBoot && strings.Contains(d.What, "slot 1 ")
		}) {
			t.Errorf("the slot is named: %+v", got)
		}
	})
}
