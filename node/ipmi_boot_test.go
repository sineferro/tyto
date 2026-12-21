// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
)

// The boot commands, their parameters, and the completion codes of their own.
const (
	setBootOptions = 0x08
	getBootOptions = 0x09

	progress    = 0
	clearing    = 3
	acknowledge = 4
	flags       = 5

	unserved = 0x80

	bootSet      = "platforms/boot/controllers/bmc/L1.yaml"
	bootHardware = "platforms/boot/hardware.yaml"
)

// The second byte of boot flags, by the device they select.
const (
	toNone = 0x00
	toPXE  = 0x04
	toDisk = 0x08
	toBIOS = 0x18
)

// What the first byte of boot flags says.
const (
	onceUEFI = 0xa0
	always   = 0xc0 // and legacy
	spent    = 0x20 // UEFI, and no longer valid
)

// booting is the machine of a boot override whose host takes 90 s from its reset to its boot, with what its set says of
// IPMI and its family.
func booting(t *testing.T, set, family string, more ...machines.Change) *replay {
	t.Helper()
	return modelServed(t, levelRig(t, "boot", append(more, bootingWith(set, family)...)...))
}

func bootingWith(set, family string) []machines.Change {
	out := []machines.Change{machines.Replace(bootSet, "stated:\n", "ipmi: "+set+"\nstated:\n"),
		machines.Replace(bootSet, "[Disabled, Once]", "[Disabled, Once, Continuous]"),
		machines.Replace(bootHardware, "wiring:\n", "hosts:\n  host: {post: "+
			"[{state: MemoryInitializationStarted, for: 90s}]}\nwiring:\n")}
	if family != "" {
		out = append(out, machines.Replace(plainFamily, "defaults:\n", "defaults:\n  ipmi: "+family+"\n"))
	}
	return out
}

func (l *lan) wantOption(what string, s *ipmiclient.Session, parameter uint8, want ...byte) {
	l.t.Helper()
	want = append([]byte{1, parameter}, want...)
	if got := l.chassis(what, s, 0, getBootOptions, parameter, 0, 0); !bytes.Equal(got, want) {
		l.t.Errorf("%s: boot option %d is % x, want % x", what, parameter, got, want)
	}
}

// wantFlags checks the first two bytes of the boot flags, which are all that say anything here.
func (l *lan) wantFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.t.Helper()
	l.wantOption(what, s, flags, first, device, 0, 0, 0)
}

func (l *lan) setsFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.t.Helper()
	l.chassis(what, s, 0, setBootOptions, flags, first, device, 0, 0, 0)
}

// wantOverride checks the override that Redfish shows.
func wantOverride(t *testing.T, r *replay, what, want string) {
	t.Helper()
	if got := override(t, r); got != want {
		t.Errorf("%s: Redfish shows the override %s, want %s", what, got, want)
	}
}

func override(t *testing.T, r *replay) string {
	t.Helper()
	var out []string
	for _, p := range []string{"Enabled", "Target", "Mode"} {
		out = append(out, strings.Trim(servedLiteral(t, r, theSystem, "/Boot/BootSourceOverride"+p), `"`))
	}
	return strings.Join(out, " ")
}

func overrides(t *testing.T, r *replay, enabled, target, mode string) {
	t.Helper()
	body := fmt.Sprintf(`{"Boot":{"BootSourceOverrideEnabled":%q,"BootSourceOverrideTarget":%q,"BootSourceOverrideMode":%q}}`,
		enabled, target, mode)
	if got := r.fetch(t, "PATCH", theSystem, body); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s = %d %s", body, got.Status, got.Body)
	}
}

// consumed is what the machine's last boot took.
func consumed(t *testing.T, r *replay) string {
	t.Helper()
	v, _ := r.n.model.m.View().Value("host.boot-consumed")
	return v.Text
}

// expiring is a family whose boot flags expire.
const expiring = "{bootFlagsExpire: {value: true, from: manual}}"

const splitForIPMI, splitForRedfish = "{boot: {store: split, consumes: ipmi}}", "{boot: {store: split, consumes: redfish}}"

func TestIPMIBoot(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-023", func(t *testing.T) {
		r := booting(t, "{}", "")
		l := lanOf(t, r)
		s := l.as(replayAccount, proto.PrivilegeAdministrator)
		l.wantFlags("as captured", s, spent, toNone)
		l.chassis("begin", s, 0, setBootOptions, progress, 1)
		l.wantOption("begun", s, progress, 1)
		l.chassis("begin again", s, 0x81, setBootOptions, progress, 1)
		l.chassis("acknowledge", s, 0, setBootOptions, acknowledge, 1, 1)
		l.chassis("acknowledge for another", s, 0, setBootOptions, acknowledge, 0x12, 0x13)
		l.wantOption("acknowledged", s, acknowledge, 0, 0x13)
		l.chassis("lock", s, 0, setBootOptions, 0x80|acknowledge)
		if got := l.chassis("locked", s, 0, getBootOptions, acknowledge, 0, 0); !bytes.Equal(got, []byte{1, 0x84, 0, 0x13}) {
			t.Errorf("a parameter that is locked is % x", got)
		}
		l.chassis("unlock", s, 0, setBootOptions, acknowledge)
		l.wantOption("unlocked", s, acknowledge, 0, 0x13)
		l.chassis("clear none", s, 0, setBootOptions, clearing, 8)
		l.wantOption("cleared by none", s, clearing, 8)
		l.setsFlags("PXE once", s, onceUEFI, toPXE)
		l.chassis("end", s, 0, setBootOptions, progress, 0)
		l.wantOption("ended", s, progress, 0)
		l.wantFlags("over IPMI", s, onceUEFI, toPXE)
		wantOverride(t, r, "set over IPMI", "Once Pxe UEFI")
		overrides(t, r, "Continuous", "BiosSetup", "Legacy")
		l.wantFlags("set over Redfish", s, always, toBIOS)
		overrides(t, r, "Once", "UefiBootNext", "UEFI")
		l.wantFlags("a target that IPMI cannot say", s, onceUEFI, toNone)
	})
	t.Run("T-IPMI-024", func(t *testing.T) {
		t.Run("cleared after 60 s", func(t *testing.T) {
			r := booting(t, "{}", expiring)
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeOperator)
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			advanced(t, r.n, "59s")
			l.wantFlags("after 59 s", s, onceUEFI, toPXE)
			wantOverride(t, r, "after 59 s", "Once Pxe UEFI")
			advanced(t, r.n, "1s")
			l.wantFlags("after 60 s", l.as(replayAccount, proto.PrivilegeOperator), spent, toPXE)
			wantOverride(t, r, "after 60 s", "Disabled Pxe UEFI")
			if strings.Contains(snapshotOf(t, r.n), "ipmiBoot") {
				t.Error("flags that have expired are kept as IPMI's")
			}
			powered(t, r, "ForceRestart")
			advanced(t, r.n, "90s")
			if got := consumed(t, r); got != "" {
				t.Errorf("the boot after it took %q", got)
			}
		})
		for name, c := range map[string]struct {
			family string
			keep   byte // what parameter 3 is set to
		}{"kept by a family that says nothing, whatever parameter 3 says": {"", 0x17}, "kept by parameter 3": {expiring, 8},
			"kept by a family without parameters 0 and 3": {"{unservedBootOptions: {value: [0, 3], from: manual}}", 0}} {
			t.Run(name, func(t *testing.T) {
				r := booting(t, "{}", c.family)
				l := lanOf(t, r)
				s := l.as(replayAccount, proto.PrivilegeOperator)
				code := uint8(0)
				if strings.Contains(c.family, "unserved") {
					code = unserved
					l.chassis("begin", s, code, setBootOptions, progress, 1)
					l.chassis("read 0", s, code, getBootOptions, progress, 0, 0)
					l.chassis("read 3", s, code, getBootOptions, clearing, 0, 0)
				}
				l.setsFlags("PXE once", s, onceUEFI, toPXE)
				l.chassis("what clears the flags", s, code, setBootOptions, clearing, c.keep)
				advanced(t, r.n, "10m")
				s = l.as(replayAccount, proto.PrivilegeOperator)
				if code == 0 {
					l.wantOption("after ten minutes", s, clearing, c.keep)
				}
				l.wantFlags("after ten minutes", s, onceUEFI, toPXE)
				l.chassis("reset", s, 0, chassisControl, hardReset)
				advanced(t, r.n, "45s")
				l.wantFlags("before the boot", s, onceUEFI, toPXE)
				advanced(t, r.n, "45s")
				if got := consumed(t, r); got != "Pxe" {
					t.Errorf("the boot took %q, want Pxe", got)
				}
				l.wantFlags("after the boot", s, spent, toNone)
				wantOverride(t, r, "after the boot", "Disabled None UEFI")
			})
		}
	})
	t.Run("T-IPMI-025", func(t *testing.T) {
		for _, c := range []struct {
			set, takes            string
			over, device          byte // the flags after the boot
			redfish, after, named string
		}{
			{splitForIPMI, "Pxe", spent, toNone, "Once Hdd Legacy", "Once Hdd Legacy", "split, a boot takes IPMI's"},
			{splitForRedfish, "Hdd", onceUEFI, toPXE, "Once Hdd Legacy", "Disabled None Legacy", "split, a boot takes Redfish's"},
		} {
			t.Run(c.named, func(t *testing.T) {
				r := booting(t, c.set, "")
				if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI boot store", Value: c.named,
					From: "manual"}) {
					t.Error("the status does not list the store")
				}
				l := lanOf(t, r)
				s := l.as(replayAccount, proto.PrivilegeOperator)
				l.setsFlags("PXE over IPMI", s, onceUEFI, toPXE)
				wantOverride(t, r, "set over IPMI", "Disabled None UEFI")
				overrides(t, r, "Once", "Hdd", "Legacy")
				both := func(what string, first, device byte, redfish string) {
					t.Helper()
					l.wantFlags(what, l.operates(), first, device)
					wantOverride(t, r, what, redfish)
				}
				both("set over both", onceUEFI, toPXE, c.redfish)
				l.chassis("reset", s, 0, chassisControl, hardReset)
				advanced(t, r.n, "90s")
				if got := consumed(t, r); got != c.takes {
					t.Errorf("the boot took %q, want %s", got, c.takes)
				}
				both("after the boot", c.over, c.device, c.after)
			})
		}
	})
}

