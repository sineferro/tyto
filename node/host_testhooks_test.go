// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/operator"
)

func TestHostOpens(t *testing.T) {
	t.Run("a node with no settings opens none, and a snapshot of it holds the computer on", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, levelsRig(t))
		adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		if n := len(fs.opened()); n != 0 {
			t.Errorf("a node with no settings opened %d hosts", n)
		}
	})
	t.Run("a node opens one in its own directory, for the computer its BMC powers, with the settings", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := hostCfg(t)
		modelServed(t, cfg)
		got := fs.opened()
		if len(got) != 1 {
			t.Fatalf("opened %d hosts", len(got))
		}
		if want := filepath.Join(cfg.Host.Directory, "node-1"); got[0].cfg.Directory != want ||
			got[0].cfg.Computer != theComputer || got[0].set != cfg.Host.Settings || got[0].cfg.Tell == nil ||
			got[0].cfg.Clock == nil {
			t.Errorf("opened %+v with %+v", got[0].cfg, got[0].set)
		}
	})
	t.Run("the console is on the second serial port where the platform says so, and else on the first", func(t *testing.T) {
		for stated, second := range map[string]bool{"": false, "hosts: {host: {consolePort: ttyS0}}\n": false,
			"hosts: {host: {consolePort: ttyS1}}\n": true} {
			fs := hostsFaked(t)
			cfg := levelRig(t, "levels", machines.Replace("platforms/levels/hardware.yaml", "wiring:\n", stated+"wiring:\n"))
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
			modelServed(t, cfg)
			if got := fs.opened()[0].cfg.SecondPort; got != second {
				t.Errorf("a platform with %q has the console on the second port: %t", stated, got)
			}
		}
	})
	t.Run("a host is given its start once the node is bound, the computer being on", func(t *testing.T) {
		fs := hostsFaked(t)
		modelServed(t, hostCfg(t))
		if got := fs.opened()[0].Orders(t, 1); got[0].Op != "start" || got[0].Start != 1 {
			t.Errorf("the host was given %+v", got)
		}
	})
	t.Run("two nodes use two directories", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := hostCfg(t)
		cfg.RedfishAddr, cfg.AdminAddr = testkit.Loopback(), testkit.Loopback()
		nodes, err := cfg.Bind(t, Replicas{Count: 2}, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeAll(nodes) })
		got := fs.opened()
		if len(got) != 2 || got[0].cfg.Directory != filepath.Join(cfg.Host.Directory, "node-1") ||
			got[1].cfg.Directory != filepath.Join(cfg.Host.Directory, "node-2") {
			t.Errorf("the nodes' directories are %q", directories(got))
		}
	})
	t.Run("a node that is not modelled has no host", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := capturedCfg(t, machines.Named(t, "levels"))
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrNoHost) {
			t.Errorf("a replay with settings for a host = %v, want ErrNoHost", err)
		}
		if len(fs.opened()) != 0 {
			t.Error("a host was opened for a node that has none")
		}
	})
	t.Run("a computer without a host has none to run", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := levelRig(t, "levels", machines.Replace("platforms/levels/hardware.yaml", "regions: [power, boot-progress]",
			"regions: [power]"))
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrNoHost) {
			t.Errorf("a machine with no host = %v, want ErrNoHost", err)
		}
		if len(fs.opened()) != 0 {
			t.Error("a host was opened for a computer that has none")
		}
	})
	t.Run("a VM that does not open refuses the start, and the error names the step", func(t *testing.T) {
		openVMWith(func(vm.Settings, vm.Config) (vm.Host, error) { return nil, vm.ErrFirmware })
		t.Cleanup(func() { openVMWith(nil) })
		_, err := hostCfg(t).New(t, clock.NewDriven(epoch))
		if !errors.Is(err, ErrHost) || !errors.Is(err, vm.ErrFirmware) {
			t.Errorf("the start = %v, want ErrHost naming the firmware", err)
		}
	})
	t.Run("the VM is given the PCI layout that is for the bundle, where the settings ask for it", func(t *testing.T) {
		cfg := levelRig(t, "counted", machines.Write("platforms/counted/pci/host/invented.yaml", countedPCI))
		cfg.Host = hostCfg(t).Host
		if got := openedWith(t, cfg); got.PCI != nil {
			t.Errorf("unasked, the VM is given %v", got.PCI)
		}
		cfg.Host.PCILayout = true
		if got := openedWith(t, cfg).PCI; len(got) != 2 || got[1].Part != "card1" {
			t.Errorf("the VM is given %v", got)
		}
		cfg = hostCfg(t)
		cfg.Host.PCILayout = true
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrHost) || !errors.Is(err, ErrNoPCILayout) {
			t.Errorf("without a layout the start = %v, want %v", err, ErrNoPCILayout)
		}
	})
	t.Run("the VM is told what of the layout is gone, and what carries each part", func(t *testing.T) {
		cfg := levelRig(t, "counted", machines.Replace("platforms/counted/hardware.yaml", "  chassis: {kind: chassis}\n",
			"  chassis: {kind: chassis}\n  chip1: {kind: chip, board: card1}\n"+
				"  chip2: {kind: chip, board: card1}\nlinks:\n  card1: {width: 8}\n"),
			machines.Replace("platforms/counted/hardware.yaml", "hosts:\n", "  chip2: {parent: card1, regions: [power], "+
				"parentEvents: {ac-loss: propagate, power-on: propagate, power-off: propagate}}\nhosts:\n"),
			machines.Write("platforms/counted/pci/host/invented.yaml", partsPCI("card1", "chip1", "chip2", "chassis")))
		cfg.Host = hostCfg(t).Host
		cfg.Host.PCILayout = true
		fs := hostsFaked(t)
		n := modelServed(t, cfg).n
		fitted := func(part string) bool {
			at := pci.Address{Bus: 0x40, Device: uint8(1 + slices.Index([]string{"card1", "chip1", "chip2", "chassis"}, part))}
			return !fs.opened()[0].cfg.Gone()[at]
		}
		if got := fs.opened()[0].cfg.Boards; got["chip1"] != "card1" || got["card1"] != "" {
			t.Errorf("the boards are %v", got)
		}
		is := func(what string, card, chip, chassis bool) {
			t.Helper()
			if a, b, c := fitted("card1"), fitted("chip1"), fitted("chassis"); a != card || b != chip || c != chassis {
				t.Errorf("%s: card %t, its chip %t, the chassis %t", what, a, b, c)
			}
		}
		is("on", true, true, true)
		for _, width := range []int{0, 8} {
			n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Link{Component: "card1", Width: width}})
			is(fmt.Sprintf("the card's link at %d", width), width > 0, true, true)
		}
		absent := func(target string, back bool) {
			t.Helper()
			a := machine.Fault{Target: target, Name: statekey.FaultAbsent, Clear: back}
			if r := n.Machine().Do(machine.Command{From: byOperator(), Act: a}); r.Outcome != machine.Applied {
				t.Fatalf("%s: %+v", target, r)
			}
		}
		absent("chip1", false)
		is("the chip out", true, false, true)
		absent("card1", false)
		if fitted("chip2") {
			t.Error("a chip with a power of its own is fitted on a card that is out")
		}
		absent("card1", true)
		absent("chassis", false)
		is("the chassis out", true, false, false)
		absent("chip1", true)
		n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Feed{Feed: "feed-a"}})
		is("no AC, which is no fault of a part", true, true, false)
	})
	t.Run("a move to a level without the layout leaves the guest's as it was opened", func(t *testing.T) {
		cfg := levelRig(t, "levels", bridged, machines.Write("platforms/levels/pci/host/one.yaml", bridgedPCI))
		cfg.Host = hostCfg(t).Host
		cfg.Host.PCILayout = true
		fs := hostsFaked(t)
		n := modelServed(t, cfg).n
		adminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		adminWant(t, n, 204, "POST", "/admin/v1/machine/remove", `{"component":"switch1"}`)
		if got := fs.opened()[0].cfg.Gone(); len(got) != 5 {
			t.Errorf("gone are %v, want the switch, its ports, the card and the drive", got)
		}
	})
	t.Run("a Check opens none", func(t *testing.T) {
		fs := hostsFaked(t)
		if err := hostCfg(t).Check(t); err != nil {
			t.Fatal(err)
		}
		if len(fs.opened()) != 0 {
			t.Error("a check opened a host")
		}
	})
}

