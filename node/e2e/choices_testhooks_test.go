// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
)

// A client sets the mode of a card at its settings and reads it there at once. The mode is in effect after the last of its
// three resets, whatever becomes of the controller meanwhile, and the card's computer, which does not run in it, has power and
// boots nothing until the mode is taken back the same way.
func TestCardMode(t *testing.T) {
	t.Parallel()
	const (
		system, settings, mode = "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/Settings", "/Oem/Synthetic/Mode"
		reset, force           = system + "/Actions/ComputerSystem.Reset", system + "/Oem/Synthetic/Cycle"
		booted                 = `"SystemHardwareInitializationComplete"`
		restart, cycle         = `{"ResetType":"ForceRestart"}`, `{"ResetType":"PowerCycle"}`
		shutdown               = `{"ResetType":"GracefulShutdown"}`
	)
	r := firstModelled(t, machines.Named(t, "card"))
	send := func(method, path, body string, status int) {
		t.Helper()
		if got := r.Fetch(t, method, path, body); got.Status/100 != status {
			t.Fatalf("%s %s of %s = %d %s, want %dxx", method, path, body, got.Status, got.Body, status)
		}
		r.clk.Advance(time.Minute)
	}
	shows := func(when, active, staged, power, boot string) {
		t.Helper()
		for at, want := range map[[2]string]string{{system, mode}: active, {settings, mode}: staged,
			{system, "/PowerState"}: power, {system, "/BootProgress/LastState"}: boot} {
			if got := servedLiteral(t, r, at[0], at[1]); got != want {
				t.Errorf("%s %s#%s is %s, want %s", when, at[0], at[1], got, want)
			}
		}
	}
	shows("as captured", `"Smart"`, `"Smart"`, `"On"`, booted)
	tag := func() string {
		v, _ := wire.Get(r.Fetch(t, "GET", settings).Headers, "ETag")
		return v
	}
	captured := tag()
	send("PATCH", settings, `{"Oem":{"Synthetic":{"Mode":"Other"}}}`, 4)
	send("PATCH", settings, `{"Oem":{"Synthetic":{"Mode":"Plain"}}}`, 2)
	shows("once set", `"Smart"`, `"Plain"`, `"On"`, booted)
	if got := tag(); got == "" || captured == "" || got == captured {
		t.Errorf("the settings are tagged %q once the mode is set, and were %q; want another", got, captured)
	}
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
		t.Fatalf("a reset of the controller = %d %s", code, body)
	}
	r.clk.Advance(time.Minute)
	shows("after the controller's reset", `"Smart"`, `"Plain"`, `"On"`, booted)
	send("POST", reset, restart, 2)
	shows("after one reset", `"Smart"`, `"Plain"`, `"On"`, booted)
	send("POST", reset, shutdown, 2)
	power, state := servedLiteral(t, r, system, "/PowerState"), servedLiteral(t, r, system, "/Oem/Synthetic/State")
	if power != `"Off"` || state != `"Paused"` {
		t.Errorf("off, the computer's power is %s and its state %s, want Off and the card's own word", power, state)
	}
	send("POST", reset, restart, 2)
	shows("after a reset that wakes the computer", `"Smart"`, `"Plain"`, `"On"`, booted)
	send("POST", reset, cycle, 5) // the family's answer to what the machine refuses
	send("POST", force, `{"Force":true}`, 4)
	shows("after a cycle its guard keeps", `"Smart"`, `"Plain"`, `"On"`, booted)
	send("POST", force, "", 2)
	shows("after the last reset", `"Plain"`, `"Plain"`, `"On"`, `"None"`)
	if v := machineAt(t, r.n, statekey.Region("host", statekey.Halted)); v.Text != "card.mode.active" {
		t.Errorf("the computer is halted by %q, want the mode", v.Text)
	}
	send("PATCH", settings, `{"Oem":{"Synthetic":{"Mode":"Smart"}}}`, 2)
	send("POST", reset, restart, 2)
	send("POST", reset, restart, 2)
	shows("before the last reset back", `"Plain"`, `"Smart"`, `"On"`, `"None"`)
	send("POST", force, "{}", 2)
	shows("taken back", `"Smart"`, `"Smart"`, `"On"`, booted)
}