func sourcedRow(n *Node, row operator.Sourced) bool { return slices.Contains(n.Validity().Source, row) }

// What becomes of the valid bit that a countdown is to clear, in each case that the countdown meets.
func TestIPMIBootCountdown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		set   string
		meets func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session)
		want  string // what Redfish shows 60 s after the flags were set
	}{
		{"flags set again", "{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.setsFlags("again", s, onceUEFI, toDisk)
		}, "Once Hdd UEFI"},
		{"parameter 3", "{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("clear none", s, 0, setBootOptions, clearing, 8)
		}, "Once Pxe UEFI"},
		{"the other bits of parameter 3", "{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("clear by this alone", s, 0, setBootOptions, clearing, 0x17)
		}, "Disabled Pxe UEFI"},
		{"a crossing of parameter 3, from whose end it counts again", "{}", func(t *testing.T, r *replay, l *lan,
			s *ipmiclient.Session) {
			l.chassis("clear none", s, 0, setBootOptions, clearing, 8)
			advanced(t, r.n, "1s")
			l.chassis("clear again", s, 0, setBootOptions, clearing, 0)
		}, "Once Pxe UEFI"},
		{"a write of the override over Redfish", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			overrides(t, r, "Once", "Pxe", "UEFI")
		}, "Once Pxe UEFI"},
		{"a write of the boot order over Redfish", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootOrder":["Boot000B","Boot000A"]}}`); got.Status/100 != 2 {
				t.Errorf("PATCH = %d %s", got.Status, got.Body)
			}
		}, "Disabled Pxe UEFI"},
		{"a reset over IPMI, whose boot is not over yet", "{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("reset", s, 0, chassisControl, hardReset)
		}, "Once Pxe UEFI"},
		{"a reset over Redfish, whose boot is not over yet", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			powered(t, r, "ForceRestart")
		}, "Once Pxe UEFI"},
		{"a power down over IPMI, from which it counts again", "{}", func(_ *testing.T, _ *replay, l *lan,
			s *ipmiclient.Session) {
			l.chassis("down", s, 0, chassisControl, down)
		}, "Once Pxe UEFI"},
		{"a power down over Redfish", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			powered(t, r, "ForceOff")
		}, "Disabled Pxe UEFI"},
		{"a reset of the controller", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			r.n.current().Reset()
			booted(t, r.n)
			wantOverride(t, r, "once it has restarted", "Disabled Pxe UEFI")
		}, "Disabled Pxe UEFI"},
		{"a loss of AC, which returns", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			operated(t, r.n, "ac-loss", `{"feed":"feed-a"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
		}, "Disabled Pxe UEFI"},
		{"an AC cycle, from which the host comes back on", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
		}, "Disabled Pxe UEFI"},
		{"an AC cycle once a boot has begun", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			powered(t, r, "ForceRestart")
			operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
		}, "Disabled Pxe UEFI"},
		{"an AC cycle after a write over Redfish", "{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			overrides(t, r, "Once", "Pxe", "UEFI")
			operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
		}, "Once Pxe UEFI"},
		{"a reset of the controller once a boot has begun, and a power down", "{}", func(t *testing.T, r *replay, l *lan,
			s *ipmiclient.Session) {
			l.chassis("reset", s, 0, chassisControl, hardReset)
			r.n.current().Reset()
			booted(t, r.n)
			powered(t, r, "ForceOff")
			advanced(t, r.n, "20s")
		}, "Once Pxe UEFI"},
		{"acts that cut no AC", "{}", func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("clear none", s, 0, setBootOptions, clearing, 8)
			adminWant(t, r.n, 400, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-b"}`)
			adminWant(t, r.n, 400, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"none"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
		}, "Once Pxe UEFI"},
		{"a write over Redfish of a store of its own", splitForIPMI, func(t *testing.T, r *replay, _ *lan,
			_ *ipmiclient.Session) {
			overrides(t, r, "Once", "Hdd", "UEFI")
		}, "Once Hdd UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, c.set, expiring)
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeAdministrator)
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			advanced(t, r.n, "20s")
			c.meets(t, r, l, s)
			advanced(t, r.n, "40s")
			wantOverride(t, r, "after 60 s", c.want)
			if c.set != "{}" {
				l.wantFlags("after 60 s", l.operates(), spent, toPXE)
			}
		})
	}
}

// Flags that never expire outlive a loss of AC and a reset of the controller too, and parameter 3 has no say in it.
func TestIPMIBootLasts(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", "")
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	operated(t, r.n, "ac-loss", `{"feed":"feed-a"}`)
	operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
	booted(t, r.n)
	wantOverride(t, r, "after a loss of AC", "Once Pxe UEFI")
	r.n.current().Reset()
	booted(t, r.n)
	wantOverride(t, r, "after a reset of the controller", "Once Pxe UEFI")
}

// A controller whose image is lost, pulled as it was written, ends no countdown until it boots again.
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
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	enabled := func(what, want string) {
		t.Helper()
		if v, _ := r.n.model.m.View().Value(machine.Region("host", machine.BootEnabled)); v.Text != want {
			t.Errorf("%s: the override is %q, want %q", what, v.Text, want)
		}
	}
	brick(t, r)
	advanced(t, r.n, "2m")
	enabled("dark", machine.Once)
	operated(t, r.n, "replace", `{"component":"bmc","serial":"SN-0002"}`)
	enabled("replaced", machine.Disabled)
}

// Flags set over and over have one countdown between them.
func TestIPMIBootCountsOnce(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	s := l.operates()
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	one := r.clk.Waiters()
	l.setsFlags("again", s, onceUEFI, toPXE)
	l.chassis("down", s, 0, chassisControl, down)
	advanced(t, r.n, "2s")
	if got := r.clk.Waiters(); got > one {
		t.Errorf("%d timers wait once the flags were set again, want the %d of the first", got, one)
	}
}

