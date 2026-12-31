// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Each selector and mode is the word that Redfish has for it, where the set and the capture take it.
func TestBootWords(t *testing.T) {
	flagsOf := func(device uint8) ipmitable.BootFlags { return ipmitable.BootFlags{Valid: true, Device: device} }
	t.Run("a device without a word leaves the target as it was", func(t *testing.T) {
		b := bootOf(t, bootWorld{allowed: `["None","Pxe","Hdd","Diags","Cd","BiosSetup","Floppy","UefiBootNext"]`})
		stands := uint8(0)
		words := map[uint8]string{0: "None", 1: "Pxe", 2: "Hdd", 4: "Diags", 5: "Cd", 6: "BiosSetup", 15: "Floppy"}
		for device := range uint8(16) {
			what := fmt.Sprintf("device %d", device)
			if words[device] != "" {
				stands = device
			}
			b.sets(flagsOf(device))
			b.wantFlags(what, flagsOf(stands))
			b.wantOverride(what, "Once "+words[stands]+" Legacy")
		}
	})
	for _, c := range []struct {
		name    string
		world   bootWorld
		sets    ipmitable.BootFlags
		want    ipmitable.BootFlags
		redfish string // over a Pxe once in UEFI mode, written over Redfish
	}{
		{"flags that are not valid, of a device that the override has no word for", bootWorld{},
			ipmitable.BootFlags{Persistent: true, Device: 11}, ipmitable.BootFlags{Device: 1}, "Disabled Pxe Legacy"},
		{"flags that persist, of another", bootWorld{}, ipmitable.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 3},
			ipmitable.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 1}, "Continuous Pxe UEFI"},
		{"flags that are not valid", bootWorld{}, asking(ipmitable.BootFlags{Device: 2}, true, 2),
			asking(ipmitable.BootFlags{Device: 2}, true, 2), "Disabled Hdd Legacy"},
		{"flags that are not valid, of a target that the capture does not list", bootWorld{}, ipmitable.BootFlags{Device: 5},
			ipmitable.BootFlags{EFI: true, Device: 1}, "Disabled Pxe UEFI"},
		{"the other word of a selector", bootWorld{allowed: `["Pxe","Usb"]`},
			ipmitable.BootFlags{Valid: true, EFI: true, Device: 15}, ipmitable.BootFlags{Valid: true, EFI: true, Device: 15},
			"Once Usb UEFI"},
		{"legacy, where the override takes UEFI alone", bootWorld{caps: platform.BootOverride{Modes: []string{"UEFI"}}},
			flagsOf(2), diskOnce, "Once Hdd UEFI"},
		{"UEFI, where the override takes UEFI alone", bootWorld{caps: platform.BootOverride{Modes: []string{"UEFI"}}},
			diskOnce, diskOnce, "Once Hdd UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, c.world)
			b.overrides("Once", "Pxe", "UEFI")
			b.sets(c.sets)
			b.wantFlags("set", c.want)
			b.wantOverride("set", c.redfish)
		})
	}
	for name, asked := range map[string]ipmitable.BootFlags{"legacy": flagsOf(1), "UEFI": pxeOnce} {
		t.Run(name+", where the override takes Legacy alone", func(t *testing.T) {
			b := bootOf(t, bootWorld{caps: platform.BootOverride{Modes: []string{"Legacy"}}})
			b.sets(asked)
			b.wantFlags("set", flagsOf(1))
			b.wantOverride("set", "Once Pxe Legacy")
		})
	}
	t.Run("a target that Redfish alone can say is no device", func(t *testing.T) {
		b := bootOf(t, bootWorld{})
		b.overrides("Once", "UefiBootNext", "UEFI")
		b.wantFlags("set over Redfish", ipmitable.BootFlags{Valid: true, EFI: true})
	})
	t.Run("a target that the capture does not list is refused", func(t *testing.T) {
		b := bootOf(t, bootWorld{allowed: `["None","Usb"]`})
		b.changes(ipmitable.BootChange{Parameter: ipmi.BootFlagsOption, Value: &ipmitable.BootOptions{Flags: pxeOnce}},
			ipmitable.ErrField)
		b.wantOverride("refused", "Disabled None UEFI")
	})
}

