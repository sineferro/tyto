// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// deviceOf is the selector that flags of a target that a boot kept show.
var deviceOf = map[string]uint8{"None": 0, "Pxe": 1, "Hdd": 2, "UefiBootNext": 0}

// A boot that takes a one-time override leaves the target None and no next boot, over either surface and whichever set it,
// unless the capture lists no None, which the system then never shows: the target stays. Any other override keeps its target.
func TestBootTaken(t *testing.T) {
	captured := bootWorld{store: lastingOne, target: "Hdd", next: `"Boot000A"`}
	noNone := captured
	noNone.allowed = `["Pxe","Hdd","UefiBootNext"]`
	keep := captured
	keep.caps.TargetAfterOnce = "keep"
	disk := func(b *booter) { b.overrides("Once", "Hdd", "UEFI") }
	named := func(b *booter) {
		b.patches(`"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"UefiBootNext","BootNext":"Boot000B"`)
	}
	enables := func(b *booter) { b.patches(`"BootSourceOverrideEnabled":"Once"`) }
	defaults := func(b *booter) { b.c.FactoryDefault() }
	restored := func(b *booter) {
		saved := b.saves()
		b.overrides("Disabled", "Pxe", "Legacy")
		b.restores(saved)
	}
	for _, c := range []struct {
		name  string
		world bootWorld
		then  []func(b *booter)
		want  string // the override that Redfish shows
		next  string
	}{
		{"as captured", captured, nil, "Disabled Hdd UEFI", "Boot000A"},
		{"set over IPMI and taken", captured, []func(*booter){func(b *booter) { b.sets(pxeOnce) }, (*booter).restarts},
			"Disabled None UEFI", "null"},
		{"set over IPMI and taken, where None is not listed", noNone, []func(*booter){func(b *booter) { b.sets(pxeOnce) },
			(*booter).restarts}, "Disabled Pxe UEFI", "null"},
		{"set over Redfish", captured, []func(*booter){named}, "Once UefiBootNext UEFI", "Boot000B"},
		{"set over Redfish and taken", captured, []func(*booter){named, (*booter).restarts}, "Disabled None UEFI", "null"},
		{"set over Redfish and taken, where None is not listed", noNone, []func(*booter){named, (*booter).restarts},
			"Disabled UefiBootNext UEFI", "null"},
		{"disabled by a client, and a boot", captured, []func(*booter){func(b *booter) {
			b.overrides("Disabled", "Pxe", "Legacy")
		}, (*booter).restarts}, "Disabled Pxe Legacy", "null"},
		{"restored as it was taken", captured, []func(*booter){disk, (*booter).restarts, restored}, "Disabled None UEFI", "null"},
		{"restored as it was taken, where None is not listed", noNone, []func(*booter){disk, (*booter).restarts, restored},
			"Disabled Hdd UEFI", "null"},
		{"taken, and enabled alone", captured, []func(*booter){disk, (*booter).restarts, enables}, "Once None UEFI", "null"},
		{"taken, and enabled alone, where None is not listed", noNone, []func(*booter){disk, (*booter).restarts, enables},
			"Once Hdd UEFI", "null"},
		{"one that stands is not taken", captured, []func(*booter){func(b *booter) {
			b.patches(`"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"UefiBootNext","BootNext":"Boot000B"`)
		}, (*booter).restarts}, "Continuous UefiBootNext UEFI", "Boot000B"},
		{"a capture that names no next boot in its own way", bootWorld{target: "Hdd", next: `""`}, []func(*booter){disk,
			(*booter).restarts}, "Disabled None UEFI", ""},
		{"a next boot written null before any boot", captured, []func(*booter){func(b *booter) { b.patches(`"BootNext":null`) }},
			"Disabled Hdd UEFI", "null"},
		{"a factory default, no override having been set", captured, []func(*booter){defaults}, "Disabled Hdd UEFI", "Boot000A"},
		{"a factory default", captured, []func(*booter){func(b *booter) { b.overrides("Once", "Pxe", "Legacy") }, defaults},
			"Disabled None Legacy", "null"},
		{"a factory default, a boot having taken one", captured, []func(*booter){disk, (*booter).restarts, disk, defaults},
			"Disabled None UEFI", "null"},
		{"a factory default, and enabled alone", captured, []func(*booter){func(b *booter) {
			b.overrides("Once", "Pxe", "Legacy")
		}, defaults, enables}, "Once None Legacy", "null"},
		{"a factory default, where None is not listed", noNone, []func(*booter){func(b *booter) {
			b.overrides("Once", "Pxe", "UEFI")
		}, defaults}, "Disabled Pxe UEFI", "null"},
		{"a factory default of a controller that keeps its target", keep, []func(*booter){func(b *booter) {
			b.overrides("Once", "Pxe", "UEFI")
		}, defaults}, "Disabled Pxe UEFI", "null"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, c.world)
			for _, then := range c.then {
				then(b)
			}
			b.wantOverride("after it", c.want)
			b.wantNext("after it", c.next)
			words := strings.Fields(c.want)
			b.wantFlags("after it", ipmitable.BootFlags{Valid: words[0] != "Disabled", Persistent: words[0] == "Continuous",
				Device: deviceOf[words[1]], EFI: words[2] == "UEFI"})
		})
	}
}