// Flags that parameter 3 keeps are IPMI's still: its clearing has them expire, and a reset of the controller, which takes the
// parameter, or a loss of AC ends them.
func TestIPMIBootKeptEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ends func(t *testing.T, r *replay, l *lan)
		want string
	}{
		"nothing": {func(*testing.T, *replay, *lan) {}, "Once Pxe UEFI"},
		"its clearing": {func(t *testing.T, r *replay, l *lan) {
			l.chassis("clear", l.operates(), 0, setBootOptions, clearing, 0)
			advanced(t, r.n, "59s")
			wantOverride(t, r, "59 s after it", "Once Pxe UEFI")
			advanced(t, r.n, "1s")
		}, "Disabled Pxe UEFI"},
		"its clearing over flags of Redfish's": {func(t *testing.T, r *replay, l *lan) {
			overrides(t, r, "Once", "Hdd", "UEFI")
			l.chassis("clear", l.operates(), 0, setBootOptions, clearing, 0)
			advanced(t, r.n, "2m")
		}, "Once Hdd UEFI"},
		"its clearing after a restore": {func(t *testing.T, r *replay, l *lan) {
			snap := snapshotOf(t, r.n)
			if strings.Contains(snap, `"until"`) {
				t.Error("the snapshot has an end for flags that nothing counts down to")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			advanced(t, r.n, "2m")
			wantOverride(t, r, "restored", "Once Pxe UEFI")
			l.chassis("clear", l.operates(), 0, setBootOptions, clearing, 0)
			advanced(t, r.n, "1m")
		}, "Disabled Pxe UEFI"},
		"a Chassis Control": {func(t *testing.T, r *replay, l *lan) {
			l.chassis("down", l.operates(), 0, chassisControl, down)
			advanced(t, r.n, "2m")
		}, "Once Pxe UEFI"},
		"a reset of the controller": {func(t *testing.T, r *replay, _ *lan) {
			r.n.current().Reset()
			booted(t, r.n)
		}, "Disabled Pxe UEFI"},
		"a loss of AC": {func(t *testing.T, r *replay, _ *lan) {
			operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
			booted(t, r.n)
		}, "Disabled Pxe UEFI"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, "{}", expiring)
			l := lanOf(t, r)
			s := l.operates()
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			l.chassis("clear none", s, 0, setBootOptions, clearing, 8)
			advanced(t, r.n, "2m")
			c.ends(t, r, l)
			wantOverride(t, r, "after "+name, c.want)
		})
	}
}

// A host whose POST takes no time has booted by the end of an AC cycle, which took the flags before it.
func TestIPMIBootLostFirst(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "boot", append(bootingWith("{}", expiring),
		machines.Replace(bootHardware, "for: 90s", "for: 0s"))...))
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	booted(t, r.n)
	if got := consumed(t, r); got != "" {
		t.Errorf("the boot took %q", got)
	}
	l.wantFlags("after it", l.operates(), spent, toPXE)
	overrides(t, r, "Once", "Hdd", "UEFI")
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	if got := consumed(t, r); got != "Hdd" {
		t.Errorf("the boot after Redfish set an override took %q, want Hdd", got)
	}
}

// Of what else the flags ask for, a CMOS clear and a verbosity read back as written while the flags stand, and go with them. The
// rest reads as zeros.
func TestIPMIBootMore(t *testing.T) {
	t.Parallel()
	asked, alone := [2]byte{0x80 | toPXE, 0x40}, [2]byte{toPXE}
	for name, c := range map[string]struct {
		set   string
		ends  func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session)
		first byte
		more  [2]byte // the device and the CMOS clear, and the verbosity
	}{
		"nothing": {"{}", func(*testing.T, *replay, *lan, *ipmiclient.Session) {}, onceUEFI, asked},
		"the expiry": {"{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			advanced(t, r.n, "1m")
		}, spent, alone},
		"flags that are not valid, which do not expire": {"{}", func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("no flags", s, 0, setBootOptions, flags, spent, 0x80|toPXE, 0x40, 0, 0)
			advanced(t, r.n, "1m")
		}, spent, asked},
		"a write over Redfish": {"{}", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			overrides(t, r, "Once", "Pxe", "UEFI")
		}, onceUEFI, alone},
		"a write over Redfish of a store of its own": {splitForIPMI, func(t *testing.T, r *replay, _ *lan,
			_ *ipmiclient.Session) {
			overrides(t, r, "Once", "Pxe", "UEFI")
		}, onceUEFI, asked},
		"a boot under way": {"{}", func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("reset", s, 0, chassisControl, hardReset)
			advanced(t, r.n, "89s")
		}, onceUEFI, asked},
		"the boot that takes them": {"{}", func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("reset", s, 0, chassisControl, hardReset)
			advanced(t, r.n, "90s")
		}, spent, [2]byte{}},
		"flags that ask for nothing else": {"{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.setsFlags("again", s, onceUEFI, toPXE)
		}, onceUEFI, alone},
		"another parameter": {"{}", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("begin", s, 0, setBootOptions, progress, 1)
		}, onceUEFI, asked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, c.set, expiring)
			l := lanOf(t, r)
			s := l.operates()
			l.chassis("flags", s, 0, setBootOptions, flags, onceUEFI, 0xc3|toPXE, 0xdd, 0x0a, 0x1f)
			c.ends(t, r, l, s)
			l.wantOption("after "+name, l.operates(), flags, c.first, c.more[0], c.more[1], 0, 0)
		})
	}
}

// The controller's own end of the flags is no write that an armed desync counts or loses.
func TestIPMIBootExpiresInStep(t *testing.T) {
	t.Parallel()
	const set = "platforms/desync/controllers/bmc/L1.yaml"
	r := modelServed(t, levelRig(t, "desync", machines.Replace(plainFamily, "defaults:\n",
		"defaults:\n  ipmi: "+expiring+"\n"), machines.Replace(set,
		"{effect: power-on, outcome: dropped}\n", "{effect: power-on, outcome: dropped}\n"+
			"      - {effect: boot-override, outcome: dropped}\n")))
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-override"}`)
	advanced(t, r.n, "1m")
	l.wantFlags("expired", l.operates(), spent, toPXE)
	wantOverride(t, r, "expired", "Disabled Pxe UEFI")
	overrides(t, r, "Once", "Hdd", "UEFI")
	wantOverride(t, r, "a write that the desync loses", "Disabled Pxe UEFI")
	overrides(t, r, "Once", "Hdd", "UEFI")
	wantOverride(t, r, "the next", "Once Hdd UEFI")
}

// operates is a login at the level that reads the boot options.
func (l *lan) operates() *ipmiclient.Session { return l.as(replayAccount, proto.PrivilegeOperator) }

// A Chassis Control that starts no boot has the countdown begin again, which then ends.
func TestIPMIBootCountsAgain(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	s := l.operates()
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	advanced(t, r.n, "30s")
	l.chassis("down", s, 0, chassisControl, down)
	advanced(t, r.n, "59s")
	l.wantFlags("59 s after the power down", l.operates(), onceUEFI, toPXE)
	advanced(t, r.n, "1s")
	l.wantFlags("60 s after it", l.operates(), spent, toPXE)

	// One set while the system is off waits for the boot of a power up, however long that takes.
	s = l.operates()
	l.setsFlags("a disk once", s, onceUEFI, toDisk)
	l.chassis("up", s, 0, chassisControl, up)
	advanced(t, r.n, "85s")
	l.wantFlags("before its boot", l.operates(), onceUEFI, toDisk)
	advanced(t, r.n, "1m")
	if got := consumed(t, r); got != "Hdd" {
		t.Errorf("the boot took %q, want Hdd", got)
	}
}