// countedPCI is a PCI layout of the counted machine's computer: a port, and its card behind it.
const countedPCI = `apiVersion: roost/v1
kind: PCILayout
source:
  from: an invented computer
  listings: [{form: functions, sha256: 0000000000000000000000000000000000000000000000000000000000000000}]
functions:
  - {address: "0000:40:01.0", root: "0000:40", bus: "41", id: "aaaa:0001", class: "060400",
     unsaid: [subsystem, revision, numa, link, maxLink]}
  - {address: "0000:41:00.0", parent: "0000:40:01.0", id: "bbbb:0002", class: "030200", part: card1,
     unsaid: [subsystem, revision, numa, link, maxLink]}
`

// partsPCI is a PCI layout with an endpoint for each part, on one root at the device numbers from 1 on.
func partsPCI(parts ...string) string {
	head, _, _ := strings.Cut(countedPCI, "  - {")
	for i, part := range parts {
		head += fmt.Sprintf("  - {address: \"0000:40:%02x.0\", root: \"0000:40\", id: \"bbbb:0002\", class: \"030200\",\n"+
			"     part: %s, unsaid: [subsystem, revision, numa, link, maxLink]}\n", i+1, part)
	}
	return head
}

func directories(hs []*fakeHost) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h.cfg.Directory)
	}
	return out
}