// The card's settings take the boot of its computer, with its mode where one PATCH has both, as one write: all of it, or none
// where a part is refused. An act that is done by itself is refused by the names of what conflicts. The boot takes the
// override, and leaves the settings with the mode alone.
func TestCardBoot(t *testing.T) {
	t.Parallel()
	const (
		system, settings = "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/Settings"
		once             = `"Boot":{"BootSourceOverrideTarget":"UefiHttp","BootSourceOverrideEnabled":"Once",` +
			`"BootSourceOverrideMode":"UEFI"}`
	)
	r := firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace("platforms/card/controllers/bmc/L1.yaml",
		"      - {path: \"{system}/Oem/Synthetic/Cycle\"", "      - {path: \"{system}/Settings\", "+
			"pointer: /Oem/Synthetic/Force, value: Now, act: restart}\n      - {path: \"{system}/Oem/Synthetic/Cycle\"")))
	body := func(path string) string { return string(r.Fetch(t, "GET", path).Body) }
	atSystem, atSettings := body(system), body(settings)
	for _, c := range []struct {
		name, path, body string
		status           int
		says             []string
	}{
		{"the system", system, "{" + once + "}", 405, nil},
		{"a target that the system does not list", settings, `{"Boot":{"BootSourceOverrideTarget":"Hdd"}}`, 400,
			[]string{"PropertyValueNotInList", "Boot/BootSourceOverrideTarget"}},
		{"a mode of the card's that there is not", settings, "{" + once + `,"Oem":{"Synthetic":{"Mode":"Other"}}}`, 400,
			[]string{"PropertyValueNotInList", "Oem/Synthetic/Mode"}},
		{"a property that nothing takes", settings, "{" + once + `,"Name":"Other"}`, 400,
			[]string{"PropertyNotWritable", `"Name"`}},
		{"an act done by itself", settings, "{" + once + `,"Oem":{"Synthetic":{"Force":"Now"}}}`, 400,
			[]string{"PropertyValueConflict", `"Oem/Synthetic/Force"`, `"Boot/BootSourceOverrideTarget"`}},
	} {
		got := r.Fetch(t, "PATCH", c.path, c.body)
		lacks := func(says string) bool { return !strings.Contains(string(got.Body), says) }
		if got.Status != c.status || slices.ContainsFunc(c.says, lacks) {
			t.Errorf("%s: PATCH = %d %s, want %d with %q", c.name, got.Status, got.Body, c.status, c.says)
		}
		if body(system) != atSystem || body(settings) != atSettings {
			t.Fatalf("%s: the PATCH was refused, and the card shows %s and %s", c.name, body(system), body(settings))
		}
	}
	if got := r.Fetch(t, "PATCH", settings, "{"+once+`,"Oem":{"Synthetic":{"Mode":"Plain"}}}`); got.Status/100 != 2 {
		t.Fatalf("PATCH = %d %s", got.Status, got.Body)
	}
	for _, path := range []string{system, settings} {
		for at, want := range map[string]string{"Target": `"UefiHttp"`, "Enabled": `"Once"`, "Mode": `"UEFI"`} {
			if got := servedLiteral(t, r, path, "/Boot/BootSourceOverride"+at); got != want {
				t.Errorf("the %s of the override at %s is %s, want %s", at, path, got, want)
			}
		}
	}
	if got := r.Fetch(t, "POST", system+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
		t.Fatalf("a restart = %d %s", got.Status, got.Body)
	}
	r.clk.Advance(time.Minute)
	if v := machineAt(t, r.n, statekey.Region("host", statekey.BootConsumed)); v.Text != "UefiHttp" {
		t.Errorf("the boot took %q, want the override", v.Text)
	}
	if got, want := body(settings), strings.Replace(atSettings, `"Smart"`, `"Plain"`, 1); got != want {
		t.Errorf("after the boot the settings are %s, want %s", got, want)
	}
}

// A node takes what a guard on a signal lets by from its first instant on, before any second of its clock has gone by.
func TestCardGuardAtStart(t *testing.T) {
	t.Parallel()
	const file, given = "platforms/card/hardware.yaml", `card.asserted: {from: "0"`
	for from, want := range map[string]int{"0": 5, "1": 2} {
		r := firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace(file, given,
			`card.asserted: {from: "`+from+`"`)))
		got := r.Fetch(t, "POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", `{"ResetType":"PowerCycle"}`)
		if got.Status/100 != want {
			t.Errorf("a power cycle with the signal at %s = %d %s, want %dxx", from, got.Status, got.Body, want)
		}
	}
}

