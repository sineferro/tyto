// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// The boot override goes with the controller that a client set it on, on either surface and with AC on or off, and the next boot
// of the computer takes none.
func TestRenewedBootOverride(t *testing.T) {
	renews := func(b *booter) { release := b.c.Hold(); b.c.Renew(); release(controller.ByAC) }
	for name, set := range map[string]func(*booter){
		"set over Redfish": func(b *booter) { b.overrides("Continuous", "Pxe", "UEFI") },
		"set over IPMI":    func(b *booter) { b.sets(pxeOnce) },
		"without AC": func(b *booter) {
			b.overrides("Continuous", "Pxe", "UEFI")
			b.powers(true, machine.Feed{Feed: "feed"})
			renews(b)
			b.powers(false, machine.Feed{Feed: "feed", On: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: lastingOne})
			set(b)
			v, _ := b.m.View().Value(statekey.Region("host", statekey.BootEnabled))
			if name != "without AC" && v.Text == "Disabled" {
				t.Fatal("no override was set")
			}
			renews(b)
			b.wantOverride("on another controller", "Disabled None UEFI")
			b.wantFlags("on another controller", noFlags)
			b.restarts()
			b.wantTaken("")
		})
	}
}
