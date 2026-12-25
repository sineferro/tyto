// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// A guest that goes on through a level move, and then turns itself off, is seen to by the node's new machine: a recorded run
// of it plays through the node's own VM, the move and the controller update made as they were.
func TestHostReplay(t *testing.T) {
	t.Run("T-HOST-019", func(t *testing.T) {
		cfg, p := hostRunnable(t)
		recording, err := filepath.Abs(filepath.Join("..", "machine", "vm", "testdata", "level.rec"))
		if err != nil {
			t.Fatal(err)
		}
		p.Configure(p.Path, qemutest.Conf{Recording: recording})
		var mu sync.Mutex
		var said strings.Builder
		more := make(chan struct{}, 1)
		TapHosts(func(int) *vm.Tap {
			return &vm.Tap{Out: &strings.Builder{}, Console: func(b []byte) {
				mu.Lock()
				said.Write(b)
				mu.Unlock()
				select {
				case more <- struct{}{}:
				default:
				}
			}}
		})
		t.Cleanup(func() { TapHosts(nil) })
		until := func(what string) {
			t.Helper()
			for {
				mu.Lock()
				got := strings.Contains(said.String(), what)
				mu.Unlock()
				if got {
					return
				}
				nodetest.Within(t, more)
			}
		}
		r := modelServed(t, cfg)
		n := r.n
		p.Next()
		host := p.Next()
		until("ready")
		was := n.Machine()
		adminWant(t, n, 204, "POST", "/admin/v1/machine/firmware",
			`{"component":"bmc","firmware":"image","slot":"active","version":"IMG-ALPHA-STD-L2.bin"}`)
		if n.Machine() == was || n.Bundle() != "b2" {
			t.Fatalf("the update left the node at %s with its machine", n.Bundle())
		}
		testkit.Must(t, n.Host().Type("nmi\n"))
		until("nmi 0")
		testkit.Must(t, n.Host().Type("poweroff\n"))
		until("poweroff")
		m := n.Machine()
		for {
			_, more, _ := m.Events(m.View().Seq())
			got, _ := m.View().Value(statekey.Region(theComputer, statekey.PowerRegion))
			if got.Text == "off" {
				break
			}
			if got.Text != "on" {
				hostSettled(t, r)
				continue
			}
			nodetest.Within(t, more)
		}
		if got := string(r.Fetch(t, "GET", levelsHost).Body); !strings.Contains(got, `"PowerState":"Off"`) {
			t.Errorf("the new machine reads %s after the guest turned itself off", got)
		}
		if host.Mismatch() != "" {
			t.Errorf("the VM sent what was not recorded: %s", host.Mismatch())
		}
	})
}

// An NMI reaches the guest that runs, which counts one, and its computer's power stays as it was: a recorded run of a guest
// sent one plays through the node's own VM, driven by the machine.
func TestHostNMIReplay(t *testing.T) {
	t.Run("T-HOST-015", func(t *testing.T) {
		cfg, p := hostRunnable(t)
		recording, err := filepath.Abs(filepath.Join("..", "machine", "vm", "testdata", "nmi.rec"))
		testkit.Must(t, err)
		p.Configure(p.Path, qemutest.Conf{Recording: recording})
		var mu sync.Mutex
		var said strings.Builder
		more := make(chan struct{}, 1)
		given := &commandsGiven{seen: map[string]int{}, more: make(chan struct{})}
		TapHosts(func(int) *vm.Tap {
			return &vm.Tap{Out: given, Console: func(b []byte) {
				mu.Lock()
				said.Write(b)
				mu.Unlock()
				select {
				case more <- struct{}{}:
				default:
				}
			}}
		})
		t.Cleanup(func() { TapHosts(nil) })
		until := func(what string) {
			t.Helper()
			for {
				mu.Lock()
				got := strings.Contains(said.String(), what)
				mu.Unlock()
				if got {
					return
				}
				nodetest.Within(t, more)
			}
		}
		r := modelServed(t, cfg)
		n := r.n
		p.Next()
		host := p.Next()
		until("ready")
		testkit.Must(t, n.Host().Type("nmi\n"))
		until("nmi 0")
		power := func() string {
			got, _ := n.Machine().View().Value(statekey.Region(theComputer, statekey.PowerRegion))
			return got.Text
		}
		if got := power(); got != statekey.PowerOn {
			t.Fatalf("the computer is %q before the NMI", got)
		}
		nmi := machine.Command{From: bmcSource, Act: machine.Power{Computer: theComputer, Op: machine.NMI}}
		if got := n.Machine().Do(nmi); got.Outcome != machine.Applied {
			t.Fatalf("the NMI = %+v", got)
		}
		given.reached(t, "inject-nmi", 1)
		testkit.Must(t, n.Host().Type("nmi\n"))
		until("nmi 1")
		if got := power(); got != statekey.PowerOn || !host.Alive() {
			t.Errorf("after the NMI the computer is %q, its process alive %v", got, host.Alive())
		}
		if host.Mismatch() != "" {
			t.Errorf("the VM sent what was not recorded: %s", host.Mismatch())
		}
	})
}
