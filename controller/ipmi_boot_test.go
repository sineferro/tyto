// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// Split stores are of the one system that IPMI has the boot flags of: any other's override is the machine's.
func TestBootStoreOfOneSystem(t *testing.T) {
	s := &Sim{ipmi: IPMI{
		chassis: chassis{Chassis: Chassis{Boot: BootStore{Split: true, Redfish: true}}}, boot: bootOptions{system: "/a"}}}
	for path, want := range map[string]bool{"/a": true, "/b": false} {
		if got := s.asideOf(path, true); got != want {
			t.Errorf("the store of IPMI at %s is held aside: %v, want %v", path, got, want)
		}
	}
}

// A BIOS takes what boot flags ask as a request of the machine: none unless they are valid and name a device.
func TestBootAsked(t *testing.T) {
	for name, c := range map[string]struct {
		flags ipmitable.BootFlags
		want  machine.Boot
	}{
		"not valid":           {ipmitable.BootFlags{Device: 1, Persistent: true}, machine.Boot{Computer: "c"}},
		"a device of no word": {ipmitable.BootFlags{Valid: true, Device: 7}, machine.Boot{Computer: "c"}},
		"once, legacy": {ipmitable.BootFlags{Valid: true, Device: 1},
			machine.Boot{Computer: "c", Target: "Pxe", Mode: "Legacy"}},
		"persistent, EFI": {ipmitable.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 2},
			machine.Boot{Computer: "c", Target: "Hdd", Mode: "UEFI", Continuous: true}},
		"no device": {ipmitable.BootFlags{Valid: true}, machine.Boot{Computer: "c", Target: "None", Mode: "Legacy"}},
		"setup": {ipmitable.BootFlags{Valid: true, Device: 6},
			machine.Boot{Computer: "c", Target: "BiosSetup", Mode: "Legacy"}},
	} {
		if got := BootAsked("c", c.flags); got.Target != c.want.Target || got.Mode != c.want.Mode ||
			got.Continuous != c.want.Continuous || got.Computer != "c" {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// The countdown of IPMI's boot flags ends at the time it tells of, whatever the clock is advanced by while its timer is armed.
func TestBootCountArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{time.Minute, 20 * time.Second} {
		clk := ran{clocktest.NewStepping(time.Unix(0, 0)), make(chan struct{}, 1)}
		s := &Sim{clk: clk, ipmi: IPMI{boot: bootOptions{count: &BootCount{}}}}
		s.crashed.Store(true) // so that the countdown's end only has to be seen
		clk.Next(during)
		s.wmu.Lock()
		s.countFor(time.Minute)
		s.wmu.Unlock()
		clk.woke(t, time.Minute, during)
	}
}