func closeAll(nodes []*Node) {
	for _, n := range nodes {
		n.Close()
	}
}

func TestHostEnds(t *testing.T) {
	t.Run("Serve returning closes the host once, after the machine stopped", func(t *testing.T) {
		fs := hostsFaked(t)
		n, err := hostCfg(t).New(t, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		stop := nodetest.Serving(t, n)
		h := fs.opened()[0]
		h.Orders(t, 1)
		if h.closed.Load() != 0 {
			t.Fatal("the host was closed while the node served")
		}
		stop()
		if got := h.closed.Load(); got != 1 {
			t.Errorf("the host was closed %d times", got)
		}
	})
	t.Run("Close of a node that was never served closes it", func(t *testing.T) {
		fs := hostsFaked(t)
		n, err := hostCfg(t).New(t, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		n.Close()
		if got := fs.opened()[0].closed.Load(); got != 1 {
			t.Errorf("the host was closed %d times", got)
		}
	})
	t.Run("a bind that fails closes it", func(t *testing.T) {
		fs := hostsFaked(t)
		taken, err := net.Listen("tcp", testkit.Loopback())
		if err != nil {
			t.Fatal(err)
		}
		defer taken.Close()
		cfg := hostCfg(t)
		cfg.RedfishAddr, cfg.AdminAddr = taken.Addr().String(), testkit.Loopback()
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrListen) {
			t.Fatalf("the start = %v, want ErrListen", err)
		}
		if got := fs.opened()[0].closed.Load(); got != 1 {
			t.Errorf("the host was closed %d times", got)
		}
	})
}

func TestHostTell(t *testing.T) {
	t.Run("a guest's off is the computer's own word, and turns it off once its power-off has run", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		h := fs.opened()[0]
		if res := h.tell(machine.GuestOff{Computer: theComputer, Start: 1}); res.Outcome != machine.Applied {
			t.Fatalf("the guest's off = %+v", res)
		}
		hostSettled(t, r)
		if got := string(r.Fetch(t, "GET", levelsHost).Body); !strings.Contains(got, `"PowerState":"Off"`) {
			t.Errorf("the computer reads %s, want it off", got)
		}
	})
	t.Run("a word of a start that does not run is refused as stale, and lists nothing", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		res := fs.opened()[0].tell(machine.GuestOff{Computer: theComputer, Start: 9, Lost: true})
		if res.Outcome != machine.Refused {
			t.Errorf("a stale word = %+v, want it refused", res)
		}
		if f := r.n.Validity().Failures; len(f) != 0 {
			t.Errorf("a stale loss is listed: %+v", f)
		}
	})
	t.Run("a host that was lost is listed, with its marker, and the log names it and the cause", func(t *testing.T) {
		for cause, why := range map[string]string{"": "its virtual machine ended though nothing told it to",
			"the cause": "the cause"} {
			fs := hostsFaked(t)
			cfg := hostCfg(t)
			cfg.Log = &guardedBuffer{}
			r := modelServed(t, cfg)
			lost := machine.GuestOff{Computer: theComputer, Start: 1, Lost: true, Cause: cause}
			if res := fs.opened()[0].tell(lost); res.Outcome != machine.Applied {
				t.Fatalf("the lost host = %+v", res)
			}
			f := r.n.Validity().Failures
			if len(f) != 1 || f[0].Kind != operator.KindHost || f[0].Unit != theComputer || f[0].Marker != "host-1" {
				t.Fatalf("the failures are %+v, want the lost host with its marker", f)
			}
			want := "host-1: the host of " + theComputer + " was lost: " + why + "\n"
			if log := cfg.Log.String(); !strings.HasSuffix(log, want) {
				t.Errorf("the log %q does not end with %q", log, want)
			}
		}
	})
	t.Run("a guest that turns itself off is no failure", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		fs.opened()[0].tell(machine.GuestOff{Computer: theComputer, Start: 1})
		if f := r.n.Validity().Failures; len(f) != 0 {
			t.Errorf("the failures are %+v", f)
		}
	})
}

