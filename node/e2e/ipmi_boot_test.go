// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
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
	l.T.Helper()
	want = append([]byte{1, parameter}, want...)
	if got := l.chassis(what, s, 0, getBootOptions, parameter, 0, 0); !bytes.Equal(got, want) {
		l.T.Errorf("%s: boot option %d is % x, want % x", what, parameter, got, want)
	}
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
	if got := r.Fetch(t, "PATCH", theSystem, body); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s = %d %s", body, got.Status, got.Body)
	}
}

// consumed is what the machine's last boot took.
func consumed(t *testing.T, r *replay) string {
	t.Helper()
	v := machineAt(t, r.n, "host.boot-consumed")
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
		s := l.As(replayAccount, proto.PrivilegeAdministrator)
		l.wantFlags("as captured", s, bootSpent, toNone)
		l.chassis("begin", s, 0, setBootOptions, bootProgress, 1)
		l.wantOption("begun", s, bootProgress, 1)
		l.chassis("begin again", s, 0x81, setBootOptions, bootProgress, 1)
		l.chassis("acknowledge", s, 0, setBootOptions, bootAcknowledge, 1, 1)
		l.chassis("acknowledge for another", s, 0, setBootOptions, bootAcknowledge, 0x12, 0x13)
		l.wantOption("acknowledged", s, bootAcknowledge, 0, 0x13)
		l.chassis("lock", s, 0, setBootOptions, 0x80|bootAcknowledge)
		if got := l.chassis("locked", s, 0, getBootOptions, bootAcknowledge, 0, 0); !bytes.Equal(got, []byte{1, 0x84, 0, 0x13}) {
			t.Errorf("a parameter that is locked is % x", got)
		}
		l.chassis("unlock", s, 0, setBootOptions, bootAcknowledge)
		l.wantOption("unlocked", s, bootAcknowledge, 0, 0x13)
		l.chassis("clear none", s, 0, setBootOptions, bootClearing, 8)
		l.wantOption("cleared by none", s, bootClearing, 8)
		l.setsFlags("PXE once", s, onceUEFI, toPXE)
		l.chassis("end", s, 0, setBootOptions, bootProgress, 0)
		l.wantOption("ended", s, bootProgress, 0)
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
			s := l.As(replayAccount, proto.PrivilegeOperator)
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			advancedBy(t, r.n, "59s")
			l.wantFlags("after 59 s", s, onceUEFI, toPXE)
			wantOverride(t, r, "after 59 s", "Once Pxe UEFI")
			advancedBy(t, r.n, "1s")
			l.wantFlags("after 60 s", l.As(replayAccount, proto.PrivilegeOperator), bootSpent, toPXE)
			wantOverride(t, r, "after 60 s", "Disabled Pxe UEFI")
			if strings.Contains(snapshotOf(t, r.n), "ipmiBoot") {
				t.Error("flags that have expired are kept as IPMI's")
			}
			resetAs(t, r, "ForceRestart")
			advancedBy(t, r.n, "90s")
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
				s := l.As(replayAccount, proto.PrivilegeOperator)
				code := uint8(0)
				if strings.Contains(c.family, "unserved") {
					code = unserved
					l.chassis("begin", s, code, setBootOptions, bootProgress, 1)
					l.chassis("read 0", s, code, getBootOptions, bootProgress, 0, 0)
					l.chassis("read 3", s, code, getBootOptions, bootClearing, 0, 0)
				}
				l.setsFlags("PXE once", s, onceUEFI, toPXE)
				l.chassis("what clears the flags", s, code, setBootOptions, bootClearing, c.keep)
				advancedBy(t, r.n, "10m")
				s = l.As(replayAccount, proto.PrivilegeOperator)
				if code == 0 {
					l.wantOption("after ten minutes", s, bootClearing, c.keep)
				}
				l.wantFlags("after ten minutes", s, onceUEFI, toPXE)
				l.chassis("reset", s, 0, chassisControl, resetsChassis)
				advancedBy(t, r.n, "45s")
				l.wantFlags("before the boot", s, onceUEFI, toPXE)
				advancedBy(t, r.n, "45s")
				if got := consumed(t, r); got != "Pxe" {
					t.Errorf("the boot took %q, want Pxe", got)
				}
				l.wantFlags("after the boot", s, bootSpent, toNone)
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
			{splitForIPMI, "Pxe", bootSpent, toNone, "Once Hdd Legacy", "Once Hdd Legacy", "split, a boot takes IPMI's"},
			{splitForRedfish, "Hdd", onceUEFI, toPXE, "Once Hdd Legacy", "Disabled None Legacy", "split, a boot takes Redfish's"},
		} {
			t.Run(c.named, func(t *testing.T) {
				r := booting(t, c.set, "")
				if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI boot store", Value: c.named,
					From: "manual"}) {
					t.Error("the status does not list the store")
				}
				l := lanOf(t, r)
				s := l.As(replayAccount, proto.PrivilegeOperator)
				l.setsFlags("PXE over IPMI", s, onceUEFI, toPXE)
				wantOverride(t, r, "set over IPMI", "Disabled None UEFI")
				overrides(t, r, "Once", "Hdd", "Legacy")
				both := func(what string, first, device byte, redfish string) {
					t.Helper()
					l.wantFlags(what, l.Operates(), first, device)
					wantOverride(t, r, what, redfish)
				}
				both("set over both", onceUEFI, toPXE, c.redfish)
				l.chassis("reset", s, 0, chassisControl, resetsChassis)
				advancedBy(t, r.n, "90s")
				if got := consumed(t, r); got != c.takes {
					t.Errorf("the boot took %q, want %s", got, c.takes)
				}
				both("after the boot", c.over, c.device, c.after)
			})
		}
	})
}