// The parameters that the controller alone holds: a begun set is begun once, and an acknowledgement is of the bits asked.
func TestBootParameters(t *testing.T) {
	b := bootOf(t, bootWorld{})
	begins := ipmitable.BootChange{Parameter: ipmi.BootProgress, Value: &ipmitable.BootOptions{InProgress: true}}
	acknowledges := func(mask, bits uint8) {
		t.Helper()
		b.changes(ipmitable.BootChange{Parameter: ipmi.BootAcknowledge, Mask: mask,
			Value: &ipmitable.BootOptions{Acknowledged: bits}}, nil)
	}
	const all = 1<<ipmi.BootProgress | 1<<ipmi.BootClearing | 1<<ipmi.BootAcknowledge | 1<<ipmi.BootFlagsOption
	wants := func(what string, want ipmitable.BootOptions) {
		t.Helper()
		want.Served, want.Flags = all, noFlags
		if got := b.table().BootOptions(); got != want {
			t.Errorf("%s: the options are %+v, want %+v", what, got, want)
		}
	}
	wants("as captured", ipmitable.BootOptions{})
	b.changes(begins, nil)
	b.changes(begins, ipmitable.ErrInProgress)
	acknowledges(1, 1)
	acknowledges(0x12, 0x13)
	b.clears(0x15)
	wants("set", ipmitable.BootOptions{InProgress: true, Acknowledged: 0x13, Clearing: 0x15})
	b.changes(ipmitable.BootChange{Parameter: ipmi.BootAcknowledge, Invalid: true}, nil)
	wants("marked", ipmitable.BootOptions{InProgress: true, Acknowledged: 0x13, Clearing: 0x15,
		Invalid: 1 << ipmi.BootAcknowledge})
	b.changes(ipmitable.BootChange{Parameter: ipmi.BootAcknowledge}, nil)
	b.option(ipmi.BootProgress, ipmitable.BootOptions{})
	wants("the mark taken away, and the set ended", ipmitable.BootOptions{Acknowledged: 0x13, Clearing: 0x15})
}

// What a reset of the controller, of the system and a restore leave of the parameters that the controller alone holds.
func TestBootParametersLost(t *testing.T) {
	for _, c := range []struct {
		name  string
		ends  func(b *booter)
		keeps bool // the parameters that a system reset does not touch
		begun bool
	}{
		{"a reset of the system", func(b *booter) { b.controls(chassisReset) }, true, false},
		{"a reset of the controller", func(b *booter) { b.c.Reset() }, false, false},
		{"a restore", func(b *booter) {
			saved := b.saves()
			b.c.Reset()
			b.restores(saved)
		}, true, true},
		{"a restore from before them", func(b *booter) { b.restores(bootOf(b.t, b.world).saves()) }, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: lastingOne})
			b.clears(0x15)
			b.option(ipmi.BootAcknowledge, ipmitable.BootOptions{Acknowledged: 0x12})
			b.option(ipmi.BootProgress, ipmitable.BootOptions{InProgress: true})
			b.changes(ipmitable.BootChange{Parameter: ipmi.BootAcknowledge, Invalid: true}, nil)
			c.ends(b)
			got := b.table().BootOptions()
			want := ipmitable.BootOptions{Served: got.Served, Flags: noFlags, InProgress: c.begun}
			if c.keeps {
				want.Clearing, want.Acknowledged, want.Invalid = 0x15, 0x12, 1<<ipmi.BootAcknowledge
			}
			if got != want {
				t.Errorf("the options are %+v, want %+v", got, want)
			}
		})
	}
}