// A host whose process is lost turns its computer off and is listed in the run's validity, and the next power-on boots it
// in a new process.
func TestHostLost(t *testing.T) {
	t.Parallel()
	t.Run("T-HOST-016", func(t *testing.T) {
		cfg, p := hostRunnable(t)
		r := modelServed(t, cfg)
		p.Next()
		host := p.Next()
		power := func(want string) {
			t.Helper()
			m := r.n.Machine()
			for {
				_, more, _ := m.Events(m.View().Seq())
				got, _ := m.View().Value(statekey.Region(theComputer, statekey.PowerRegion))
				if got.Text == want {
					return
				}
				if got.Text != statekey.PowerOn && got.Text != statekey.PowerOff {
					hostSettled(t, r)
					continue
				}
				nodetest.Within(t, more)
			}
		}
		power(statekey.PowerOn)
		host.Die()
		power(statekey.PowerOff)
		// The machine shows the computer off before the node lists the loss; the node does both under its operator's lock.
		r.n.opmu.Lock()
		r.n.opmu.Unlock() //nolint:staticcheck // the lock is taken only to wait for the word that holds it to finish
		f := r.n.Validity().Failures
		if len(f) != 1 || f[0].Kind != operator.KindHost || f[0].Unit != theComputer || f[0].Marker != "host-1" {
			t.Fatalf("the failures are %+v, want the lost host with its marker", f)
		}
		on := machine.Command{From: bmcSource, Act: machine.Power{Computer: theComputer, Op: machine.On}}
		if got := r.n.Machine().Do(on); got.Outcome != machine.Applied {
			t.Fatalf("the power-on = %+v", got)
		}
		power(statekey.PowerOn)
		next := p.Next()
		if next.PID == host.PID || !next.Alive() {
			t.Errorf("the power-on ran process %d, alive %v, after the lost %d", next.PID, next.Alive(), host.PID)
		}
	})
}