// What becomes of the valid bit that a countdown is to clear, in each case that the countdown meets.
// The machine's acts and the controller's reset end flags that expire, and acts that cut no AC leave them. Parameter 3 keeps
// the flags from their countdown.
func TestIPMIBootCountdown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		meets func(t *testing.T, r *replay)
		want  string
	}{
		"a reset of the controller": {func(t *testing.T, r *replay) { bmcReset(t, r.n) }, "Disabled Pxe UEFI"},
		"a loss of AC, which returns": {func(t *testing.T, r *replay) {
			operated(t, r.n, "ac-loss", `{"feed":"feed-a"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
		}, "Disabled Pxe UEFI"},
		"acts that cut no AC": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 400, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-b"}`)
			adminWant(t, r.n, 400, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"none"}`)
			operated(t, r.n, "ac-restore", `{"feed":"feed-a"}`)
		}, "Once Pxe UEFI"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := booting(t, "{}", expiring)
			l := lanOf(t, r)
			s := l.Operates()
			l.setsFlags("PXE once", s, onceUEFI, toPXE)
			l.chassis("clear none", s, 0, setBootOptions, bootClearing, 8)
			c.meets(t, r)
			bmcBooted(t, r)
			wantOverride(t, r, "after "+name, c.want)
		})
	}
}

// Flags that never expire outlive a loss of AC and a reset of the controller too, and parameter 3 has no say in it.
// Flags set over and over have one countdown between them.
// Flags that parameter 3 keeps are IPMI's still: its clearing has them expire, and a reset of the controller, which takes the
// parameter, or a loss of AC ends them.
// A host whose POST takes no time has booted by the end of an AC cycle, which took the flags before it.
func TestIPMIBootLostFirst(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "boot", append(bootingWith("{}", expiring),
		machines.Replace(bootHardware, "for: 90s", "for: 0s"))...))
	l := lanOf(t, r)
	l.setsFlags("PXE once", l.Operates(), onceUEFI, toPXE)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	bmcBooted(t, r)
	if got := consumed(t, r); got != "" {
		t.Errorf("the boot took %q", got)
	}
	l.wantFlags("after it", l.Operates(), bootSpent, toPXE)
	overrides(t, r, "Once", "Hdd", "UEFI")
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	if got := consumed(t, r); got != "Hdd" {
		t.Errorf("the boot after Redfish set an override took %q, want Hdd", got)
	}
}

// Of what else the flags ask for, a CMOS clear and a verbosity read back as written while the flags stand, and go with them. The
// rest reads as zeros.
// The controller's own end of the flags is no write that an armed desync counts or loses.
// A Chassis Control that starts no boot has the countdown begin again, which then ends.
// What a reset of the controller, of the system and a restore leave of the parameters that the controller alone holds.
// A countdown goes on over a snapshot with what it had left of it, and so does the store that only a surface shows.
// A restore to a state from before the flags leaves nothing that counts down to the end of the override there.
// What a snapshot holds of the boot options that the controller could not have written is refused, and changes nothing. A
// factory default empties the store that the controller holds.
// A snapshot holds the flags with their countdown and their store, and one of a form that no controller writes, or that this
// one could not have written, is refused and changes nothing.
func TestIPMIBootStoreKept(t *testing.T) {
	t.Parallel()
	r := booting(t, splitForRedfish, expiring)
	l := lanOf(t, r)
	l.chassis("flags", l.Operates(), 0, setBootOptions, bootFlags, onceUEFI, 0x80|toPXE, 0, 0, 0)
	advancedBy(t, r.n, "20s")
	snap := snapshotOf(t, r.n)
	for _, c := range []struct{ old, new string }{
		{`"of":"ipmi"`, `"of":"another"`},
		{`"off":false,`, ``},
		{`"target":"Pxe"`, `"target":"Network"`},
	} {
		if strings.Count(snap, c.old) != 1 {
			t.Fatalf("the snapshot does not hold %s once", c.old)
		}
		adminWant(t, r.n, 400, "POST", "/admin/v1/restore", strings.Replace(snap, c.old, c.new, 1))
	}
	l.wantFlags("refused", l.Operates(), onceUEFI, 0x80|toPXE)
	bmcDefaulted(t, r.n)
	bmcBooted(t, r)
	l.wantFlags("at its factory defaults", l.Operates(), bootSpent, toNone)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	advancedBy(t, r.n, "39s")
	l.wantFlags("restored, before its end", l.Operates(), onceUEFI, 0x80|toPXE)
	advancedBy(t, r.n, "1s")
	l.wantFlags("restored, at its end", l.Operates(), bootSpent, toPXE)
}

// A snapshot holds the other options too, and what else the flags ask for.
func TestIPMIBootOptionsKept(t *testing.T) {
	t.Parallel()
	r := booting(t, "{}", "")
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	l.chassis("flags", s, 0, setBootOptions, bootFlags, onceUEFI, toPXE, 0x40, 0, 0)
	l.chassis("clear", s, 0, setBootOptions, bootClearing, 0x15)
	l.chassis("acknowledge", s, 0, setBootOptions, bootAcknowledge, 0x1f, 0x12)
	l.chassis("begin", s, 0, setBootOptions, bootProgress, 1)
	l.chassis("lock", s, 0, setBootOptions, 0x80|bootAcknowledge)
	snap := snapshotOf(t, r.n)
	bmcReset(t, r.n)
	bmcBooted(t, r)
	l.wantOption("after a reset", l.Operates(), bootClearing, 0)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	s = l.Operates()
	l.wantOption("restored", s, bootFlags, onceUEFI, toPXE, 0x40, 0, 0)
	l.wantOption("restored", s, bootClearing, 0x15)
	l.wantOption("restored", s, bootProgress, 1)
	if got := l.chassis("restored", s, 0, getBootOptions, bootAcknowledge, 0, 0); !bytes.Equal(got,
		[]byte{1, 0x80 | bootAcknowledge, 0, 0x12}) {
		t.Errorf("restored, parameter 4 is % x", got)
	}
}

// A store that only the controller holds has all of the override but the boot order, which is one for both, and nothing that
// a boot took of the other.
// A boot that takes a one-time override leaves the target None and no next boot, over either surface and whichever set it,
// unless the capture lists no None, which the system then never shows: the target stays. Any other override keeps its target.
// What a desync has the controller believe of an override goes as a boot takes the one that stands, but for an enablement that
// it believes in.
// levelsBooting are two levels of one platform whose systems have an override, each with what its set says of IPMI.
func levelsBooting(t *testing.T, first, second string, more ...machines.Change) rig {
	t.Helper()
	changes := append(nodetest.WithAccounts("levels"), machines.Replace("families/levels.yaml", "\ndefaults:\n",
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
// A factory default takes the override away, whichever surface set it and whether or not IPMI's flags expire. The mode stays,
// as it is the host's too.
// A CMOS clear outlives what the flags that ask for it do, and the verbosity does not. Neither is there without its flags.
// A move takes the CMOS clear along where the flags that ask for it go too.
// What else a Set of the flags asks for is as the flags are: while a desync loses or puts off their write it is of those that
// stand, unless the controller reports what was asked, and a write that lands late brings its own.
// A move to another level takes the flags along, with their countdown and the CMOS clear that they ask for.
func TestIPMIBootLevels(t *testing.T) {
	t.Parallel()
	const joined = "ipmi: {}\n"
	r := modelServed(t, levelsBooting(t, joined, joined))
	l := lanOf(t, r)
	l.chassis("flags", l.Operates(), 0, setBootOptions, bootFlags, onceUEFI, 0x80|toPXE, 0, 0, 0)
	advancedBy(t, r.n, "20s")
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l.wantOption("after the move", l.Operates(), bootFlags, onceUEFI, 0x80|toPXE, 0, 0, 0)
	advancedBy(t, r.n, "40s")
	l.wantFlags("at the end of the countdown", l.Operates(), bootSpent, toPXE)
	if got := servedLiteral(t, r, "/redfish/v1/Systems/Self", "/Boot/BootSourceOverrideEnabled"); got != `"Disabled"` {
		t.Errorf("Redfish shows the override %s, want it disabled", got)
	}
}

// Each selector and mode is the word that Redfish has for it, where the set and the capture take it.
// In lockdown the boot options are read and not written, as Redfish's are.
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
			l.wantFlags("as captured", l.Operates(), c.flags, toPXE)
			resetAs(t, r, "ForceRestart")
			advancedBy(t, r.n, "5m")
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
		resetAs(t, r, "ForceRestart")
		advancedBy(t, r.n, "5m")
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
			s := l.Operates()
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
	l.chassis("down", l.Operates(), 0, chassisControl, chassisDown)
	advancedBy(t, r.n, "2s")
	shows("stale")
	wantSet(t, r.n, "up", "")
	wantOverride(t, r, "up again", "Once Pxe UEFI")
}
