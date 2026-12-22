// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
)

// Split stores are of the one system that IPMI has the boot flags of: any other's override is the machine's.
func TestBootStoreOfOneSystem(t *testing.T) {
	s := &Sim{chassis: chassis{Chassis: Chassis{Boot: BootStore{Split: true, Redfish: true}}}, options: bootOptions{system: "/a"}}
	for path, want := range map[string]bool{"/a": true, "/b": false} {
		if got := s.asideOf(path, true); got != want {
			t.Errorf("the store of IPMI at %s is held aside: %v, want %v", path, got, want)
		}
	}
}

// A BIOS takes what boot flags ask as a request of the machine: none unless they are valid and name a device.
func TestBootAsked(t *testing.T) {
	for name, c := range map[string]struct {
		flags ipmi.BootFlags
		want  machine.Boot
	}{
		"not valid":           {ipmi.BootFlags{Device: 1, Persistent: true}, machine.Boot{Computer: "c"}},
		"a device of no word": {ipmi.BootFlags{Valid: true, Device: 7}, machine.Boot{Computer: "c"}},
		"once, legacy": {ipmi.BootFlags{Valid: true, Device: 1},
			machine.Boot{Computer: "c", Target: "Pxe", Mode: "Legacy"}},
		"persistent, EFI": {ipmi.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 2},
			machine.Boot{Computer: "c", Target: "Hdd", Mode: "UEFI", Continuous: true}},
		"no device": {ipmi.BootFlags{Valid: true}, machine.Boot{Computer: "c", Target: "None", Mode: "Legacy"}},
		"setup":     {ipmi.BootFlags{Valid: true, Device: 6}, machine.Boot{Computer: "c", Target: "BiosSetup", Mode: "Legacy"}},
	} {
		if got := BootAsked("c", c.flags); got.Target != c.want.Target || got.Mode != c.want.Mode ||
			got.Continuous != c.want.Continuous || got.Computer != "c" {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