// What a reset of the controller, of the system and a restore leave of the parameters that the controller alone holds.
func TestIPMIBootParametersLost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		ends    func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session)
		keeps   bool // the parameters that a system reset does not touch
		flagged byte
	}{
		{"a reset of the system", func(_ *testing.T, _ *replay, l *lan, s *ipmiclient.Session) {
			l.chassis("reset", s, 0, chassisControl, hardReset)
		}, true, 0x80},
		{"a reset of the controller", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			r.n.current().Reset()
			booted(t, r.n)
		}, false, 0},
		{"a restore", func(t *testing.T, r *replay, _ *lan, _ *ipmiclient.Session) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		}, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, "{}", "")
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeAdministrator)
			l.chassis("clear", s, 0, setBootOptions, clearing, 0x15)
			l.chassis("acknowledge", s, 0, setBootOptions, acknowledge, 0x1f, 0x12)
			l.chassis("begin", s, 0, setBootOptions, progress, 1)
			l.chassis("lock", s, 0, setBootOptions, 0x80|acknowledge)
			c.ends(t, r, l, s)
			s = l.operates()
			l.wantOption(c.name, s, progress, 0)
			kept, held := byte(0), byte(0)
			if c.keeps {
				kept, held = 0x15, 0x12
			}
			l.wantOption(c.name, s, clearing, kept)
			if got := l.chassis(c.name, s, 0, getBootOptions, acknowledge, 0, 0); !bytes.Equal(got,
				[]byte{1, c.flagged | acknowledge, 0, held}) {
				t.Errorf("%s: parameter 4 is % x", c.name, got)
			}
		})
	}
}

// A countdown goes on over a snapshot with what it had left of it, and so does the store that only a surface shows.
func TestIPMIBootRestored(t *testing.T) {
	t.Parallel()
	for _, set := range []string{"{}", splitForIPMI, splitForRedfish} {
		t.Run(set, func(t *testing.T) {
			t.Parallel()
			r := booting(t, set, expiring)
			l := lanOf(t, r)
			s := l.operates()
			if set != "{}" {
				overrides(t, r, "Once", "UefiBootNext", "UEFI")
			}
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			advanced(t, r.n, "20s")
			was := override(t, r)
			snap := snapshotOf(t, r.n)
			advanced(t, r.n, "100s")
			l.wantFlags("after the countdown", l.operates(), spent, toPXE)
			overrides(t, r, "Once", "BiosSetup", "UEFI")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			wantOverride(t, r, "restored", was)
			advanced(t, r.n, "39s")
			l.wantFlags("restored, before its end", l.operates(), onceUEFI, toPXE)
			advanced(t, r.n, "1s")
			l.wantFlags("restored, at its end", l.operates(), spent, toPXE)
			if set != "{}" {
				wantOverride(t, r, "at its end", was)
			}
		})
	}
}

// A restore to a state from before the flags leaves nothing that counts down to the end of the override there.
func TestIPMIBootRestoredBefore(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	overrides(t, r, "Once", "Hdd", "UEFI")
	snap := snapshotOf(t, r.n)
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	advanced(t, r.n, "2m")
	wantOverride(t, r, "two minutes after the restore", "Once Hdd UEFI")
}

// What a snapshot holds of the boot options that the controller could not have written is refused, and changes nothing. A
// factory default empties the store that the controller holds.
func TestIPMIBootStoreKept(t *testing.T) {
	t.Parallel()
	r := booting(t, splitForRedfish, expiring)
	l := lanOf(t, r)
	empty := snapshotOf(t, r.n)
	l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
	snap := snapshotOf(t, r.n)
	for _, c := range []struct{ old, new string }{
		{`"of":"ipmi"`, `"of":"redfish"`},
		{`"of":"ipmi"`, `"of":"another"`},
		{`"enabled":"` + machine.Once + `"`, `"enabled":"Once"`},
		{`"target":"Pxe"`, `"target":"Network"`},
		{`"mode":"UEFI"`, `"mode":"BIOS"`},
		{`"next":""`, `"next":"Boot00FF"`},
		{`"off":false,`, ``},
		{`"until":"20`, `"until":"21`},
	} {
		if strings.Count(snap, c.old) != 1 {
			t.Fatalf("the snapshot does not hold %s once", c.old)
		}
		adminWant(t, r.n, 400, "POST", "/admin/v1/restore", strings.Replace(snap, c.old, c.new, 1))
	}
	l.wantFlags("refused", l.operates(), onceUEFI, toPXE)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", empty)
	l.wantFlags("restored from before it was set", l.operates(), spent, toNone)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	l.wantFlags("restored", l.operates(), onceUEFI, toPXE)
	r.n.current().FactoryDefault()
	booted(t, r.n)
	l.wantFlags("at its factory defaults", l.operates(), spent, toNone)

	lasting := booting(t, "{}", "")
	const next = `"nextAccount":`
	snap = strings.Replace(snapshotOf(t, lasting.n), next, `"ipmiBoot":{"count":{"until":"2026-01-01T00:00:00Z","off":false,`+
		`"resets":""}},`+next, 1)
	if !strings.Contains(snap, "ipmiBoot") {
		t.Fatal("the snapshot holds no account table")
	}
	adminWant(t, lasting.n, 400, "POST", "/admin/v1/restore", snap)

	none := modelServed(t, levelRig(t, "surface"))
	snap = strings.Replace(snapshotOf(t, none.n), next, `"ipmiBoot":{"clearCMOS":true},`+next, 1)
	if !strings.Contains(snap, "ipmiBoot") {
		t.Fatal("the snapshot holds no account table")
	}
	adminWant(t, none.n, 400, "POST", "/admin/v1/restore", snap)
}

// A store that only the controller holds has all of the override but the boot order, which is one for both, and nothing that
// a boot took of the other.
func TestIPMIBootAside(t *testing.T) {
	t.Parallel()
	r := booting(t, splitForIPMI, "")
	l := lanOf(t, r)
	s := l.operates()
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	l.chassis("reset", s, 0, chassisControl, hardReset)
	advanced(t, r.n, "90s")
	wantOverride(t, r, "after a boot by IPMI's", "Disabled None UEFI")
	const body = `{"Boot":{"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"UefiBootNext",` +
		`"BootNext":"Boot000B","BootOrder":["Boot000B","Boot000A"]}}`
	if got := r.fetch(t, "PATCH", theSystem, body); got.Status/100 != 2 {
		t.Fatalf("PATCH = %d %s", got.Status, got.Body)
	}
	wantOverride(t, r, "written", "Continuous UefiBootNext UEFI")
	for pointer, want := range map[string]string{"/Boot/BootNext": `"Boot000B"`,
		"/Boot/BootOrder": `["Boot000B","Boot000A"]`} {
		if got := servedLiteral(t, r, theSystem, pointer); got != want {
			t.Errorf("Redfish shows %s %s, want %s", pointer, got, want)
		}
	}
	l.wantFlags("IPMI's", l.operates(), spent, toNone)
}

