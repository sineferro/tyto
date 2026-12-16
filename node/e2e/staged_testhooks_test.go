// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// withSettingsPart gives the stage platform a BIOS part whose image change reaches its settings, and a board apart from
// it, both flashed by the BMC and realised by a host reset; kept says the settings outlive the BIOS's image change.
func withSettingsPart(kept bool) []machines.Change {
	settings := "{part: bios, firmware: fw}"
	if kept {
		settings = "{part: bios, firmware: fw, kept: true}"
	}
	return []machines.Change{
		machines.Replace("platforms/stage/hardware.yaml", "computers:\n  host: {}\n", "computers:\n  host: {}\n"+
			"components:\n  bios: {kind: bios, firmware: [fw]}\n  board: {kind: board, firmware: [fw]}\n"+
			"firmwareRules:\n  bios.fw: {realisedBy: host-reset}\n  board.fw: {realisedBy: host-reset}\n"+
			"hosts:\n  host: {settings: "+settings+"}\n"),
		machines.Replace("platforms/stage/hardware.yaml", "  bmc: {power: host}\n",
			"  bmc: {power: host, flash: [bios, board]}\n"),
	}
}

// stagedAttributes are the stage machine's BIOS attributes with a number and a text beside its own, and with a registry
// of them captured where registry is set: an enumeration, a boolean, an integer of bounds and a read-only text.
func stagedAttributes(registry bool) []machines.Change {
	file := "machines/stage.yaml"
	attrs := "      Attributes: {BootMode: UEFI, BootMode@Redfish.AllowableValues: [UEFI, Hybrid], Quiet: true}\n"
	more := "      Attributes: {BootMode: UEFI, BootMode@Redfish.AllowableValues: [UEFI, Hybrid], Quiet: true, Cores: 8, " +
		"Label: Fixed, Count: 3, Flag: true, Secret: null, Free: x, Limit: null}\n"
	if !registry {
		return []machines.Change{machines.Replace(file, attrs, more)}
	}
	return []machines.Change{
		machines.Replace(file, attrs, "      AttributeRegistry: SynthBios.1.0.0\n"+more),
		machines.Replace(file, "  - path: /redfish/v1/Systems/1/Oem/Synthetic/PostCode\n", `  - path: /redfish/v1/Registries
    style: bmc
    allow: GET
    collection: {type: MessageRegistryFileCollection, name: Registries, members: [/redfish/v1/Registries/SynthBios.1.0.0]}
  - path: /redfish/v1/Registries/SynthBios.1.0.0
    style: bmc
    allow: GET
    build: MessageRegistryFile
    version: v1_1_3
    body:
      Name: BIOS Attribute Registry
      Registry: SynthBios.1.0.0
      Languages: [en]
      Location: [{Language: en, Uri: /redfish/v1/Systems/1/Bios/BiosRegistry}]
  - path: /redfish/v1/Systems/1/Bios/BiosRegistry
    style: bmc
    allow: GET
    build: AttributeRegistry
    version: v1_3_8
    body:
      Name: BIOS Attribute Registry
      Language: en
      RegistryVersion: 1.0.0
      OwningEntity: Synthetic
      RegistryEntries:
        Attributes:
          - {AttributeName: BootMode, Type: Enumeration, ReadOnly: false,
             Value: [{ValueName: UEFI}, {ValueName: Hybrid}, {ValueName: Legacy}]}
          - {AttributeName: Quiet, Type: Boolean, ReadOnly: false}
          - {AttributeName: Cores, Type: Integer, ReadOnly: false, LowerBound: 1, UpperBound: 16}
          - {AttributeName: Label, Type: String, ReadOnly: true}
          - {AttributeName: Count, Type: String}
          - {AttributeName: Flag, Type: Integer}
          - {AttributeName: Secret, Type: Password}
          - {AttributeName: Free, Type: Enumeration, Value: []}
          - {AttributeName: Limit, Type: Integer}
  - path: /redfish/v1/Systems/1/Oem/Synthetic/PostCode
`),
	}
}

// The message forms the stage set states for a failed apply.
const (
	applyFailed = "Synthetic.1.0.SettingsApplyFailed"
	applyOther  = "Synthetic.1.0.SettingsRejected"
)