// A node starts with the mode that its capture shows, and a snapshot's goes before that.
func TestCardStart(t *testing.T) {
	t.Parallel()
	const at = "/redfish/v1/Systems/1"
	const file = "machines/card.yaml"
	r := firstModelled(t, machines.CraftedNamed(t, "card",
		machines.Replace(file, "SystemHardwareInitializationComplete}\n      Oem: {Synthetic: {Mode: Smart,",
			"None}\n      Oem: {Synthetic: {Mode: Plain,"),
		machines.Replace(file, "Card Settings, Oem: {Synthetic: {Mode: Smart", "Card Settings, Oem: {Synthetic: {Mode: Plain")))
	halted := statekey.Region("host", statekey.Halted)
	starts := func(when, mode, by string) {
		t.Helper()
		if got := servedLiteral(t, r, at, "/Oem/Synthetic/Mode"); got != mode {
			t.Errorf("%s the mode is %s, want %s", when, got, mode)
		}
		if v := machineAt(t, r.n, halted); v.Text != by {
			t.Errorf("%s the computer is halted by %q, want %q", when, v.Text, by)
		}
	}
	starts("at the start", `"Plain"`, "card.mode.active")
	choose := func(mode string) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", at+"/Settings", `{"Oem":{"Synthetic":{"Mode":"`+mode+`"}}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		for range 3 {
			if got := r.Fetch(t, "POST", at+"/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
				t.Fatalf("a reset = %d %s", got.Status, got.Body)
			}
			r.clk.Advance(time.Minute)
		}
	}
	choose("Smart")
	starts("once taken back", `"Smart"`, "")
	snap := snapshotOf(t, r.n)
	choose("Plain")
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
		t.Fatalf("restore = %d %s", code, body)
	}
	starts("after a restore", `"Smart"`, "")
}

// A choice that the BMC takes out of step is answered as taken, and shown as the machine has it: never where it is dropped,
// and from its event where it is deferred.
func TestCardDesync(t *testing.T) {
	t.Parallel()
	const at = "/redfish/v1/Systems/1/Settings"
	for outcome, later := range map[string]string{"dropped": `"Smart"`, "deferred, until: dc-cycle": `"Plain"`} {
		r := firstModelled(t, machines.CraftedNamed(t, "card", machines.Replace("platforms/card/controllers/bmc/L1.yaml",
			"  reset: {}\n", "  reset: {}\n  desync: {effects: [{effect: choice, outcome: "+outcome+"}]}\n")))
		if code := armDesync(t, r, "choice"); code != 200 {
			t.Fatalf("%s: arm = %d", outcome, code)
		}
		if got := r.Fetch(t, "PATCH", at, `{"Oem":{"Synthetic":{"Mode":"Plain"}}}`); got.Status/100 != 2 {
			t.Fatalf("%s: PATCH = %d %s, want it answered as taken", outcome, got.Status, got.Body)
		}
		if got := servedLiteral(t, r, at, "/Oem/Synthetic/Mode"); got != `"Smart"` {
			t.Errorf("%s: the mode is %s at once, want it as it was", outcome, got)
		}
		if got := r.Fetch(t, "POST", "/redfish/v1/Systems/1/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
			t.Fatalf("%s: a reset = %d %s", outcome, got.Status, got.Body)
		}
		r.clk.Advance(time.Minute)
		if got := servedLiteral(t, r, at, "/Oem/Synthetic/Mode"); got != later {
			t.Errorf("%s: the mode is %s after the cycle, want %s", outcome, got, later)
		}
	}
}