// A boot that takes a one-time override leaves the target None and no next boot, over either surface and whichever set it,
// unless the capture lists no None, which the system then never shows: the target stays. Any other override keeps its target.
func TestIPMIBootTaken(t *testing.T) {
	t.Parallel()
	const listed = "[None, Pxe, Hdd, BiosSetup, UefiBootNext]"
	shown := func(target, next, allowed string) machines.Change {
		return machines.Replace("machines/boot.yaml", "BootSourceOverrideTarget: None\n        BootSourceOverrideTarget@"+
			"Redfish.AllowableValues: "+listed+"\n        BootOptions: {\"@odata.id\": /redfish/v1/Systems/1/BootOptions}\n"+
			"        BootNext: null", "BootSourceOverrideTarget: "+target+"\n        BootSourceOverrideTarget@"+
			"Redfish.AllowableValues: "+allowed+"\n        BootOptions: {\"@odata.id\": /redfish/v1/Systems/1/BootOptions}\n"+
			"        BootNext: "+next)
	}
	start := func(t *testing.T, capture machines.Change) (*replay, *lan, func(what, override, next string, first, device byte)) {
		r := booting(t, "{}", "", capture)
		l := lanOf(t, r)
		return r, l, func(what, override, next string, first, device byte) {
			t.Helper()
			wantOverride(t, r, what, override)
			l.wantFlags(what, l.operates(), first, device)
			if got := servedLiteral(t, r, theSystem, "/Boot/BootNext"); got != next {
				t.Errorf("%s: BootNext is %s, want %s", what, got, next)
			}
		}
	}
	boots := func(t *testing.T, r *replay) {
		t.Helper()
		powered(t, r, "ForceRestart")
		advanced(t, r.n, "2m")
	}
	nextOnce := func(t *testing.T, r *replay, enabled string) {
		t.Helper()
		if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootSourceOverrideEnabled":"`+enabled+
			`","BootSourceOverrideTarget":"UefiBootNext","BootNext":"Boot000B"}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
	}
	for name, c := range map[string]struct {
		allowed string
		kept    bool
	}{"a capture of a target and a next boot": {listed, false},
		"one that does not list None, which never shows it": {"[Pxe, Hdd, UefiBootNext]", true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, l, wants := start(t, shown("Hdd", "Boot000A", c.allowed))
			// afterwards is what a spent override shows of the target it had, and the device its flags keep.
			afterwards := func(target string, device byte) (string, byte) {
				if c.kept {
					return target, device
				}
				return "None", toNone
			}
			wants("as captured", "Disabled Hdd UEFI", `"Boot000A"`, spent, toDisk)
			l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
			boots(t, r)
			target, device := afterwards("Pxe", toPXE)
			wants("set over IPMI and taken", "Disabled "+target+" UEFI", "null", spent, device)
			taken := snapshotOf(t, r.n)
			nextOnce(t, r, "Once")
			wants("set over Redfish", "Once UefiBootNext UEFI", `"Boot000B"`, onceUEFI, toNone)
			boots(t, r)
			target, device = afterwards("UefiBootNext", toNone)
			wants("set over Redfish and taken", "Disabled "+target+" UEFI", "null", spent, device)
			overrides(t, r, "Disabled", "Pxe", "Legacy")
			boots(t, r)
			wants("disabled by a client", "Disabled Pxe Legacy", "null", 0, toPXE)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", taken)
			target, device = afterwards("Pxe", toPXE)
			wants("restored as it was taken", "Disabled "+target+" UEFI", "null", spent, device)
			if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootSourceOverrideEnabled":"Once"}}`); got.Status/100 != 2 {
				t.Fatalf("PATCH = %d %s", got.Status, got.Body)
			}
			wants("enabled alone", "Once "+target+" UEFI", "null", onceUEFI, device)
			overrides(t, r, "Once", "Hdd", "UEFI")
			r.n.current().FactoryDefault()
			booted(t, r.n)
			target, device = afterwards("Hdd", toDisk)
			wants("at the factory defaults", "Disabled "+target+" UEFI", "null", spent, device)
		})
	}
	t.Run("one that stands is not taken", func(t *testing.T) {
		t.Parallel()
		r, _, wants := start(t, shown("Hdd", "null", listed))
		nextOnce(t, r, "Continuous")
		boots(t, r)
		wants("after a boot", "Continuous UefiBootNext UEFI", `"Boot000B"`, 0xe0, toNone)
		r.n.current().FactoryDefault()
		booted(t, r.n)
		wants("at the factory defaults, a boot having taken one", "Disabled None UEFI", "null", spent, toNone)
	})
	t.Run("a capture that names no next boot in its own way", func(t *testing.T) {
		t.Parallel()
		r, l, wants := start(t, shown("Hdd", `""`, listed))
		l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
		boots(t, r)
		wants("taken", "Disabled None UEFI", `""`, spent, toNone)
	})
	t.Run("a factory default before any boot", func(t *testing.T) {
		t.Parallel()
		r, _, wants := start(t, shown("Hdd", "Boot000A", listed))
		defaults := func() {
			t.Helper()
			r.n.current().FactoryDefault()
			booted(t, r.n)
		}
		defaults()
		wants("no override having been set", "Disabled Hdd UEFI", `"Boot000A"`, spent, toDisk)
		overrides(t, r, "Once", "Pxe", "Legacy")
		defaults()
		wants("one having been set", "Disabled None Legacy", "null", 0, toNone)
		if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootSourceOverrideEnabled":"Once"}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		wants("enabled alone", "Once None Legacy", "null", 0x80, toNone)
	})
	t.Run("a next boot taken away before any boot", func(t *testing.T) {
		t.Parallel()
		r, _, wants := start(t, shown("Hdd", "Boot000A", listed))
		if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootNext":null}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		wants("written null", "Disabled Hdd UEFI", "null", spent, toDisk)
	})
	t.Run("the store that no boot takes", func(t *testing.T) {
		t.Parallel()
		r := booting(t, splitForIPMI, "", shown("Hdd", "Boot000A", listed))
		l := lanOf(t, r)
		wants := func(what, override, next string) {
			t.Helper()
			wantOverride(t, r, what, override)
			if got := servedLiteral(t, r, theSystem, "/Boot/BootNext"); got != next {
				t.Errorf("%s: BootNext is %s, want %s", what, got, next)
			}
		}
		l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
		boots(t, r)
		l.wantFlags("IPMI's, taken", l.operates(), spent, toNone)
		wants("Redfish's, never written", "Disabled Hdd UEFI", `"Boot000A"`)
		overrides(t, r, "Once", "Pxe", "Legacy")
		wants("Redfish's, written", "Once Pxe Legacy", "null")
		r.n.current().FactoryDefault()
		booted(t, r.n)
		wants("Redfish's, at the factory defaults", "Disabled Hdd UEFI", `"Boot000A"`)
	})
}

// What a desync has the controller believe of an override goes as a boot takes the one that stands, but for an enablement that
// it believes in.
func TestIPMIBootTakenDesynced(t *testing.T) {
	t.Parallel()
	const set = "platforms/desync/controllers/bmc/L1.yaml"
	for name, c := range map[string]struct {
		reports, body, then, after string
	}{
		"another target":    {", reports: asked", `"BootSourceOverrideTarget":"Hdd"`, "Once Hdd UEFI", "Disabled None UEFI"},
		"another next boot": {", reports: asked", `"BootNext":"Boot000A"`, "Once UefiBootNext UEFI", "Disabled None UEFI"},
		"one that is disabled": {", reports: asked", `"BootSourceOverrideEnabled":"Disabled"`, "Disabled UefiBootNext UEFI",
			"Disabled UefiBootNext UEFI"},
		"a target that is not reported": {"", `"BootSourceOverrideTarget":"Hdd"`, "Once UefiBootNext UEFI",
			"Disabled None UEFI"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "desync", machines.Replace(set, "{effect: power-on, outcome: dropped}\n",
				"{effect: power-on, outcome: dropped}\n      - {effect: boot-override, outcome: dropped"+c.reports+"}\n")))
			patch := func(body string) {
				t.Helper()
				if got := r.fetch(t, "PATCH", theSystem, `{"Boot":{`+body+`}}`); got.Status/100 != 2 {
					t.Fatalf("PATCH = %d %s", got.Status, got.Body)
				}
			}
			patch(`"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"UefiBootNext",` +
				`"BootSourceOverrideMode":"UEFI","BootNext":"Boot000B"`)
			adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-override"}`)
			patch(c.body)
			wantOverride(t, r, "as the desync loses the write", c.then)
			powered(t, r, "ForceRestart")
			advanced(t, r.n, "90s")
			if got := consumed(t, r); got != "UefiBootNext" {
				t.Errorf("the boot took %q", got)
			}
			after := func(what, want string) {
				t.Helper()
				wantOverride(t, r, what, want)
				if got := servedLiteral(t, r, theSystem, "/Boot/BootNext"); got != "null" {
					t.Errorf("%s BootNext is %s, want none", what, got)
				}
			}
			after("after the boot", c.after)
			patch(`"BootSourceOverrideEnabled":"Once"`)
			after("enabled again", strings.Replace(c.after, "Disabled", "Once", 1))
		})
	}
}