func TestHostRefusals(t *testing.T) {
	t.Run("T-HOST-018", func(t *testing.T) {
		t.Run("a snapshot is refused while the computer is on", func(t *testing.T) {
			hostsFaked(t)
			r := modelServed(t, hostCfg(t))
			adminWant(t, r.n, 409, "GET", "/admin/v1/snapshot", "", "host-on")
		})
		t.Run("one scheduled while the computer is on fails as the request does, and its fetch says why", func(t *testing.T) {
			hostsFaked(t)
			r := modelServed(t, hostCfg(t))
			id := scheduled(t, r.n, "0s", "snapshot-take", `{"name":"a"}`)
			if e := slotOf(t, r.n, id); e.State != "failed" || e.Status != 409 || e.Reason != "host-on" {
				t.Errorf("the entry is %+v, want failed with 409 host-on", e)
			}
			adminWant(t, r.n, 409, "GET", "/admin/v1/snapshot/taken?name=a", "", "host-on")
		})
		t.Run("a snapshot is refused in a transition, and taken once the computer is off", func(t *testing.T) {
			hostsFaked(t)
			r := modelServed(t, hostCfg(t))
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			adminWant(t, r.n, 409, "GET", "/admin/v1/snapshot", "", "host-on")
			hostSettled(t, r)
			adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		})
		t.Run("a snapshot is refused for the transition it holds, though that ended before the answer", func(t *testing.T) {
			hostsFaked(t)
			r := modelServed(t, hostCfg(t))
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			var once sync.Once
			faulting(t, func(_ int, unit string) {
				if unit == "machine saved" {
					once.Do(func() { r.clk.Advance(time.Hour) })
				}
			})
			adminWant(t, r.n, 409, "GET", "/admin/v1/snapshot", "", "host-on")
			off := adminOf(t, r.n, "GET", "/admin/v1/snapshot")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", off)
		})
		t.Run("a restore is refused while the computer is on, and for a snapshot that holds it on", func(t *testing.T) {
			hostsFaked(t)
			bare := modelServed(t, levelsRig(t))
			on := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
			adminWant(t, bare.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			hostSettled(t, bare)
			off := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
			r := modelServed(t, hostCfg(t))
			adminWant(t, r.n, 409, "POST", "/admin/v1/restore", off, "host-on")
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			adminWant(t, r.n, 409, "POST", "/admin/v1/restore", off, "host-on")
			hostSettled(t, r)
			adminWant(t, r.n, 409, "POST", "/admin/v1/restore", on, "snapshot-host-on")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", off)
		})
		t.Run("a restore refused for the host never shuts the door on the requests under way", func(t *testing.T) {
			hostsFaked(t)
			bare := modelServed(t, levelsRig(t))
			on := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
			adminWant(t, bare.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			hostSettled(t, bare)
			off := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
			for name, c := range map[string]struct {
				powered bool
				snap    string
			}{"a computer that is on": {true, off}, "a snapshot that holds it on": {false, on}} {
				r := modelServed(t, hostCfg(t))
				if !c.powered {
					adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
					hostSettled(t, r)
				}
				s := stopping(t, "redfish", "drain")
				under := r.readLater(t, levelsHost)
				nodetest.Within(t, s.At["redfish"])
				select {
				case code := <-restoreLater(r.n, c.snap):
					if code != 409 {
						t.Errorf("%s: the restore = %d, want 409", name, code)
					}
				case <-s.At["drain"]:
					t.Errorf("%s: the restore waited for the request under way, which it would cut", name)
				case <-time.After(failsafe):
					t.Fatalf("%s: the restore never answered", name)
				}
				s.LetAll()
				if got := nodetest.Within(t, under); got == "" {
					t.Errorf("%s: the request under way was cut", name)
				}
			}
		})
		t.Run("a computer powered on while a restore waits for the requests under way refuses it", func(t *testing.T) {
			hostsFaked(t)
			bare := modelServed(t, levelsRig(t))
			adminWant(t, bare.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			hostSettled(t, bare)
			off := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
			for name, bundle := range map[string]string{"at the snapshot's bundle": "b1", "at another": "b2"} {
				r := modelServed(t, hostCfg(t))
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
				hostSettled(t, r)
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
				s := stopping(t, "redfish", "drain")
				under := r.readLater(t, levelsHost)
				nodetest.Within(t, s.At["redfish"])
				restored := restoreLater(r.n, off)
				nodetest.Within(t, s.At["drain"])
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
				s.LetAll()
				if code := nodetest.Within(t, restored); code != 409 || r.n.Bundle() != bundle {
					t.Errorf("%s: the restore = %d and leaves the node at %s, want 409 and %s", name, code, r.n.Bundle(), bundle)
				}
				nodetest.Within(t, under)
			}
		})
		t.Run("a node with no VM takes and restores a snapshot of a computer that is on", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			snap := adminOf(t, r.n, "GET", "/admin/v1/snapshot")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		})
	})
}

func TestHostLevel(t *testing.T) {
	t.Run("a word told while the move holds the machine waits, and lands on the new one", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := hostCfg(t)
		r := modelServed(t, cfg)
		h := fs.opened()[0]
		h.Orders(t, 1)
		was := r.n.Machine()
		told := make(chan machine.Result, 1)
		started := make(chan struct{})
		var once sync.Once
		faulting(t, func(_ int, unit string) {
			if unit == "saved" {
				once.Do(func() {
					go func() {
						close(started)
						told <- h.tell(machine.GuestOff{Computer: theComputer, Start: 1})
					}()
					<-started
				})
			}
		})
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if res := <-told; res.Outcome != machine.Applied {
			t.Fatalf("the word = %+v", res)
		}
		if r.n.Machine() == was {
			t.Fatal("the move left the node's machine as it was")
		}
		hostSettled(t, r)
		if got := string(r.Fetch(t, "GET", levelsHost).Body); !strings.Contains(got, `"PowerState":"Off"`) {
			t.Errorf("the new machine reads %s: the word did not reach it", got)
		}
		if got := h.Orders(t, 2); len(got) != 2 || got[0].Op != "start" || got[1].Op != "kill" || got[0].Start != 1 ||
			got[1].Start != 1 {
			t.Errorf("the host was given %+v, want its start and one kill", got)
		}
	})
	t.Run("the backend goes on with the new machine: an act of the operator after the move orders it", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		h := fs.opened()[0]
		h.Orders(t, 1)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
		hostSettled(t, r)
		if got := h.Orders(t, 2); got[1].Op != "kill" || got[1].Start != 1 {
			t.Errorf("the host was given %+v", got)
		}
	})
}