// withApplyFailure has the stage set state the forms of a failed apply's message, leaving the settings object as
// settings says: kept or emptied.
func withApplyFailure(settings string) machines.Change {
	return machines.Replace("platforms/stage/controllers/bmc/L1.yaml", "applyOn: next-post}",
		"applyOn: next-post,\n    applyFailure: {messages: ["+applyFailed+", "+applyOther+"], settings: "+settings+"}}")
}

// applyFails arms a failed apply with the message named on the controller named, and gives the status.
func applyFails(t *testing.T, r *replay, ctl, message string) int {
	t.Helper()
	code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/apply-fails",
		`{"controller":"`+ctl+`","message":"`+message+`"}`)
	return code
}

// applyResults are the messages the current settings report for the last apply, as JSON; "null" for none.
func applyResults(t *testing.T, r *replay, m *machines.M) string {
	t.Helper()
	return pointed(t, r.fetch(t, "GET", m.System()+"/Bios").Body, "/@Redfish.Settings/Messages")
}

// restartedStaged stages BootMode Hybrid and restarts the host through its POST.
func restartedStaged(t *testing.T, r *replay, m *machines.M) {
	t.Helper()
	if code, body := staging(t, r, m, `"BootMode":"Hybrid"`); code/100 != 2 {
		t.Fatalf("PATCH the settings = %d %s", code, body)
	}
	resetTo(t, r, m, "ForceRestart")
	hourOn(t, r)
}

// unreadable has the registry the stage machine's settings name located where the capture holds nothing.
var unreadable = machines.Replace("machines/stage.yaml", "Uri: /redfish/v1/Systems/1/Bios/BiosRegistry}",
	"Uri: /redfish/v1/Systems/1/Bios/Elsewhere}")

// staging PATCHes the settings object with the attributes given and gives the answer's status and body.
func staging(t *testing.T, r *replay, m *machines.M, attrs string) (int, string) {
	t.Helper()
	got := r.fetch(t, "PATCH", m.System()+"/Bios/Settings", `{"Attributes":{`+attrs+`}}`)
	return got.Status, string(got.Body)
}

// divergenceKinds are the kinds of divergence the node's run validity lists.
func divergenceKinds(t *testing.T, r *replay) []string {
	t.Helper()
	var ds []struct{ Kind string }
	if raw, ok := statusBlock(t, r.n)["divergences"]; ok {
		testkit.Must(t, json.Unmarshal(raw, &ds))
	}
	var out []string
	for _, d := range ds {
		out = append(out, d.Kind)
	}
	return out
}