// Of what else the flags ask for, a CMOS clear and a verbosity read back as written while the flags stand, and go with them.
func TestBootMore(t *testing.T) {
	asked := asking(pxeOnce, true, 2)
	for _, c := range []struct {
		name  string
		store controller.BootStore
		ends  func(b *booter)
		want  ipmitable.BootFlags
	}{
		{"nothing", oneStore, func(*booter) {}, asked},
		{"the expiry", oneStore, func(b *booter) { b.after(bootExpiry) }, notValid(pxeOnce)},
		{"flags that are not valid, which do not expire", oneStore, func(b *booter) {
			b.sets(notValid(asked))
			b.after(bootExpiry)
		}, notValid(asked)},
		{"the expiry of flags whose words, not valid, asked for more before", oneStore, func(b *booter) {
			b.sets(notValid(asked))
			b.sets(pxeOnce)
			b.after(bootExpiry)
		}, notValid(pxeOnce)},
		{"a write over Redfish", oneStore, func(b *booter) { b.overrides("Once", "Pxe", "UEFI") }, pxeOnce},
		{"a write over Redfish of a store of its own", ipmiTaken, func(b *booter) { b.overrides("Once", "Pxe", "UEFI") }, asked},
		{"a boot under way", oneStore, func(b *booter) { b.controls(chassisReset); b.after(bootPost - 1) }, asked},
		{"the boot that takes them", oneStore, func(b *booter) { b.controls(chassisReset); b.after(bootPost) }, noFlags},
		{"flags that ask for nothing else", oneStore, func(b *booter) { b.sets(pxeOnce) }, pxeOnce},
		{"another parameter", oneStore, func(b *booter) { b.option(ipmi.BootProgress, ipmitable.BootOptions{InProgress: true}) },
			asked},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: c.store})
			b.sets(asked)
			c.ends(b)
			b.wantFlags("after it", c.want)
		})
	}
}

// What else a Set of the flags asks for is as the flags are: while a desync loses or puts off their write it is of those that
// stand, unless the controller reports what was asked, and a write that lands late brings its own. A reset of the controller
// takes the verbosity.
func TestBootMoreDesynced(t *testing.T) {
	was, asked := asking(pxeOnce, false, 1), asking(diskOnce, true, 2)
	for _, c := range []struct {
		name        string
		rule        platform.DesyncEffect
		redfish     bool // the write is Redfish's
		then, after ipmitable.BootFlags
	}{
		{"dropped", outOfStep("dropped", ""), false, was, pxeOnce},
		{"dropped, reported as asked", outOfStep("dropped", "asked"), false, asked, asking(diskOnce, true, 0)},
		{"deferred", outOfStep("deferred", ""), false, was, asking(diskOnce, true, 0)},
		{"a write over Redfish, dropped", outOfStep("dropped", ""), true, was, pxeOnce},
		{"a write over Redfish, deferred", outOfStep("deferred", ""), true, was, diskOnce},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{store: lastingOne, desync: c.rule})
			b.sets(was)
			b.arms()
			if c.redfish {
				b.overrides("Once", "Hdd", "UEFI")
			} else {
				b.sets(asked)
			}
			b.wantFlags("at once", c.then)
			b.c.Reset()
			b.wantFlags("after a reset of the controller", c.after)
		})
	}
}

// In lockdown the boot options are read and not written, as Redfish's are.
func TestBootLockdown(t *testing.T) {
	b := bootOf(t, bootWorld{})
	b.c.Lockdown(true)
	b.changes(ipmitable.BootChange{Parameter: ipmi.BootFlagsOption, Value: &ipmitable.BootOptions{Flags: pxeOnce}},
		ipmitable.ErrState)
	b.changes(ipmitable.BootChange{Parameter: ipmi.BootClearing, Value: &ipmitable.BootOptions{Clearing: 8}}, ipmitable.ErrState)
	if got := b.table().BootOptions(); got.Flags != noFlags || got.Clearing != 0 {
		t.Errorf("in lockdown the options are %+v, want them as they were", got)
	}
	b.c.Lockdown(false)
	b.sets(pxeOnce)
	b.wantFlags("unlocked", pxeOnce)
}

// Without an override that the controller writes it supports no boot option, and has no two stores of one.
func TestBootUnserved(t *testing.T) {
	b := bootOf(t, bootWorld{noOverride: true})
	if got := b.table().BootOptions(); got != (ipmitable.BootOptions{}) || b.c.BootFlags() {
		t.Errorf("the options are %+v and it has flags %v, want none", got, b.c.BootFlags())
	}
	made := &booter{t: t, clk: clock.NewDriven(b.clk.Now()), m: b.m}
	if _, err := made.made(bootWorld{noOverride: true, store: ipmiTaken}); !errors.Is(err, controller.ErrBootStore) {
		t.Errorf("two stores where there is no override: %v, want ErrBootStore", err)
	}
	some := bootOf(t, bootWorld{store: controller.BootStore{Unserved: 1<<ipmi.BootProgress | 1<<ipmi.BootClearing}})
	if got := some.table().BootOptions().Served; got != 1<<ipmi.BootAcknowledge|1<<ipmi.BootFlagsOption {
		t.Errorf("without the progress and the clearing it serves %08b", got)
	}
}