// Two controllers that show one choice show it alike: what one takes the other reads, and only the one that flashes the part
// takes a write of it.
func TestChoiceOfTwoControllers(t *testing.T) {
	t.Parallel()
	const near, chassis, mode = "/redfish/v1/Systems/Near_0/Memory/Dimm_1", "/redfish/v1/Chassis/1", "/Oem/Synthetic/Mode"
	const hw, machine = "platforms/pair/hardware.yaml", "machines/pair.yaml"
	r := firstModelled(t, machines.CraftedNamed(t, "pair",
		machines.Replace(hw, "  farfw: ",
			"  card: {kind: card, choices: {mode: {values: [Smart, Plain], realisedBy: host-reset}}}\n  farfw: "),
		machines.Replace(hw, "flash: [nearfw]", "flash: [nearfw, card]"),
		machines.Replace(machine, "    allow: GET\n    build: Memory\n    version: v1_24_0\n    body: {Name: Dimm 1, ",
			"    allow: GET, PATCH\n    build: Memory\n    version: v1_24_0\n    body: {Name: Dimm 1, "),
		machines.Replace(machine, "CapacityMiB: 2048}\n  - path: /redfish/v1/Systems/Far_0\n",
			"CapacityMiB: 2048, Oem: {Synthetic: {Mode: Smart}}}\n  - path: /redfish/v1/Systems/Far_0\n"),
		machines.Replace(machine, "Model: SYN-CHASSIS-1", "Model: SYN-CHASSIS-1, Oem: {Synthetic: {Mode: Smart, Now: Smart}}"),
		machines.Replace("platforms/pair/controllers/near/L1.yaml", "capabilities:\n",
			"capabilities:\n  choices: {places: [{choice: card.mode, at: \""+near+"#"+mode+
				"\", pending: \""+near+"#"+mode+"\"}]}\n"),
		machines.Replace("platforms/pair/controllers/bmc/L1.yaml", "stated:\n", "stated:\n  - {at: \""+chassis+"#"+mode+
			"\", source: card.mode.pending}\n  - {at: \""+chassis+"#/Oem/Synthetic/Now\", source: card.mode.active}\n")))
	if got := r.Fetch(t, "PATCH", chassis, `{"Oem":{"Synthetic":{"Mode":"Plain"}}}`); got.Status/100 == 2 {
		t.Errorf("a PATCH at the controller that does not flash the card = %d, want it refused", got.Status)
	}
	for _, want := range []string{"Plain", "Smart"} {
		if got := r.Fetch(t, "PATCH", near, `{"Oem":{"Synthetic":{"Mode":"`+want+`"}}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		if a, b := servedLiteral(t, r, near, mode), servedLiteral(t, r, chassis, mode); a != `"`+want+`"` || b != a {
			t.Errorf("the controllers show %s and %s staged, want both %q", a, b, want)
		}
		if got := servedLiteral(t, r, chassis, "/Oem/Synthetic/Now"); got != `"Smart"` {
			t.Errorf("the mode in effect is %s, want the first", got)
		}
	}
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/machine/choose",
		`{"component":"card","choice":"mode","slot":"active","value":"Plain"}`); code != 204 {
		t.Fatalf("choose = %d %s", code, body)
	}
	for at, pointer := range map[string][]string{near: {mode}, chassis: {mode, "/Oem/Synthetic/Now"}} {
		for _, p := range pointer {
			if got := servedLiteral(t, r, at, p); got != `"Plain"` {
				t.Errorf("with Plain in effect and nothing staged %s#%s is %s", at, p, got)
			}
		}
	}
}

// A controller that the capture holds no answer of shows no choice, so what it would take keeps no node from starting.
func TestChoiceOfDarkController(t *testing.T) {
	t.Parallel()
	const hw, at = "platforms/pair/hardware.yaml", "/redfish/v1/Systems/Far_0/Memory/Dimm_3#/Oem/Synthetic/Mode"
	m := machines.CraftedNamed(t, "pair",
		machines.Replace(hw, "  farfw: ",
			"  card: {kind: card, choices: {mode: {values: [Smart, Plain], realisedBy: host-reset}}}\n  farfw: "),
		machines.Replace(hw, "flash: [farfw]", "flash: [farfw, card]"),
		machines.Replace("platforms/pair/controllers/far/L1.yaml", "stated:\n",
			"capabilities: {choices: {places: [{choice: card.mode, at: \""+at+"\"}]}}\nstated:\n"))
	r := modelServed(t, modelledCfg(t, m, "b2"))
	if v := machineAt(t, r.n, statekey.Slot("card", "mode", statekey.Active)); v.Text != "Smart" {
		t.Errorf("the mode starts at %q, want its first value", v.Text)
	}
}