// levelsBooting are two levels of one platform whose systems have an override, each with what its set says of IPMI.
func levelsBooting(t *testing.T, first, second string, more ...machines.Change) rig {
	t.Helper()
	changes := append(withAccounts("levels"), machines.Replace("families/levels.yaml", "\ndefaults:\n",
		"\ndefaults:\n  ipmi: "+expiring+"\n"), machines.Replace("machines/levels.yaml", "      PowerState: \"On\"\n",
		"      PowerState: \"On\"\n      Boot: {BootSourceOverrideEnabled: Disabled, BootSourceOverrideTarget: None, "+
			"BootSourceOverrideMode: UEFI, BootOrder: [Boot0001]}\n"),
		machines.Replace("machines/levels.yaml", "  - path: /redfish/v1/Systems/Self\n    style: bmc\n    allow: GET\n",
			"  - path: /redfish/v1/Systems/Self\n    style: bmc\n    allow: GET, PATCH\n"))
	for level, set := range map[string]string{"L1": first, "L2": second} {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"  boot-override: {}\n  boot-order: {}\n"+set+"stated:"))
	}
	return levelRig(t, "levels", append(changes, more...)...)
}

// Flags that are not valid persist no more than others do: each boot leaves them alone, and the device that they gave is the
// one that valid flags of a device without a word then arm. A boot that took flags leaves none for those to arm.
func TestIPMIBootNotValid(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", "")
	l := lanOf(t, r)
	s := l.operates()
	l.setsFlags("not valid", s, 0x60, toPXE)
	l.wantFlags("not valid", s, spent, toPXE)
	wantOverride(t, r, "not valid", "Disabled Pxe UEFI")
	restarted := func(want string) {
		t.Helper()
		l.chassis("reset", l.operates(), 0, chassisControl, hardReset)
		advanced(t, r.n, "90s")
		if got := consumed(t, r); got != want {
			t.Errorf("the boot took %q, want %q", got, want)
		}
	}
	restarted("")
	const safeMode = 0x0c
	l.setsFlags("a device without a word", l.operates(), onceUEFI, safeMode)
	wantOverride(t, r, "after a boot that left the flags alone", "Once Pxe UEFI")
	restarted("Pxe")
	l.setsFlags("a device without a word again", l.operates(), onceUEFI, safeMode)
	wantOverride(t, r, "after a boot that took them", "Once None UEFI")
}

// A factory default takes the override away, whichever surface set it and whether or not IPMI's flags expire. The mode stays,
// as it is the host's too.
func TestIPMIBootFactory(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set, family string
		sets        func(t *testing.T, r *replay, l *lan)
		redfish     string
	}{
		"flags that never expire": {"{}", "", func(t *testing.T, r *replay, l *lan) {
			l.setsFlags("PXE each time", l.operates(), 0xe0, toPXE)
		}, "Disabled None UEFI"},
		"flags that expire, once a boot has begun": {"{}", expiring, func(t *testing.T, r *replay, l *lan) {
			l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
			l.chassis("reset", l.operates(), 0, chassisControl, hardReset)
		}, "Disabled None UEFI"},
		"an override of Redfish's": {"{}", "", func(t *testing.T, r *replay, _ *lan) {
			overrides(t, r, "Continuous", "Hdd", "Legacy")
		}, "Disabled None Legacy"},
		"two stores": {splitForRedfish, "", func(t *testing.T, r *replay, l *lan) {
			l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
			overrides(t, r, "Once", "Hdd", "UEFI")
		}, "Disabled None UEFI"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, c.set, c.family)
			l := lanOf(t, r)
			c.sets(t, r, l)
			r.n.current().FactoryDefault()
			booted(t, r.n)
			wantOverride(t, r, "at its factory defaults", c.redfish)
			if got := l.chassis("flags", l.operates(), 0, getBootOptions, flags, 0, 0); got[2]&0x80 != 0 || got[3] != toNone {
				t.Errorf("at its factory defaults the flags are % x", got)
			}
			l.chassis("reset", l.operates(), 0, chassisControl, hardReset)
			advanced(t, r.n, "90s")
			if got := consumed(t, r); got != "" {
				t.Errorf("the boot after it took %q", got)
			}
		})
	}
	r := modelServed(t, levelRig(t, "boot"))
	overrides(t, r, "Once", "Pxe", "UEFI")
	r.n.current().FactoryDefault()
	booted(t, r.n)
	wantOverride(t, r, "at the factory defaults of a controller without IPMI", "Disabled None UEFI")

	r = modelServed(t, levelRig(t, "kept-target"))
	overrides(t, r, "Once", "Pxe", "UEFI")
	r.n.current().FactoryDefault()
	booted(t, r.n)
	wantOverride(t, r, "at the factory defaults of a controller that keeps its target", "Disabled Pxe UEFI")

	r = booting(t, "{}", "")
	l := lanOf(t, r)
	l.chassis("a CMOS clear alone", l.operates(), 0, setBootOptions, flags, spent, 0x80|toNone, 0, 0, 0)
	r.n.current().FactoryDefault()
	booted(t, r.n)
	l.wantFlags("at the factory defaults, a CMOS clear having been asked for", l.operates(), spent, toNone)

	r = booting(t, "{}", expiring)
	lanOf(t, r).setsFlags("PXE once", lanOf(t, r).operates(), onceUEFI, toPXE)
	r.n.current().FactoryDefault()
	if strings.Contains(snapshotOf(t, r.n), "ipmiBoot") {
		t.Error("the snapshot has a countdown of flags that a factory default took away")
	}

	const rules = "platforms/desync/controllers/bmc/L1.yaml"
	r = modelServed(t, levelRig(t, "desync", machines.Replace(rules, "{effect: power-on, outcome: dropped}\n",
		"{effect: power-on, outcome: dropped}\n      - {effect: boot-override, outcome: dropped}\n")))
	overrides(t, r, "Once", "Pxe", "UEFI")
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-override"}`)
	r.n.current().FactoryDefault()
	booted(t, r.n)
	wantOverride(t, r, "at factory defaults that a desync was armed before", "Disabled None UEFI")
	overrides(t, r, "Once", "Pxe", "UEFI")
	wantOverride(t, r, "as the desync loses the next write", "Disabled None UEFI")
}

// A CMOS clear outlives what the flags that ask for it do, and the verbosity does not. Neither is there without its flags.
func TestIPMIBootMoreKept(t *testing.T) {
	t.Parallel()
	const asks, none = 0x80 | toPXE, toPXE
	for name, c := range map[string]struct {
		set, family string
		ends        func(t *testing.T, r *replay, l *lan)
		device      byte // and the CMOS clear
	}{
		"a reset of the controller": {"{}", "", func(t *testing.T, r *replay, _ *lan) { r.n.current().Reset() }, asks},
		"a reset as a boot begins": {"{}", expiring, func(t *testing.T, r *replay, l *lan) {
			l.chassis("reset", l.operates(), 0, chassisControl, hardReset)
			r.n.current().Reset()
		}, asks},
		"a loss of AC": {"{}", "", func(t *testing.T, r *replay, _ *lan) {
			operated(t, r.n, "ac-loss", `{"feed":"feed-a"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
		}, asks},
		"a restore": {"{}", "", func(t *testing.T, r *replay, l *lan) {
			snap := snapshotOf(t, r.n)
			l.setsFlags("PXE alone", l.operates(), onceUEFI, toPXE)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		}, asks},
		"a restore of a store of its own": {splitForRedfish, "", func(t *testing.T, r *replay, l *lan) {
			snap := snapshotOf(t, r.n)
			overrides(t, r, "Once", "Pxe", "UEFI")
			l.setsFlags("PXE alone", l.operates(), onceUEFI, toPXE)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		}, asks},
		"a restore from before it": {"{}", "", func(t *testing.T, r *replay, l *lan) {
			s := l.operates()
			l.setsFlags("PXE alone", s, onceUEFI, toPXE)
			snap := snapshotOf(t, r.n)
			if strings.Contains(snap, "clearCMOS") {
				t.Error("the snapshot has a CMOS clear that nothing asks for")
			}
			l.chassis("more", s, 0, setBootOptions, flags, onceUEFI, asks, 0x40, 0, 0)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		}, none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, c.set, c.family)
			l := lanOf(t, r)
			l.chassis("flags", l.operates(), 0, setBootOptions, flags, onceUEFI, asks, 0x40, 0, 0)
			c.ends(t, r, l)
			booted(t, r.n)
			l.wantOption("after "+name, l.operates(), flags, onceUEFI, c.device, 0, 0, 0)
		})
	}

	r := booting(t, "{}", expiring)
	l := lanOf(t, r)
	s := l.operates()
	l.chassis("not valid", s, 0, setBootOptions, flags, 0x20, asks, 0, 0, 0)
	l.setsFlags("valid, and no clear", s, onceUEFI, toPXE)
	advanced(t, r.n, "61s")
	l.wantOption("expired to what asked for a clear before", l.operates(), flags, 0x20, none, 0, 0, 0)

	r = booting(t, "{}", "")
	l = lanOf(t, r)
	s = l.operates()
	l.chassis("flags", s, 0, setBootOptions, flags, onceUEFI, asks, 0, 0, 0)
	l.chassis("reset", s, 0, chassisControl, hardReset)
	advanced(t, r.n, "90s")
	if strings.Contains(snapshotOf(t, r.n), "clearCMOS") {
		t.Error("the snapshot has the CMOS clear of flags that a boot took")
	}
}

// A move takes the CMOS clear along where the flags that ask for it go too.
func TestIPMIBootMoreMoved(t *testing.T) {
	t.Parallel()
	const joined = "ipmi: {}\n"
	set := func(s string) string { return "ipmi: " + s + "\n" }
	for name, c := range map[string]struct {
		first, second string
		clears        byte
	}{
		"joined":                      {joined, joined, 0x80},
		"to no IPMI":                  {joined, "", 0},
		"split alike":                 {set(splitForRedfish), set(splitForRedfish), 0x80},
		"split, to joined":            {set(splitForRedfish), joined, 0},
		"a boot by IPMI's, to joined": {set(splitForIPMI), joined, 0x80},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelsBooting(t, c.first, c.second))
			l := lanOf(t, r)
			if c.first != joined {
				body := `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Hdd"}}`
				if got := r.fetch(t, "PATCH", "/redfish/v1/Systems/Self", body); got.Status/100 != 2 {
					t.Fatalf("PATCH = %d %s", got.Status, got.Body)
				}
			}
			l.chassis("flags", l.operates(), 0, setBootOptions, flags, onceUEFI, 0x80|toPXE, 0, 0, 0)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if c.second == "" {
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			}
			if got := l.chassis("flags", l.operates(), 0, getBootOptions, flags, 0, 0); got[3]&0x80 != c.clears {
				t.Errorf("after the move the flags are % x, want the CMOS clear %02x", got, c.clears)
			}
		})
	}
}

