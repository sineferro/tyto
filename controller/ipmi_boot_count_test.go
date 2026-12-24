// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// What becomes of the valid bit that a countdown is to clear, in each case that the countdown meets.
func TestBootCountdown(t *testing.T) {
	for _, c := range []struct {
		name  string
		store controller.BootStore
		meets func(b *booter)
		want  string // what Redfish shows 60 s after the flags were set
	}{
		{"nothing", oneStore, func(*booter) {}, "Disabled Pxe UEFI"},
		{"flags set again", oneStore, func(b *booter) { b.sets(diskOnce) }, "Once Hdd UEFI"},
		{"parameter 3", oneStore, func(b *booter) { b.clears(ipmitable.KeepsUncontrolled) }, "Once Pxe UEFI"},
		{"the other bits of parameter 3", oneStore, func(b *booter) { b.clears(0x17) }, "Disabled Pxe UEFI"},
		{"a crossing of parameter 3, from whose end it counts again", oneStore, func(b *booter) {
			b.clears(ipmitable.KeepsUncontrolled)
			b.after(time.Second)
			b.clears(0)
		}, "Once Pxe UEFI"},
		{"a write of the override over Redfish", oneStore, func(b *booter) { b.overrides("Once", "Pxe", "UEFI") },
			"Once Pxe UEFI"},
		{"a write of the boot order over Redfish", oneStore, func(b *booter) {
			b.patches(`"BootOrder":["Boot000B","Boot000A"]`)
		}, "Disabled Pxe UEFI"},
		{"a write over Redfish of a store of its own", ipmiTaken, func(b *booter) { b.overrides("Once", "Hdd", "UEFI") },
			"Once Hdd UEFI"},
		{"a reset over IPMI, whose boot is not over yet", oneStore, func(b *booter) { b.controls(chassisReset) },
			"Once Pxe UEFI"},
		{"a reset over Redfish, whose boot is not over yet", oneStore, func(b *booter) { b.resetAs("ForceRestart") },
			"Once Pxe UEFI"},
		{"a power down over IPMI, from which it counts again", oneStore, func(b *booter) { b.controls(ipmitable.PowerDown) },
			"Once Pxe UEFI"},
		{"a power down over Redfish", oneStore, func(b *booter) { b.resetAs("ForceOff") }, "Disabled Pxe UEFI"},
		{"a reset of the controller once a boot has begun, and a power down", oneStore, func(b *booter) {
			b.controls(chassisReset)
			b.c.Reset()
			b.resetAs("ForceOff")
			b.after(20 * time.Second)
		}, "Once Pxe UEFI"},
		{"a loss of AC once a boot has begun", oneStore, func(b *booter) { b.resetAs("ForceRestart"); b.losesAC() },
			"Disabled Pxe UEFI"},
		{"a loss of AC after a write over Redfish", oneStore, func(b *booter) {
			b.overrides("Once", "Pxe", "UEFI")
			b.losesAC()
		}, "Once Pxe UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: c.store})
			b.sets(pxeOnce)
			b.after(20 * time.Second)
			c.meets(b)
			b.after(39 * time.Second)
			b.after(time.Second)
			b.wantOverride("after 60 s", c.want)
			if c.store.Split {
				b.wantFlags("after 60 s", notValid(pxeOnce))
			}
		})
	}
}

