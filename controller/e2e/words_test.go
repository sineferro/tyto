// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// surface is each word of the machine's own vocabulary as the Redfish surface spells it, written here apart from
// the table it checks.
var surface = map[string]map[string]string{
	machine.PowerRegion:  {"off": "Off", "powering-on": "PoweringOn", "on": "On", "powering-off": "PoweringOff"},
	machine.BootEnabled:  {"once": "Once", "continuous": "Continuous", "disabled": "Disabled"},
	machine.BootProgress: {"none": "None"},
	machine.HealthRegion: {"ok": "OK", "warning": "Warning", "critical": "Critical"},
	machine.KeptHealth:   {"ok": "OK", "warning": "Warning", "critical": "Critical"},
}

func TestWordTable(t *testing.T) {
	t.Run("the table holds every word of the machine's lists, each spelt otherwise on the surface", func(t *testing.T) {
		for region, words := range map[string][]string{machine.PowerRegion: machine.PowerStates,
			machine.BootEnabled: machine.Enablements, machine.BootProgress: {machine.BootNone},
			machine.HealthRegion: machine.Healths, machine.KeptHealth: machine.Healths} {
			if len(surface[region]) != len(words) {
				t.Errorf("%s: %d words in the machine's list, %d spelt here", region, len(words), len(surface[region]))
			}
			for _, w := range words {
				k := machine.Region("host", region)
				got := controller.Rendered(k, w)
				if got != surface[region][w] || got == w {
					t.Errorf("Rendered(%s, %q) = %q, want %q", k, w, got, surface[region][w])
				}
				if back, err := controller.MachineWord(k, got); err != nil || back != w {
					t.Errorf("MachineWord(%s, %q) = %q, %v; want %q", k, got, back, err, w)
				}
				if err := controller.Own(k, w); err != nil {
					t.Errorf("Own(%s, %q) = %v, want the machine's word taken", k, w, err)
				}
			}
		}
	})
	t.Run("a component's power is mapped as a computer's is, and the node's is not", func(t *testing.T) {
		psu := machine.Region("psu1", machine.PowerRegion)
		if got := controller.Rendered(psu, machine.PowerOn); got != "On" {
			t.Errorf("a component's power renders %q, want On", got)
		}
		node := machine.Region(machine.Unit, machine.PowerRegion)
		for _, w := range machine.UnitStates {
			if got := controller.Rendered(node, w); got != w {
				t.Errorf("the node's %q renders %q, want it unmapped", w, got)
			}
			if got, err := controller.MachineWord(node, w); err != nil || got != w {
				t.Errorf("the node's %q is held %q, %v; want it unmapped", w, got, err)
			}
		}
	})
	t.Run("a word of a key the table does not map is unchanged both ways", func(t *testing.T) {
		for _, k := range []machine.Key{machine.Region("host", machine.BootTarget), machine.Region("host", machine.BootMode),
			machine.Setting("host", "Power"), machine.Quantity("psu1.out"), "k"} {
			for _, w := range []string{"None", "none", "On", "on", "Paused", ""} {
				got, err := controller.MachineWord(k, w)
				if controller.Rendered(k, w) != w || got != w || err != nil || controller.Own(k, w) != nil {
					t.Errorf("%s %q is changed or refused", k, w)
				}
			}
		}
	})
	t.Run("a boot progress that is neither none nor its form passes through", func(t *testing.T) {
		k := machine.Region("host", machine.BootProgress)
		const w = "SystemHardwareInitializationComplete"
		if got, err := controller.MachineWord(k, w); err != nil || got != w || controller.Rendered(k, w) != w {
			t.Errorf("%q is changed: held %q, %v", w, got, err)
		}
	})
}

func TestWordsRefused(t *testing.T) {
	const canary = "zq9canary"
	t.Run("a raw machine word arriving as a captured literal is refused", func(t *testing.T) {
		for region, words := range surface {
			for w := range words {
				k := machine.Region("host", region)
				if got, err := controller.MachineWord(k, w); !errors.Is(err, controller.ErrWord) || got != "" {
					t.Errorf("MachineWord(%s, %q) = %q, %v; want ErrWord", k, w, got, err)
				}
			}
		}
	})
	t.Run("a captured word with no machine word is refused, quoting none of it", func(t *testing.T) {
		for _, k := range []machine.Key{machine.Region("host", machine.PowerRegion),
			machine.Region("psu1", machine.PowerRegion), machine.Region("host", machine.BootEnabled)} {
			for _, w := range []string{"Paused", canary, "", "ON", "on "} {
				_, err := controller.MachineWord(k, w)
				if !errors.Is(err, controller.ErrWord) || strings.Contains(err.Error(), canary) {
					t.Errorf("MachineWord(%s, %q) = %v, want ErrWord quoting nothing", k, w, err)
				}
			}
		}
	})
	t.Run("the Redfish form of a machine word offered on the machine's side is refused", func(t *testing.T) {
		for region, words := range surface {
			for _, form := range words {
				k := machine.Region("host", region)
				if err := controller.Own(k, form); !errors.Is(err, controller.ErrWord) {
					t.Errorf("Own(%s, %q) = %v, want ErrWord", k, form, err)
				}
			}
		}
	})
}