func TestStagedSettings(t *testing.T) {
	t.Parallel()
	t.Run("T-SETTING-001", func(t *testing.T) {
		for _, c := range []struct {
			name, part string
			kept       bool
			applied    bool // whether the staged value applies at the POST after the change
		}{
			{"kept across the image change", "bios", true, true},
			{"emptied by the image change where nothing says kept", "bios", false, false},
			{"left by another part's image change", "board", false, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				r, m := hostServed(t, "stage", withSettingsPart(c.kept)...)
				if code, body := staging(t, r, m, `"BootMode":"Hybrid"`); code/100 != 2 {
					t.Fatalf("PATCH the settings = %d %s", code, body)
				}
				operated(t, r.n, "firmware", `{"component":"`+c.part+`","firmware":"fw","slot":"pending","version":"2.0"}`)
				resetTo(t, r, m, "ForceRestart")
				hourOn(t, r)
				current, staged := biosAt(t, r, m, false, "BootMode"), biosAt(t, r, m, true, "BootMode")
				listed := strings.Contains(strings.Join(divergenceKinds(t, r), " "), "settings-emptied")
				if c.applied && (current != `"Hybrid"` || staged != "null" || listed) {
					t.Errorf("after the change and its POST the setting is %s, the settings object holds %s and run "+
						"validity lists an emptying: %v; want the staged value applied, the object consumed and none listed",
						current, staged, listed)
				}
				if !c.applied && (current != `"UEFI"` || staged != "null" || !listed) {
					t.Errorf("after the change and its POST the setting is %s, the settings object holds %s and run "+
						"validity lists an emptying: %v; want the setting as it was, the object empty and the emptying listed",
						current, staged, listed)
				}
			})
		}
	})
	t.Run("T-FAULT-008", func(t *testing.T) {
		for _, c := range []struct {
			settings, staged string // what the set leaves the settings object as, and what it then holds
		}{{"kept", `"Hybrid"`}, {"emptied", "null"}} {
			t.Run(c.settings, func(t *testing.T) {
				r, m := hostServed(t, "stage", withApplyFailure(c.settings))
				if code := applyFails(t, r, "bmc", applyOther); code != 204 {
					t.Fatalf("arming a failed apply = %d, want 204", code)
				}
				restartedStaged(t, r, m)
				current, staged, shown := biosAt(t, r, m, false, "BootMode"), biosAt(t, r, m, true, "BootMode"),
					applyResults(t, r, m)
				if current != `"UEFI"` || staged != c.staged || !strings.Contains(shown, `"MessageId":"`+applyOther+`"`) ||
					strings.Contains(shown, applyFailed) {
					t.Errorf("after the failed apply the setting is %s, the settings object holds %s and the results %s; "+
						"want it unapplied, the object holding %s and the armed message alone", current, staged, shown,
						c.staged)
				}
				restartedStaged(t, r, m)
				if current, shown := biosAt(t, r, m, false, "BootMode"), applyResults(t, r, m); current != `"Hybrid"` ||
					shown != "null" {
					t.Errorf("the next apply, unarmed: the setting is %s and the results %s; want it applied and no "+
						"failure shown", current, shown)
				}
			})
		}
		t.Run("a failure disarmed changes nothing", func(t *testing.T) {
			r, m := hostServed(t, "stage", withApplyFailure("kept"))
			if code := applyFails(t, r, "bmc", applyFailed); code != 204 {
				t.Fatalf("arming a failed apply = %d, want 204", code)
			}
			clearHost(t, r, "settings-apply-fails")
			restartedStaged(t, r, m)
			if current, shown := biosAt(t, r, m, false, "BootMode"), applyResults(t, r, m); current != `"Hybrid"` ||
				shown != "null" {
				t.Errorf("after a disarmed failure the setting is %s and the results %s, want it applied", current, shown)
			}
		})
		t.Run("a failure armed or shown restores only into a set that states it", func(t *testing.T) {
			r, m := hostServed(t, "stage", withApplyFailure("emptied"))
			bare, _ := hostServed(t, "stage")
			if code := applyFails(t, r, "bmc", applyFailed); code != 204 {
				t.Fatalf("arming a failed apply = %d, want 204", code)
			}
			armedSnap := snapshotOf(t, r.n)
			restartedStaged(t, r, m)
			for what, snap := range map[string]string{"armed": armedSnap, "shown": snapshotOf(t, r.n)} {
				if code, body := adminSend(t, bare.n, "POST", "/admin/v1/restore", snap); code != 400 {
					t.Errorf("restoring a failure %s into a set that states none = %d %s, want 400", what, code, body)
				}
				if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
					t.Errorf("restoring a failure %s into its own set = %d %s, want 204", what, code, body)
				}
			}
		})
		t.Run("a message the set does not state, or a set that states none, arms nothing", func(t *testing.T) {
			r, m := hostServed(t, "stage", withApplyFailure("kept"))
			if code := applyFails(t, r, "bmc", "Synthetic.1.0.Unstated"); code != 400 {
				t.Errorf("arming an unstated message = %d, want 400", code)
			}
			if code := applyFails(t, r, "nosuch", applyFailed); code != 400 {
				t.Errorf("arming on no controller = %d, want 400", code)
			}
			bare, bm := hostServed(t, "stage")
			if code := applyFails(t, bare, "bmc", applyFailed); code != 400 {
				t.Errorf("arming on a set that states no failed apply = %d, want 400", code)
			}
			for _, served := range []struct {
				r *replay
				m *machines.M
			}{{r, m}, {bare, bm}} {
				restartedStaged(t, served.r, served.m)
				current, shown := biosAt(t, served.r, served.m, false, "BootMode"), applyResults(t, served.r, served.m)
				if current != `"Hybrid"` || shown != "null" {
					t.Errorf("after refused arming the setting is %s and the results %s, want it applied", current, shown)
				}
			}
		})
	})
	t.Run("T-SETTING-003", func(t *testing.T) {
		judged := func(t *testing.T, registry bool) (*replay, *machines.M) {
			t.Helper()
			changes := stagedAttributes(registry)
			return modelServed(t, levelRig(t, "stage", changes...)), machines.Named(t, "stage")
		}
		r, m := judged(t, true)
		const notWritable, typeError, notInList = "PropertyNotWritable", "PropertyValueTypeError", "PropertyValueNotInList"
		for _, c := range []struct{ what, attrs, name, form string }{
			{"one the registry marks read-only", `"Label":"Other"`, "Label", notWritable},
			{"one of the wrong type", `"Quiet":"maybe"`, "Quiet", typeError},
			{"an integer past its upper bound", `"Cores":17`, "Cores", notInList},
			{"an integer under its lower bound", `"Cores":0`, "Cores", notInList},
			{"an enumeration outside its values", `"BootMode":"Nope"`, "BootMode", notInList},
			{"an unknown name", `"NoSuchAttribute":"x"`, "NoSuchAttribute", notWritable},
			{"a valid value beside a refused one", `"Cores":4,"BootMode":"Nope"`, "BootMode", notInList},
			{"text the registry takes, for an integer captured", `"Count":"abc"`, "Count", typeError},
			{"an integer the registry takes, for a boolean captured", `"Flag":5`, "Flag", typeError},
		} {
			if code, body := staging(t, r, m, c.attrs); code != 400 || messageID([]byte(body)) != c.form ||
				!strings.Contains(body, c.name) {
				t.Errorf("a write of %s = %d %s, want the family's 400 %s naming %s", c.what, code, body, c.form, c.name)
			}
		}
		if got := r.fetch(t, "PATCH", m.System()+"/Bios", `{"Attributes":{"Label":"Other"}}`); got.Status != 400 ||
			messageID(got.Body) != notWritable || !strings.Contains(string(got.Body), "Label") {
			t.Errorf("a write of a read-only attribute through the current settings = %d %s, want the family's 400 %s "+
				"naming Label", got.Status, got.Body, notWritable)
		}
		if got := pointed(t, r.fetch(t, "GET", m.System()+"/Bios/Settings").Body, "/Attributes"); got != "{}" {
			t.Errorf("refused writes staged %s, want nothing", got)
		}
		for _, attrs := range []string{`"BootMode":"Legacy"`, `"Cores":16`, `"Cores":1`, `"Quiet":false`, `"Free":"y"`,
			`"Secret":"hunter2"`, `"Limit":5`} {
			if code, body := staging(t, r, m, attrs); code/100 != 2 {
				t.Errorf("a write the registry allows, %s, = %d %s, want it staged", attrs, code, body)
			}
		}
		if got := biosAt(t, r, m, true, "Cores"); got != "1" {
			t.Errorf("the settings object holds Cores %s, want the last value staged, 1", got)
		}
		if body := r.fetch(t, "GET", m.System()+"/Bios/Settings").Body; strings.Contains(string(body), "hunter2") {
			t.Errorf("the settings object reads back a password: %s", body)
		}
		resetTo(t, r, m, "ForceRestart")
		hourOn(t, r)
		if got := biosAt(t, r, m, false, "Cores"); got != "1" {
			t.Fatalf("after the restart Cores reads %s, want the staged 1 applied", got)
		}
		if body := r.fetch(t, "GET", m.System()+"/Bios").Body; strings.Contains(string(body), "hunter2") {
			t.Errorf("the current settings read back a password: %s", body)
		}
		rows := listedRows(t, r.n)
		if row, standIn := rows["BIOS attribute registry"], rows["BIOS enumeration of Label"]; row[0] != "capture" ||
			standIn != [2]string{} {
			t.Errorf("run validity gives the BIOS attribute registry as %v and an enumeration of Label as %v, want "+
				"the registry from the capture and no stand-in for what it judges", row, standIn)
		}
		standIn, m := judged(t, false)
		for _, attrs := range []string{`"BootMode":"Nope"`, `"Cores":17`, `"Label":"Other"`} {
			if code, body := staging(t, standIn, m, attrs); code/100 != 2 {
				t.Errorf("with no registry %s = %d %s, want the stand-in to take it", attrs, code, body)
			}
		}
		if row := listedRows(t, standIn.n)["BIOS attribute registry"]; row[0] != "provisional" ||
			!strings.Contains(row[1], "none captured") {
			t.Errorf("with no registry run validity gives the BIOS attribute registry as %v, want the stand-in", row)
		}
		lost := modelServed(t, levelRig(t, "stage", append(stagedAttributes(true), unreadable)...))
		if row := listedRows(t, lost.n)["BIOS attribute registry"]; row[0] != "provisional" ||
			strings.Contains(row[1], "none captured") {
			t.Errorf("with a registry named and not read, run validity gives it as %v, want it said so", row)
		}
	})
}