// A store that only the controller holds has all of the override but the boot order, which is one for both, and nothing that
// a boot took of the other. A factory default empties it.
func TestBootAside(t *testing.T) {
	b := bootOf(t, bootWorld{store: ipmiTaken, target: "Hdd", next: `"Boot000A"`})
	b.sets(pxeOnce)
	b.restarts()
	b.wantTaken("Pxe")
	b.wantFlags("IPMI's, taken", noFlags)
	b.wantOverride("Redfish's, never written", "Disabled Hdd UEFI")
	b.wantNext("Redfish's, never written", "Boot000A")
	b.patches(`"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"UefiBootNext","BootNext":"Boot000B",` +
		`"BootOrder":["Boot000B","Boot000A"]`)
	b.wantOverride("Redfish's, written", "Continuous UefiBootNext UEFI")
	b.wantNext("Redfish's, written", "Boot000B")
	if got := b.shows("BootOrder"); got != `["Boot000B","Boot000A"]` {
		t.Errorf("Redfish shows the boot order %s", got)
	}
	b.wantFlags("IPMI's, Redfish's written", noFlags)
	b.restarts()
	b.wantTaken("Pxe")
	b.wantOverride("Redfish's, after a boot", "Continuous UefiBootNext UEFI")
	b.c.FactoryDefault()
	b.wantOverride("Redfish's, at the factory defaults", "Disabled Hdd UEFI")
	b.wantNext("Redfish's, at the factory defaults", "Boot000A")
}

// Flags that are not valid persist no more than others do: each boot leaves them alone, and the device that they gave is the
// one that valid flags of a device without a word then arm. A boot that took flags leaves none for those to arm.
func TestBootNotValid(t *testing.T) {
	b := bootOf(t, bootWorld{store: lastingOne})
	b.sets(ipmitable.BootFlags{Persistent: true, EFI: true, Device: 1})
	b.wantFlags("not valid", notValid(pxeOnce))
	b.wantOverride("not valid", "Disabled Pxe UEFI")
	b.restarts()
	b.wantTaken("")
	safeMode := ipmitable.BootFlags{Valid: true, EFI: true, Device: 3}
	b.sets(safeMode)
	b.wantOverride("after a boot that left the flags alone", "Once Pxe UEFI")
	b.restarts()
	b.wantTaken("Pxe")
	b.sets(safeMode)
	b.wantOverride("after a boot that took them", "Once None UEFI")
}

// A factory default takes the override away, whichever surface set it and whether or not IPMI's flags expire. The mode stays,
// as it is the host's too.
func TestBootFactory(t *testing.T) {
	for _, c := range []struct {
		name    string
		world   bootWorld
		sets    func(b *booter)
		redfish string
	}{
		{"flags that never expire", bootWorld{store: lastingOne}, func(b *booter) {
			b.sets(ipmitable.BootFlags{Valid: true, Persistent: true, EFI: true, Device: 1})
		}, "Disabled None UEFI"},
		{"flags that expire, once a boot has begun", bootWorld{}, func(b *booter) { b.sets(pxeOnce); b.controls(chassisReset) },
			"Disabled None UEFI"},
		{"a CMOS clear alone", bootWorld{}, func(b *booter) { b.sets(asking(noFlags, true, 0)) }, "Disabled None UEFI"},
		{"an override of Redfish's", bootWorld{}, func(b *booter) { b.overrides("Continuous", "Hdd", "Legacy") },
			"Disabled None Legacy"},
		{"two stores", bootWorld{store: redfishTaken}, func(b *booter) { b.sets(pxeOnce); b.overrides("Once", "Hdd", "UEFI") },
			"Disabled None UEFI"},
		{"a controller without IPMI", bootWorld{noIPMI: true}, func(b *booter) { b.overrides("Once", "Pxe", "UEFI") },
			"Disabled None UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, c.world)
			c.sets(b)
			b.c.FactoryDefault()
			b.wantOverride("at its factory defaults", c.redfish)
			if got := b.flags(); got.Valid || got.Device != 0 || got.More != (ipmitable.BootMore{}) {
				t.Errorf("at its factory defaults the flags are %+v", got)
			}
			b.restarts()
			b.wantTaken("")
		})
	}
	t.Run("a desync that is armed loses the next write, and not the default", func(t *testing.T) {
		b := bootOf(t, bootWorld{desync: outOfStep("dropped", "")})
		b.overrides("Once", "Pxe", "UEFI")
		b.arms()
		b.c.FactoryDefault()
		b.wantOverride("at the factory defaults", "Disabled None UEFI")
		b.overrides("Once", "Pxe", "UEFI")
		b.wantOverride("as the desync loses the next write", "Disabled None UEFI")
	})
}