// What else a Set of the flags asks for is as the flags are: while a desync loses or puts off their write it is of those that
// stand, unless the controller reports what was asked, and a write that lands late brings its own.
func TestIPMIBootMoreDesynced(t *testing.T) {
	t.Parallel()
	const set = "platforms/desync/controllers/bmc/L1.yaml"
	const late = "outcome: deferred, until: controller-reset"
	was, asked := []byte{onceUEFI, toPXE, 0x20, 0, 0}, []byte{onceUEFI, 0x80 | toDisk, 0x40, 0, 0}
	kept, taken := []byte{onceUEFI, toPXE, 0, 0, 0}, []byte{onceUEFI, 0x80 | toDisk, 0, 0, 0}
	for name, c := range map[string]struct {
		rule        string
		over        bool // the write is Redfish's
		then, after []byte
	}{
		"dropped":                        {"outcome: dropped", false, was, kept},
		"dropped, reported as asked":     {"outcome: dropped, reports: asked", false, asked, taken},
		"deferred":                       {late, false, was, taken},
		"a write over Redfish, dropped":  {"outcome: dropped", true, was, kept},
		"a write over Redfish, deferred": {late, true, was, []byte{onceUEFI, toDisk, 0, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "desync", machines.Replace(set, "{effect: power-on, outcome: dropped}\n",
				"{effect: power-on, outcome: dropped}\n      - {effect: boot-override, "+c.rule+"}\n")))
			l := lanOf(t, r)
			s := l.operates()
			l.chassis("flags", s, 0, setBootOptions, append([]byte{flags}, was...)...)
			adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-override"}`)
			if c.over {
				overrides(t, r, "Once", "Hdd", "UEFI")
			} else {
				l.chassis("flags out of step", s, 0, setBootOptions, append([]byte{flags}, asked...)...)
			}
			l.wantOption("at once", s, flags, c.then...)
			r.n.current().Reset()
			booted(t, r.n)
			l.wantOption("after a reset of the controller", l.operates(), flags, c.after...)
		})
	}
}

func TestIPMIBootLevels(t *testing.T) {
	t.Parallel()
	const self, joined = "/redfish/v1/Systems/Self", "ipmi: {}\n"
	set := func(s string) string { return "ipmi: " + s + "\n" }
	for _, c := range []struct {
		name, first, second string
		stays               byte   // the first byte of the flags after the move, and after the countdown's end
		ends                byte   // and at its end
		redfish             string // whether the override is enabled over Redfish at the countdown's end
		more                []machines.Change
	}{
		{"joined", joined, joined, onceUEFI, spent, "Disabled", nil},
		{"to a level without IPMI and back", joined, "", onceUEFI, onceUEFI, "Once", nil},
		{"split alike", set(splitForRedfish), set(splitForRedfish), onceUEFI, spent, "Disabled", nil},
		{"split for another", set(splitForRedfish), set(splitForIPMI), 0, 0, "Disabled", nil},
		{"split, to joined", set(splitForRedfish), joined, 0, 0, "Disabled", nil},
		{"split, to a set that does not take the mode", set(splitForRedfish), set(splitForRedfish), 0, 0, "Disabled",
			[]machines.Change{machines.Replace("platforms/levels/controllers/bmc/L2.yaml", "boot-override: {}",
				"boot-override: {modes: [Legacy]}")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelsBooting(t, c.first, c.second, c.more...))
			l := lanOf(t, r)
			l.setsFlags("PXE once", l.operates(), onceUEFI, toPXE)
			advanced(t, r.n, "20s")
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if c.second == "" {
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			}
			now := func(what string, first byte) {
				t.Helper()
				got := l.chassis(what, l.operates(), 0, getBootOptions, flags, 0, 0)
				if len(got) < 3 || got[2]&0x80 != first&0x80 {
					t.Errorf("%s: the boot flags are % x, want the valid bit of %02x", what, got, first)
				}
			}
			now("after the move", c.stays)
			advanced(t, r.n, "40s")
			now("at the end of the countdown", c.ends)
			if got := servedLiteral(t, r, self, "/Boot/BootSourceOverrideEnabled"); got != `"`+c.redfish+`"` {
				t.Errorf("Redfish shows the override %s, want %s", got, c.redfish)
			}
		})
	}
}

// Each selector and mode is the word that Redfish has for it, where the set and the capture take it.
func TestIPMIBootWords(t *testing.T) {
	t.Parallel()
	all := machines.Replace("machines/boot.yaml", "AllowableValues: [None, Pxe, Hdd, BiosSetup, UefiBootNext]",
		"AllowableValues: [None, Pxe, Hdd, Diags, Cd, BiosSetup, Floppy, UefiBootNext]")
	r := booting(t, "{}", "", all)
	l := lanOf(t, r)
	s := l.operates()
	stands := byte(0)
	words := map[byte]string{0: "None", 1: "Pxe", 2: "Hdd", 4: "Diags", 5: "Cd", 6: "BiosSetup", 15: "Floppy"}
	for device := range byte(16) {
		what := fmt.Sprintf("device %d", device)
		if words[device] != "" {
			stands = device
		}
		l.setsFlags(what, s, 0x80, device<<2)
		l.wantFlags(what, s, 0x80, stands<<2)
		wantOverride(t, r, what, "Once "+words[stands]+" Legacy")
	}
	overrides(t, r, "Once", "Pxe", "UEFI")
	l.setsFlags("no flags", s, 0x40, 0x2c)
	wantOverride(t, r, "flags that are not valid, of a device that the override has no word for", "Disabled Pxe Legacy")
	l.setsFlags("flags", s, always|0x20, 0x0c)
	wantOverride(t, r, "flags that persist, of another", "Continuous Pxe UEFI")
	l.chassis("no flags", s, 0, setBootOptions, flags, 0, 0x80|toDisk, 0x40, 0, 0)
	l.wantOption("flags that are not valid", s, flags, 0, 0x80|toDisk, 0x40, 0, 0)
	wantOverride(t, r, "flags that are not valid", "Disabled Hdd Legacy")

	r = booting(t, "{}", "", machines.Replace(bootSet, "{modes: [UEFI, Legacy], enablements", "{modes: [UEFI], enablements"),
		machines.Replace("machines/boot.yaml", "AllowableValues: [None, Pxe, Hdd, BiosSetup, UefiBootNext]",
			"AllowableValues: [None, Usb]"))
	l = lanOf(t, r)
	s = l.operates()
	l.chassis("a target that the capture does not list", s, 0xcc, setBootOptions, flags, onceUEFI, toPXE, 0, 0, 0)
	wantOverride(t, r, "both refused", "Disabled None UEFI")
	l.setsFlags("the other word of a selector", s, onceUEFI, 0x3c)
	wantOverride(t, r, "the other word of a selector", "Once Usb UEFI")

	for mode, first := range map[string]byte{"UEFI": onceUEFI, "Legacy": 0x80} {
		r = booting(t, "{}", "", machines.Replace(bootSet, "{modes: [UEFI, Legacy], enablements",
			"{modes: ["+mode+"], enablements"))
		l = lanOf(t, r)
		s = l.operates()
		for _, asked := range []byte{0x80, onceUEFI} {
			l.setsFlags("where the override takes "+mode+" alone", s, asked, toPXE)
			l.wantFlags("where the override takes "+mode+" alone", s, first, toPXE)
			wantOverride(t, r, "where it takes that mode alone", "Once Pxe "+mode)
		}
	}
}