// A power region at a text place shows the Redfish words as the machine walks them; boot progress none, and an
// enablement, are mapped; the node's power, a boot target and a word of no table are as the machine holds them.
func TestRenderWords(t *testing.T) {
	const body = `{"P":"x","C":"x","N":"x","E":"x","B":"x","T":"x","S":"x"}`
	bounds := []controller.BoundProperty{
		{Pointer: "/P", Key: machine.Region("host", machine.PowerRegion), Kind: controller.Text},
		{Pointer: "/C", Key: machine.Region("psu1", machine.PowerRegion), Kind: controller.Text},
		{Pointer: "/N", Key: machine.UnitPower, Kind: controller.Text},
		{Pointer: "/E", Key: machine.Region("host", machine.BootEnabled), Kind: controller.Text},
		{Pointer: "/B", Key: machine.Region("host", machine.BootProgress), Kind: controller.Text},
		{Pointer: "/T", Key: machine.Region("host", machine.BootTarget), Kind: controller.Text},
		{Pointer: "/S", Key: machine.Region("host", machine.BootMode), Kind: controller.Text},
	}
	shown := func(t *testing.T, power, enabled, progress string) string {
		t.Helper()
		vals := map[machine.Key]machine.Value{
			machine.Region("host", machine.PowerRegion): valid(power),
			machine.Region("psu1", machine.PowerRegion): valid(power),
			machine.UnitPower: valid(machine.Main),
			machine.Region("host", machine.BootEnabled):  valid(enabled),
			machine.Region("host", machine.BootProgress): valid(progress),
			machine.Region("host", machine.BootTarget):   valid("None"),
			machine.Region("host", machine.BootMode):     valid("UEFI"),
		}
		return staged(t, map[string]string{one: body}, map[string][]controller.BoundProperty{one: bounds}, vals).body(t, one)
	}
	for _, power := range machine.PowerStates {
		want := surface[machine.PowerRegion][power]
		got := shown(t, power, machine.Once, machine.BootNone)
		wantBody := fmt.Sprintf(`{"P":%q,"C":%q,"N":"main","E":"Once","B":"None","T":"None","S":"UEFI"}`, want, want)
		if got != wantBody {
			t.Errorf("power %q: %s, want %s", power, got, wantBody)
		}
	}
	for _, enabled := range machine.Enablements {
		if got := shown(t, machine.PowerOn, enabled, "Booted"); !strings.Contains(got, fmt.Sprintf(`"E":%q,"B":"Booted"`,
			surface[machine.BootEnabled][enabled])) {
			t.Errorf("enablement %q: %s", enabled, got)
		}
	}
	if got := shown(t, machine.PowerOn, machine.Once, "SystemHardwareInitializationComplete"); !strings.Contains(got,
		`"B":"SystemHardwareInitializationComplete"`) {
		t.Errorf("a boot progress word of no table: %s", got)
	}
}

func FuzzWords(f *testing.F) {
	for _, w := range []string{"", "On", "on", "Once", "once", "None", "none", "PoweringOff", "powering-off", "x"} {
		f.Add(w)
	}
	keys := []machine.Key{machine.Region("host", machine.PowerRegion), machine.Region("host", machine.BootEnabled),
		machine.Region("host", machine.BootProgress), machine.UnitPower, machine.Region("host", machine.BootTarget)}
	f.Fuzz(func(t *testing.T, w string) {
		for _, k := range keys {
			held, err := controller.MachineWord(k, w)
			if err != nil {
				if held != "" || !errors.Is(err, controller.ErrWord) {
					t.Fatalf("%s %q: refused with %q, %v", k, w, held, err)
				}
				continue
			}
			if controller.Rendered(k, held) != w && controller.Own(k, held) == nil {
				t.Fatalf("%s %q held %q rendered %q", k, w, held, controller.Rendered(k, held))
			}
		}
	})
}