// passing has an hour of r's node time pass the first time its node enters unit.
func passing(t *testing.T, r *replay, unit string) {
	t.Helper()
	var once sync.Once
	faulting(t, func(_ int, u string) {
		if u == unit {
			once.Do(func() { r.clk.Advance(time.Hour) })
		}
	})
}

// unfitLevels is cfg with levels that resolve and that no state of its machine fits: they have a computer more.
func unfitLevels(t *testing.T, cfg rig) rig {
	t.Helper()
	const hw = "platforms/levels/hardware.yaml"
	cfg.Level = levelRig(t, "levels", machines.Replace(hw, "computers:\n", "computers:\n  spare: {}\n"),
		machines.Replace(hw, "statechart:\n", "statechart:\n  spare: {regions: [power]}\n")).Level
	return cfg
}

// A power-off that ends while a move hands the host over is ordered once, by the machine the node goes on with.
func TestHostLevelInTransition(t *testing.T) {
	for _, unit := range []string{"machine saved", "installed"} {
		t.Run("the power-off of a graceful restart, at "+unit+", powers the computer on again", func(t *testing.T) {
			fs := hostsFaked(t)
			r := modelServed(t, hostCfg(t))
			h := fs.opened()[0]
			h.Orders(t, 1)
			asked := machine.Command{From: machine.Source{Kind: machine.Operator},
				Act: machine.Power{Computer: theComputer, Op: machine.Restart}}
			if res := r.n.Machine().Do(asked); res.Outcome != machine.Applied {
				t.Fatalf("the restart = %+v", res)
			}
			h.tell(machine.GuestOff{Computer: theComputer, Start: 1})
			passing(t, r, unit)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			hostSettled(t, r)
			wantHostOrders(t, h, "start 1", "press 1", "kill 1", "start 2")
			if got := string(r.Fetch(t, "GET", levelsHost).Body); !strings.Contains(got, `"PowerState":"On"`) {
				t.Errorf("the computer reads %s, want it on", got)
			}
		})
	}
	// Each ends once the machine that the node stays with has gone on, with no more time than passed in the move.
	for name, fail := range map[string]func(t *testing.T, r *replay){
		"an operator's, its level unfit": func(t *testing.T, r *replay) {
			passing(t, r, "machine saved")
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`, "bundle-snapshot")
		},
		"the node's own, its level unfit": func(t *testing.T, r *replay) {
			passing(t, r, "machine saved")
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
				`{"component":"bmc","firmware":"image","slot":"active","version":"IMG-ALPHA-STD-L2.bin"}`)
		},
		"one that panics once the state is installed": func(t *testing.T, r *replay) {
			var once sync.Once
			faulting(t, func(_ int, u string) {
				if u == "left" {
					t.Error("the node moved")
				}
				if u == "installed" {
					once.Do(func() {
						r.clk.Advance(time.Hour)
						panic("a bug in the move")
					})
				}
			})
			nodetest.Within(t, levelLater(r.n, "b2"))
		},
	} {
		t.Run("the power-off ends on the old machine where the move fails: "+name, func(t *testing.T) {
			fs := hostsFaked(t)
			cfg := hostCfg(t)
			if strings.Contains(name, "unfit") {
				cfg = unfitLevels(t, cfg)
			}
			r := modelServed(t, cfg)
			h, was := fs.opened()[0], r.n.Machine()
			h.Orders(t, 1)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
			fail(t, r)
			wantHostOrders(t, h, "start 1", "kill 1")
			if r.n.Machine() != was {
				t.Error("the move that failed gave the node another machine")
			}
		})
	}
}

// wantHostOrders requires the orders h was given, once it has as many as want, to be those, each as its op and its start.
func wantHostOrders(t *testing.T, h *fakeHost, want ...string) {
	t.Helper()
	var got []string
	for _, o := range h.Orders(t, len(want)) {
		got = append(got, fmt.Sprintf("%s %d", o.Op, o.Start))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the host was given %q, want %q", got, want)
	}
}

// A move between levels, an order, a guest's word and an operator's act at the same time never wait on one another for
// good, and no word or order goes to the machine the move left.
func TestHostLevelRace(t *testing.T) {
	fs := hostsFaked(t)
	r := modelServed(t, hostCfg(t))
	h := fs.opened()[0]
	h.Orders(t, 1)
	var bad atomic.Pointer[string]
	flag := func(s string) { bad.CompareAndSwap(nil, &s) }
	var start atomic.Uint64
	start.Store(1)
	var mu sync.Mutex
	gone := map[uint64]bool{} // the starts whose guest the machine took as turned off
	for i := range 24 {
		bundle := []string{"b2", "b1"}[i%2]
		var wg sync.WaitGroup
		wg.Go(func() { nodetest.AdminSend(t, r.n, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`) })
		wg.Go(func() { nodetest.AdminSend(t, r.n, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`) })
		for _, off := range []bool{false, true} {
			wg.Go(func() {
				n := start.Load()
				var a machine.Act = machine.GuestReset{Computer: theComputer, Start: n}
				if off {
					a = machine.GuestOff{Computer: theComputer, Start: n}
				}
				res := h.tell(a)
				if res.Outcome != machine.Applied && res.Outcome != machine.Refused {
					flag("a word went to a machine that could not take it: " + string(res.Outcome))
				}
				if off && res.Outcome == machine.Applied {
					mu.Lock()
					gone[n] = true
					mu.Unlock()
				}
			})
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(failsafe):
			t.Fatalf("round %d: the move, the order, the word and the act wait on one another", i)
		}
		if got := h.Orders(t, 0); len(got) > 0 {
			for _, o := range got {
				if o.Op == "start" {
					start.Store(o.Start)
				}
			}
		}
	}
	if s := bad.Load(); s != nil {
		t.Fatal(*s)
	}
	hostSettled(t, r)
	on := strings.Contains(string(r.Fetch(t, "GET", levelsHost).Body), `"PowerState":"On"`)
	power := func(op machine.PowerOp) {
		r.n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
			Act: machine.Power{Computer: theComputer, Op: op}})
	}
	if !on {
		power(machine.On)
		hostSettled(t, r)
	}
	power(machine.NMI) // the last order there is, so that every one before it has come once it has
	orders := h.Orders(t, 1)
	for orders[len(orders)-1].Op != "nmi" {
		orders = h.Orders(t, len(orders)+1)
	}
	orders = orders[:len(orders)-1]
	if !on {
		orders = orders[:len(orders)-1]
	}
	var running bool
	var last uint64
	for _, o := range orders {
		switch o.Op {
		case "start":
			if o.Start != last+1 {
				t.Errorf("start %d after start %d", o.Start, last)
			}
			last, running = o.Start, true
		case "kill":
			if o.Start > last {
				t.Errorf("a kill of start %d, which never was", o.Start)
			}
			running = running && o.Start < last
		}
	}
	running = running && !gone[last]
	if on != running {
		t.Errorf("the computer reads on = %v, and the backend's last start runs = %v, after %+v", on, running, orders)
	}
}

func TestHostReasons(t *testing.T) {
	t.Run("T-HOST-034", func(t *testing.T) {
		hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		adminWant(t, r.n, 409, "POST", "/admin/v1/machine/console-write", `{"computer":"host","text":"x"}`, "guest-console")
	})
	t.Run("a schedule entry that was refused lists its reason, and the log says it", func(t *testing.T) {
		hostsFaked(t)
		cfg := hostCfg(t)
		r := modelServed(t, cfg)
		var atLine string
		log := &guardedBuffer{}
		r.n.cfg.Log = writerFunc(func(p []byte) (int, error) {
			if strings.Contains(string(p), "schedule entry") {
				atLine = r.n.sched.List().Entries[0].State
			}
			return log.Write(p)
		})
		id := scheduled(t, r.n, "0s", "machine-console-write", `{"computer":"host","text":"x"}`)
		if e := slotOf(t, r.n, id); e.State != nodeapi.Failed || e.Status != 409 || e.Reason != "guest-console" {
			t.Errorf("the entry is %+v, want failed with 409 and guest-console", e)
		}
		if got := log.String(); !strings.Contains(got, "answered 409 guest-console") {
			t.Errorf("the log %q does not say the reason", got)
		}
		if atLine != nodeapi.Pending {
			t.Errorf("the entry was %q when its line was written, want pending: a reader of its failure finds the line", atLine)
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