// In lockdown the boot options are read and not written, as Redfish's are.
func TestIPMIBootLockdown(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", "")
	l := lanOf(t, r)
	s := l.operates()
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.chassis("flags", s, 0xd5, setBootOptions, flags, onceUEFI, toPXE, 0, 0, 0)
	l.chassis("parameter 3", s, 0xd5, setBootOptions, clearing, 8)
	l.wantFlags("locked", s, spent, toNone)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/unlock", `{"controller":"bmc"}`)
	l.setsFlags("flags", s, onceUEFI, toPXE)
}

// An override that the capture shows armed is the machine's from its start: both surfaces show it, and a boot takes it.
func TestBootCapturedArmed(t *testing.T) {
	t.Parallel()
	armed := func(enabled string) []machines.Change {
		return []machines.Change{machines.Replace("machines/boot.yaml", "BootSourceOverrideEnabled: Disabled",
			"BootSourceOverrideEnabled: "+enabled), machines.Replace("machines/boot.yaml", "BootSourceOverrideTarget: None",
			"BootSourceOverrideTarget: Pxe")}
	}
	without := []machines.Change{machines.Cut("machines/boot.yaml", "        BootOptions:", "        BootNext:"),
		machines.Replace(bootSet, "  boot-order: {}\n", ""), unmirrored}
	for name, c := range map[string]struct {
		enabled, after string
		flags          byte
		more           []machines.Change
	}{
		"once":                                 {"Once", "Disabled None UEFI", onceUEFI, nil},
		"continuous":                           {"Continuous", "Continuous Pxe UEFI", always | 0x20, nil},
		"continuous, without options or order": {"Continuous", "Continuous Pxe UEFI", always | 0x20, without},
	} {
		t.Run(name, func(t *testing.T) {
			r := booting(t, "{}", "", append(armed(c.enabled), c.more...)...)
			l := lanOf(t, r)
			wantOverride(t, r, "as captured", c.enabled+" Pxe UEFI")
			l.wantFlags("as captured", l.operates(), c.flags, toPXE)
			powered(t, r, "ForceRestart")
			advanced(t, r.n, "5m")
			if got := consumed(t, r); got != "Pxe" {
				t.Errorf("the boot took %q, want Pxe", got)
			}
			wantOverride(t, r, "after a boot", c.after)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
			wantOverride(t, r, "restored after the boot", c.after)
		})
	}
	t.Run("a target shown disabled arms nothing", func(t *testing.T) {
		r := booting(t, "{}", "", armed("Disabled")...)
		wantOverride(t, r, "as captured", "Disabled Pxe UEFI")
		powered(t, r, "ForceRestart")
		advanced(t, r.n, "5m")
		if got := consumed(t, r); got != "" {
			t.Errorf("the boot took %q, want nothing", got)
		}
	})
}

// unmirrored has the set mirror no boot order, which needs one that the capture has.
var unmirrored = machines.Cut(bootSet, "  mirrored-boot-order:", "  password-keeps-sessions:")

// overrideless has the capture show neither an override nor boot options.
var overrideless = machines.Cut("machines/boot.yaml", "        BootSourceOverrideEnabled:", "        BootNext:")

// Without an override that the controller writes each parameter is one that it does not support, and the status says so.
func TestIPMIBootNone(t *testing.T) {
	t.Parallel()
	const noOverride = "  boot-override: {modes: [UEFI, Legacy], enablements: [Disabled, Once]}\n"
	for name, change := range map[string]machines.Change{
		"a set without the capability":  machines.Replace(bootSet, noOverride, ""),
		"a capture without an override": machines.Replace(bootSet, "  boot-order: {}\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			changes := []machines.Change{change, machines.Replace(bootSet, "stated:\n", "ipmi: {}\nstated:\n")}
			if strings.HasPrefix(name, "a capture") {
				changes = append(changes, overrideless, unmirrored)
			}
			r := modelServed(t, levelRig(t, "boot", changes...))
			l := lanOf(t, r)
			s := l.operates()
			for _, p := range []byte{0, 3, 4, 5} {
				l.chassis("read", s, unserved, getBootOptions, p, 0, 0)
				l.chassis("write", s, unserved, setBootOptions, p, 0)
			}
			if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI boot store",
				Value: "none, as the controller writes no boot override", From: "provisional"}) {
				t.Error("the status does not say that there is no store")
			}
		})
	}
}

// A store that the capture gives nothing to put in is refused, where it is checked and where it is served.
func TestIPMIBootRefused(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "boot", append(bootingWith(splitForIPMI, ""), overrideless,
		machines.Replace(bootSet, "  boot-order: {}\n", ""), unmirrored)...)
	_, served := cfg.New(t, clock.NewDriven(epoch))
	for what, err := range map[string]error{"checked": cfg.Check(t), "served": served} {
		var ref *admission.Refusal
		if !errors.As(err, &ref) || ref.Kind != admission.KindModel || !errors.Is(err, controller.ErrBootStore) {
			t.Errorf("%s: %v, want it refused for its store", what, err)
		}
	}
}

// Each controller reads a stale Redfish's copy as its own: the BMC with what it believed and the boot store that it held
// aside, a relayed one with neither.
func TestIPMIBootStaleRelayed(t *testing.T) {
	t.Parallel()
	const set, board = "platforms/relay/controllers/bmc/L1.yaml", "/redfish/v1/Systems/Board_0"
	r := modelServed(t, levelRig(t, "relay", machines.Replace(set, "stated:\n", "  surface-life: {redfish: {restart: 45s}}\n"+
		"  desync: {effects: [{effect: boot-order, outcome: dropped, reports: asked}]}\nipmi: "+splitForIPMI+"\nstated:\n")))
	l := lanOf(t, r)
	overrides(t, r, "Once", "Hdd", "UEFI")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", believedOff(t, r.n))
	shows := func(what string) {
		t.Helper()
		wantOverride(t, r, what, "Once Hdd UEFI")
		if got := powerState(t, r); got != "Off" {
			t.Errorf("%s: the BMC shows the power %s, want the Off that it believes", what, got)
		}
		if got := servedLiteral(t, r, board, "/PowerState"); got != `"On"` {
			t.Errorf("%s: the relayed controller shows the power %s, want On", what, got)
		}
	}
	shows("up")
	wantSet(t, r.n, "stale", "")
	overrides(t, r, "Once", "Pxe", "UEFI")
	l.chassis("down", l.operates(), 0, chassisControl, down)
	advanced(t, r.n, "2s")
	shows("stale")
	wantSet(t, r.n, "up", "")
	wantOverride(t, r, "up again", "Once Pxe UEFI")
}
