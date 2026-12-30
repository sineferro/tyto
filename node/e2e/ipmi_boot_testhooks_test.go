// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
)

// A crash of the controller leaves what a snapshot holds, its countdown going on, and none of the parameters.
func TestIPMIBootCrashed(t *testing.T) {
	r := booting(t, splitForRedfish, expiring)
	l := lanOf(t, r)
	s := l.Operates()
	l.chassis("begin", s, 0, setBootOptions, bootProgress, 1)
	l.chassis("PXE once, with a CMOS clear", s, 0, setBootOptions, bootFlags, onceUEFI, 0x80|toPXE, 0x40, 0, 0)
	advancedBy(t, r.n, "20s")
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	l.wantOption("after a crash", l.Operates(), bootProgress, 0)
	advancedBy(t, r.n, "39s")
	l.wantFlags("before the end of its countdown", l.Operates(), onceUEFI, 0x80|toPXE)
	advancedBy(t, r.n, "1s")
	l.wantFlags("at its end", l.Operates(), bootSpent, toPXE)
}

// A crashed controller's countdown ends nothing that the one after it has.
func TestIPMIBootCrashedCountdown(t *testing.T) {
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.Operates(), onceUEFI, toPXE)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	overrides(t, r, "Once", "Pxe", "UEFI")
	advancedBy(t, r.n, "1m")
	wantOverride(t, r, "at the end of the first countdown", "Once Pxe UEFI")
}

// A countdown that ends as a snapshot is taken ends before it or after it: what is restored has the flags with their
// countdown, or neither.
func TestIPMIBootSavedWhole(t *testing.T) {
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.Operates(), onceUEFI, toPXE)
	waits, ended := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(controller.OnWait(func() {
		select {
		case waits <- struct{}{}:
		default:
		}
	}))
	// The time of a node passes though the operator's acts are held off.
	node.OnCrashPoint(func(_ int, unit string) {
		if unit != "machine saved" {
			return
		}
		go func() {
			defer close(ended)
			r.clk.Advance(time.Minute)
		}()
		select {
		case <-waits:
		case <-ended:
		}
	})
	t.Cleanup(func() { node.OnCrashPoint(nil) })
	snap := snapshotOf(t, r.n)
	node.OnCrashPoint(nil)
	<-ended
	wantOverride(t, r, "once the snapshot is taken", "Disabled Pxe UEFI")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	advancedBy(t, r.n, "1m")
	wantOverride(t, r, "a minute after its restore", "Disabled Pxe UEFI")
}

// A countdown that ends as a Set of the flags has the turn leaves what that set.
func TestIPMIBootSetAtItsEnd(t *testing.T) {
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	s := l.Operates()
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	sets, ends := make(chan struct{}), make(chan struct{})
	t.Cleanup(controller.OnWriteWait(sync.OnceFunc(func() { close(sets) })))
	t.Cleanup(controller.OnWait(sync.OnceFunc(func() { close(ends) })))
	var waiting sync.WaitGroup
	give := r.n.Sim().Pause()
	waiting.Go(func() { l.setsFlags("a disk once", s, onceUEFI, toDisk) })
	nodetest.Within(t, sets)
	waiting.Go(func() { r.clk.Advance(time.Minute) })
	nodetest.Within(t, ends)
	give()
	waiting.Wait()
	wantOverride(t, r, "set at the end of the first countdown", "Once Hdd UEFI")
}

// A stale surface shows the boot options that it went stale with, and a write reaches the controller, whose other surface shows
// it.
func TestIPMIBootStale(t *testing.T) {
	t.Parallel()
	life := machines.Replace(bootSet, "capabilities:\n",
		"capabilities:\n  surface-life: {ipmi: {restart: 30s}, redfish: {restart: 45s}}\n")
	for set, redfish := range map[string]struct{ as, shows string }{"{}": {"Once Hdd UEFI", "Once Pxe UEFI"},
		splitForIPMI: {"Once Hdd UEFI", "Disabled None UEFI"}} {
		t.Run(set, func(t *testing.T) {
			r := booting(t, set, expiring, life)
			l := lanOf(t, r)
			s := l.Operates()
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			ipmiSet(t, r.n, "stale", 204)
			overrides(t, r, "Once", "Hdd", "UEFI")
			wantOverride(t, r, "over a stale IPMI", redfish.as)
			l.chassis("keep the flags", s, 0, setBootOptions, bootClearing, 8)
			l.setsFlags("a menu once", s, onceUEFI, toBIOS)
			l.wantFlags("stale", s, onceUEFI, toPXE)
			l.wantOption("stale", s, bootClearing, 0)
			ipmiSet(t, r.n, "up", 204)
			l.wantFlags("up again", s, onceUEFI, toBIOS)
			l.wantOption("up again", s, bootClearing, 8)

			adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set",
				`{"controller":"bmc","surface":"redfish","state":"stale","for":"1h"}`)
			shown := override(t, r)
			l.setsFlags("PXE again", s, onceUEFI, toPXE)
			overrides(t, r, "Once", "BiosSetup", "UEFI")
			wantOverride(t, r, "over a stale Redfish", shown)
			adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"up"}`)
			wantOverride(t, r, "Redfish up again", "Once BiosSetup UEFI")
		})
	}
}

// A BMC that is pulled loses the flags that IPMI set, as with the AC. An override of a Redfish client stays with it, though its
// image was lost, and goes with it once another takes its place.
func TestIPMIBootDark(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", expiring, machines.Replace(bootHardware, "power:\n", "components:\n"+
		"  bmc: {kind: bmc, firmware: [image]}\nfirmwareRules:\n"+
		"  bmc.image: {realisedBy: controller-reset, interrupted: dark}\npower:\n"),
		machines.Replace(bootHardware, "  bmc: {power: host}", "  bmc: {power: host, flash: [bmc]}"),
		machines.Replace("platforms/boot/bundles/b1.yaml", "{bmc: L1}", "{bmc: L1}\ncomponents: {bmc.image: \"1.0\"}"),
		machines.Replace(bootSet, "stated:\n", "stated:\n"+
			"  - {at: \"/redfish/v1/Systems/1#/SerialNumber\", source: \"q:bmc.serial\"}\n"),
		machines.Replace("machines/boot.yaml", "      Name: System\n", "      Name: System\n      SerialNumber: SN-0001\n"))
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.Operates(), onceUEFI, toPXE)
	enabled := func(what, want string) {
		t.Helper()
		if v := machineAt(t, r.n, statekey.Region("host", statekey.BootEnabled)); v.Text != want {
			t.Errorf("%s: the override is %q, want %q", what, v.Text, want)
		}
	}
	enabled("set over IPMI", statekey.Once)
	operated(t, r.n, "remove", `{"component":"bmc"}`)
	enabled("pulled", statekey.Disabled)
	operated(t, r.n, "reseat", `{"component":"bmc"}`)
	advancedBy(t, r.n, "2m")
	overrides(t, r, "Once", "Pxe", "UEFI")
	bmcBricked(t, r)
	advancedBy(t, r.n, "2m")
	enabled("dark", statekey.Once)
	operated(t, r.n, "replace", `{"component":"bmc","serial":"SN-0002"}`)
	enabled("replaced", statekey.Disabled)
}