// What a desync has the controller believe of an override goes as a boot takes the one that stands, but for an enablement that
// it believes in.
func TestBootTakenDesynced(t *testing.T) {
	for _, c := range []struct {
		name, reports, body, then, after string
	}{
		{"another target", "asked", `"BootSourceOverrideTarget":"Hdd"`, "Once Hdd UEFI", "Disabled None UEFI"},
		{"another next boot", "asked", `"BootNext":"Boot000A"`, "Once UefiBootNext UEFI", "Disabled None UEFI"},
		{"one that is disabled", "asked", `"BootSourceOverrideEnabled":"Disabled"`, "Disabled UefiBootNext UEFI",
			"Disabled UefiBootNext UEFI"},
		{"a target that is not reported", "", `"BootSourceOverrideTarget":"Hdd"`, "Once UefiBootNext UEFI",
			"Disabled None UEFI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootOf(t, bootWorld{noIPMI: true, desync: outOfStep(platform.DesyncDropped, c.reports)})
			b.patches(`"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"UefiBootNext",` +
				`"BootSourceOverrideMode":"UEFI","BootNext":"Boot000B"`)
			b.arms()
			b.patches(c.body)
			b.wantOverride("as the desync loses the write", c.then)
			b.restarts()
			b.wantTaken("UefiBootNext")
			b.wantOverride("after the boot", c.after)
			b.wantNext("after the boot", "null")
			b.patches(`"BootSourceOverrideEnabled":"Once"`)
			b.wantOverride("enabled again", strings.Replace(c.after, "Disabled", "Once", 1))
			b.wantNext("enabled again", "null")
		})
	}
}

// The flags are the override that a settings resource alone takes: a write of either shows on both, a write there ends the
// countdown of flags, and the controller itself still takes the override away.
func TestBootAtSettings(t *testing.T) {
	const disk = `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Hdd"}}`
	b := bootOf(t, bootWorld{settings: true})
	want := func(what, enabled, target string) {
		t.Helper()
		b.wantOverride(what, enabled+" "+target+" UEFI")
		if got := b.settings(); got != enabled+" "+target {
			t.Errorf("%s: the settings show the override %s, want %s %s", what, got, enabled, target)
		}
	}
	b.sets(pxeOnce)
	want("set over IPMI", "Once", "Pxe")
	b.sends("PATCH", bootSettings, disk)
	b.after(2 * time.Minute)
	want("set at the settings", "Once", "Hdd")
	b.wantFlags("set at the settings", diskOnce)
	b.restarts()
	b.wantTaken("Hdd")
	want("taken", "Disabled", "None")
	b.sends("PATCH", bootSettings, disk)
	b.c.FactoryDefault()
	want("at the factory defaults", "Disabled", "None")
}

// Where IPMI has the store that a boot takes, a write at the settings is of the one held aside, and what is beside the override
// in it is done all the same.
func TestBootAtSettingsAside(t *testing.T) {
	b := bootOf(t, bootWorld{store: ipmiTaken, settings: true})
	b.sets(pxeOnce)
	b.sends("PATCH", bootSettings, `{"Boot":{"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"Hdd",`+
		`"BootOrder":["Boot000B","Boot000A"]}}`)
	b.wantOverride("written", "Continuous Hdd UEFI")
	if got := b.settings(); got != "Continuous Hdd" {
		t.Errorf("the settings show the override %s", got)
	}
	b.wantFlags("IPMI's", pxeOnce)
	b.restarts()
	b.wantTaken("Pxe")
	if got := b.shows("BootOrder"); got != `["Boot000B","Boot000A"]` {
		t.Errorf("after the boot Redfish shows the boot order %s", got)
	}
}

// settings is the enablement and the target that the settings resource shows.
func (b *booter) settings() string {
	b.t.Helper()
	var body struct {
		Boot struct{ BootSourceOverrideEnabled, BootSourceOverrideTarget string }
	}
	testkit.Must(b.t, json.Unmarshal(b.sends("GET", bootSettings, "").Body, &body))
	return body.Boot.BootSourceOverrideEnabled + " " + body.Boot.BootSourceOverrideTarget
}