// What ends flags at once: a reset of the controller and a loss of its AC, unless they never expire. Those that parameter 3
// keeps are IPMI's still, so that they end so too, and its clearing has them expire.
func TestBootFlagsEnd(t *testing.T) {
	keeps := func(b *booter) { b.clears(ipmitable.KeepsUncontrolled); b.after(2 * time.Minute) }
	clears := func(b *booter) { b.clears(0) }
	resets, losesAC := func(b *booter) { b.c.Reset() }, (*booter).losesAC
	for _, c := range []struct {
		name  string
		store controller.BootStore
		then  []func(b *booter)
		want  string
	}{
		{"a reset of the controller", oneStore, []func(*booter){resets}, "Disabled Pxe UEFI"},
		{"a loss of AC, which returns", oneStore, []func(*booter){losesAC}, "Disabled Pxe UEFI"},
		{"a reset of the controller, of flags that never expire", lastingOne, []func(*booter){resets}, "Once Pxe UEFI"},
		{"a loss of AC, of flags that never expire", lastingOne, []func(*booter){losesAC}, "Once Pxe UEFI"},
		{"time, of flags that never expire, whatever parameter 3 says", lastingOne, []func(*booter){func(b *booter) {
			b.clears(0x17)
			b.after(10 * time.Minute)
		}}, "Once Pxe UEFI"},
		{"nothing, of flags that parameter 3 keeps", oneStore, []func(*booter){keeps}, "Once Pxe UEFI"},
		{"nothing, of flags set again once parameter 3 keeps them", oneStore, []func(*booter){keeps, func(b *booter) {
			b.sets(diskOnce)
			b.after(2 * time.Minute)
		}}, "Once Hdd UEFI"},
		{"a reset of the controller, of flags that parameter 3 keeps", oneStore, []func(*booter){keeps, resets},
			"Disabled Pxe UEFI"},
		{"a loss of AC, of flags that parameter 3 keeps", oneStore, []func(*booter){keeps, losesAC}, "Disabled Pxe UEFI"},
		{"a Chassis Control, of flags that parameter 3 keeps", oneStore, []func(*booter){keeps, func(b *booter) {
			b.controls(ipmitable.PowerDown)
			b.after(2 * time.Minute)
		}}, "Once Pxe UEFI"},
		{"59 s from the clearing of parameter 3", oneStore, []func(*booter){keeps, clears, func(b *booter) {
			b.after(bootExpiry - time.Second)
		}}, "Once Pxe UEFI"},
		{"60 s from the clearing of parameter 3", oneStore, []func(*booter){keeps, clears, func(b *booter) {
			b.after(bootExpiry)
		}}, "Disabled Pxe UEFI"},
		{"the clearing of parameter 3 over flags of Redfish's", oneStore, []func(*booter){keeps, func(b *booter) {
			b.overrides("Once", "Hdd", "UEFI")
		}, clears, func(b *booter) { b.after(2 * time.Minute) }}, "Once Hdd UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: c.store})
			b.sets(pxeOnce)
			for _, then := range c.then {
				then(b)
			}
			b.wantOverride("after it", c.want)
		})
	}
}

// Flags set over and over have one countdown between them.
func TestBootCountsOnce(t *testing.T) {
	b := bootOf(t, bootWorld{})
	b.sets(pxeOnce)
	one := b.clk.Waiters()
	b.sets(pxeOnce)
	b.controls(ipmitable.PowerDown)
	if got := b.clk.Waiters(); got > one {
		t.Errorf("%d timers wait once the flags were set again, want the %d of the first", got, one)
	}
}

// A Chassis Control that starts no boot has the countdown begin again, which then ends. One set while the system is off waits
// for the boot of a power up, however long that takes.
func TestBootCountsAgain(t *testing.T) {
	b := bootOf(t, bootWorld{})
	b.sets(pxeOnce)
	b.after(30 * time.Second)
	b.controls(ipmitable.PowerDown)
	b.after(bootExpiry - time.Second)
	b.wantFlags("59 s after the power down", pxeOnce)
	b.after(time.Second)
	b.wantFlags("60 s after it", notValid(pxeOnce))

	b.sets(diskOnce)
	b.controls(chassisUp)
	b.after(bootPost - 5*time.Second)
	b.wantFlags("before its boot", diskOnce)
	b.after(time.Minute)
	b.wantTaken("Hdd")
}

// The controller's own end of the flags is no write that an armed desync counts or loses.
func TestBootExpiresInStep(t *testing.T) {
	b := bootOf(t, bootWorld{desync: outOfStep("dropped", "")})
	b.sets(pxeOnce)
	b.arms()
	b.after(bootExpiry)
	b.wantFlags("expired", notValid(pxeOnce))
	b.wantOverride("expired", "Disabled Pxe UEFI")
	b.overrides("Once", "Hdd", "UEFI")
	b.wantOverride("a write that the desync loses", "Disabled Pxe UEFI")
	b.overrides("Once", "Hdd", "UEFI")
	b.wantOverride("the next", "Once Hdd UEFI")
}
