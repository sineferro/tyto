// SPDX-License-Identifier: BSD-3-Clause

package controller

import "testing"

// Split stores are of the one system that IPMI has the boot flags of: any other's override is the machine's.
func TestBootStoreOfOneSystem(t *testing.T) {
	s := &Sim{chassis: chassis{Chassis: Chassis{Boot: BootStore{Split: true, Redfish: true}}}, options: bootOptions{system: "/a"}}
	for path, want := range map[string]bool{"/a": true, "/b": false} {
		if got := s.asideOf(path, true); got != want {
			t.Errorf("the store of IPMI at %s is held aside: %v, want %v", path, got, want)
		}
	}
}
