// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/machines"
)

// The forms the update machine's set may state: two OEM actions of its system, and properties of the system.
const (
	oemReset   = "/redfish/v1/Systems/1/Actions/Oem/Vendor.Reset"
	oemMains   = "/redfish/v1/Systems/1/Actions/Oem/Vendor.Mains"
	oemSystem  = "/redfish/v1/Systems/1"
	cycleBody  = `{"ResetType":"MainsCycle"}`
	mainsPatch = `{"Oem":{"Vendor":{"Mains":"Cycle"}}}`
	mainsBody  = `{"Mains":"Cycle"}`
	postBody   = `{"PowerCycle":"Now"}`
)

// mappedMachine is the update machine with an OEM reset action and an OEM mains property on its system, and with its set
// stating acts as given: none where acts is empty.
func mappedMachine(t *testing.T, acts string, more ...machines.Change) *machines.M {
	t.Helper()
	changes := []machines.Change{
		machines.Replace("machines/update.yaml", "    allow: GET\n    build: ComputerSystem\n",
			"    allow: GET, PATCH, POST\n    build: ComputerSystem\n"),
		machines.Replace("machines/update.yaml", "      PowerState: \"On\"\n      Actions:\n",
			"      PowerState: \"On\"\n      Oem: {Vendor: {Mains: Steady}}\n      Actions:\n"+
				"        Oem:\n          \"#Vendor.Reset\": {target: "+oemReset+"}\n"+
				"          \"#Vendor.Mains\": {target: "+oemMains+"}\n"),
	}
	if acts != "" {
		changes = append(changes, machines.Replace(phasedSet, "  password-keeps-sessions: {}\n",
			"  password-keeps-sessions: {}\n  machine-acts:\n    acts:\n"+acts))
	}
	ms, err := machines.Of(machines.Crafted(t, append(changes, more...)...))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == "update" {
			return m
		}
	}
	t.Fatal("no update machine")
	return nil
}

// mapped are the forms of a set that maps to an AC cycle its OEM reset by POST and its mains property by PATCH, each by
// the method its path implies, and its OEM mains action by PATCH and a system property by POST, each by the method stated.
const mapped = "      - {path: " + oemReset + ", pointer: /ResetType, value: MainsCycle, act: ac-cycle}\n" +
	"      - {path: " + oemSystem + ", pointer: /Oem/Vendor/Mains, value: Cycle, act: ac-cycle}\n" +
	"      - {path: " + oemMains + ", pointer: /Mains, value: Cycle, act: ac-cycle, method: PATCH}\n" +
	"      - {path: " + oemSystem + ", pointer: /PowerCycle, value: Now, act: ac-cycle, method: POST}\n"

// machineState is what r's node's machine holds.
func machineState(t *testing.T, r *replay) map[machine.Key]machine.Value {
	t.Helper()
	var snap struct {
		Machine struct{ State map[machine.Key]machine.Value }
	}
	if err := json.Unmarshal([]byte(snapshotOf(t, r.n)), &snap); err != nil {
		t.Fatal(err)
	}
	return snap.Machine.State
}

// wantDarkForBoot fails unless r's node answers nothing until its BMC's boot ends, and then answers.
func wantDarkForBoot(t *testing.T, r *replay, boot time.Duration) {
	t.Helper()
	r.wantDropped(t, "GET", "/redfish/v1")
	r.clk.Advance(boot - 1)
	r.wantDropped(t, "GET", "/redfish/v1")
	r.clk.Advance(1)
	if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
		t.Errorf("a read once the boot is over = %d, want 200", got.Status)
	}
}

func TestMachineActs(t *testing.T) {
	t.Run("T-ACTION-002", func(t *testing.T) {
		t.Run("a mapped form does its act as the operator's AC cycle does", func(t *testing.T) {
			acCycles := machines.Replace(phasedSet, "PowerCycle: dc-cycle", "PowerCycle: ac-cycle")
			for _, c := range []struct{ name, method, path, body string }{
				{"an action", "POST", oemReset, cycleBody},
				{"a property", "PATCH", oemSystem, mainsPatch},
				{"an action by the PATCH stated", "PATCH", oemMains, mainsBody},
				{"a resource by the POST stated", "POST", oemSystem, postBody},
				{"a reset type", "POST", oemSystem + "/Actions/ComputerSystem.Reset", `{"ResetType":"PowerCycle"}`},
			} {
				t.Run(c.name, func(t *testing.T) {
					m := mappedMachine(t, mapped, acCycles)
					r, twin := firstModelled(t, m), firstModelled(t, m)
					before := machineState(t, r)
					if got := r.fetch(t, c.method, c.path, c.body); got.Status/100 != 2 {
						t.Fatalf("%s %s = %d %s, want it done", c.method, c.path, got.Status, got.Body)
					}
					adminWant(t, twin.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
					got, want := machineState(t, r), machineState(t, twin)
					if !maps.Equal(got, want) || maps.Equal(want, before) {
						t.Errorf("the machine holds %v after the %s, want %v as after the operator's AC cycle", got,
							c.method, want)
					}
					wantDarkForBoot(t, r, bootOf(t, m, answerer.BMC))
				})
			}
		})
		t.Run("a mapped property written another value is refused in the family's form, and nothing done", func(t *testing.T) {
			r := firstModelled(t, mappedMachine(t, mapped))
			before := machineState(t, r)
			got := r.fetch(t, "PATCH", oemSystem, `{"Oem":{"Vendor":{"Mains":"Other"}}}`)
			if got.Status != 400 {
				t.Errorf("a PATCH of another value = %d %s, want the family's 400", got.Status, got.Body)
			}
			if !maps.Equal(machineState(t, r), before) {
				t.Error("a PATCH refused changed the machine")
			}
		})
		t.Run("a form the set does not state is answered as on a set that states none, and nothing done", func(t *testing.T) {
			for _, c := range []struct{ name, method, path, body string }{
				{"the action by PATCH", "PATCH", oemReset, cycleBody},
				{"the property by POST", "POST", oemSystem, mainsPatch},
				{"the action stated by PATCH sent by POST", "POST", oemMains, mainsBody},
				{"the resource stated by POST sent by PATCH", "PATCH", oemSystem, postBody},
				{"the action stated by PATCH naming the value with more", "PATCH", oemMains, `{"Mains":"Cycle","Delay":1}`},
				{"the action naming another value", "POST", oemReset, `{"ResetType":"Other"}`},
				{"the action naming the value with more", "POST", oemReset, `{"ResetType":"MainsCycle","Delay":1}`},
			} {
				t.Run(c.name, func(t *testing.T) {
					r := firstModelled(t, mappedMachine(t, mapped))
					bare := firstModelled(t, mappedMachine(t, ""))
					before := machineState(t, r)
					got, want := r.fetch(t, c.method, c.path, c.body), bare.fetch(t, c.method, c.path, c.body)
					if got.Status/100 == 2 || got.Status != want.Status || string(got.Body) != string(want.Body) {
						t.Errorf("%s %s = %d %s, want %d %s as with none mapped", c.method, c.path, got.Status, got.Body,
							want.Status, want.Body)
					}
					if !maps.Equal(machineState(t, r), before) {
						t.Error("a form not mapped changed the machine")
					}
					if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
						t.Errorf("a read after = %d, want the controller up", got.Status)
					}
				})
			}
			t.Run("the mapped forms on a set stating none", func(t *testing.T) {
				bare := firstModelled(t, mappedMachine(t, ""))
				before := machineState(t, bare)
				for _, c := range []struct{ method, path, body string }{
					{"POST", oemReset, cycleBody},
					{"PATCH", oemSystem, mainsPatch},
				} {
					if got := bare.fetch(t, c.method, c.path, c.body); got.Status/100 == 2 {
						t.Errorf("%s with none mapped = %d, want it refused", c.method, got.Status)
					}
				}
				if !maps.Equal(machineState(t, bare), before) {
					t.Error("a form with none mapped changed the machine")
				}
			})
		})
		t.Run("an action its owner does not list, stated by PATCH, is answered as on a set that states none", func(t *testing.T) {
			unlisted := machines.Replace("machines/update.yaml", "          \"#Vendor.Mains\": {target: "+oemMains+"}\n", "")
			r := firstModelled(t, mappedMachine(t, mapped, unlisted))
			bare := firstModelled(t, mappedMachine(t, "", unlisted))
			before := machineState(t, r)
			got, want := r.fetch(t, "PATCH", oemMains, mainsBody), bare.fetch(t, "PATCH", oemMains, mainsBody)
			if got.Status != 404 || want.Status != 404 || string(got.Body) != string(want.Body) {
				t.Errorf("PATCH %s = %d %s, want %d %s as with none mapped, not found", oemMains, got.Status, got.Body,
					want.Status, want.Body)
			}
			if !maps.Equal(machineState(t, r), before) {
				t.Error("a form of an action not listed changed the machine")
			}
		})
		t.Run("a mapped form under the update's lock of writes is refused in the busy form, and nothing done",
			func(t *testing.T) {
				phases := machines.Replace(phasedSet, "    mismatch: unknown-image\n",
					"    mismatch: unknown-image\n    busy: busy\n    lock: [writes]\n"+
						"    phases:\n      verify: {for: 10s}\n      apply: {for: 90s}\n")
				busy := machines.Replace(phasedSet, "      bad-image: {now:", "      busy: {now: {status: 409, form: redfish, "+
					"messageId: ResourceInUse}}\n      bad-image: {now:")
				for _, c := range []struct{ method, path, body string }{
					{"POST", oemReset, cycleBody},
					{"PATCH", oemSystem, mainsPatch},
					{"PATCH", oemMains, mainsBody},
					{"POST", oemSystem, postBody},
				} {
					r := firstModelled(t, mappedMachine(t, mapped, phases, busy))
					pushImage(t, r, imageGood)
					r.clk.Advance(verifyTime)
					runOf(t, r, controller.RunRunning, controller.PhaseApply)
					before := machineState(t, r)
					if got := r.fetch(t, c.method, c.path, c.body); got.Status != 409 {
						t.Errorf("%s %s in the apply = %d %s, want the busy form's 409", c.method, c.path, got.Status, got.Body)
					}
					if !maps.Equal(machineState(t, r), before) {
						t.Errorf("%s %s refused changed the machine", c.method, c.path)
					}
				}
			})
		t.Run("a mapped form under lockdown or without the privilege is refused, and nothing done", func(t *testing.T) {
			for _, c := range []struct{ method, path, body string }{
				{"POST", oemReset, cycleBody},
				{"PATCH", oemSystem, mainsPatch},
				{"PATCH", oemMains, mainsBody},
				{"POST", oemSystem, postBody},
			} {
				r := firstModelled(t, mappedMachine(t, mapped))
				before := machineState(t, r)
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
				if got := r.fetch(t, c.method, c.path, c.body); got.Status/100 == 2 {
					t.Errorf("%s %s under lockdown = %d, want it refused", c.method, c.path, got.Status)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/unlock", `{"controller":"bmc"}`)
				reader := controller.Account{UserName: "act-reader", Password: "pw-reader-0123", RoleID: "ReadOnly"}
				if got := r.fetch(t, "POST", "/redfish/v1/AccountService/Accounts", `{"UserName":"act-reader",`+
					`"Password":"pw-reader-0123","RoleId":"ReadOnly","Enabled":true}`); got.Status/100 != 2 {
					t.Fatalf("an account create = %d %s", got.Status, got.Body)
				}
				r.account = reader
				if got := r.fetch(t, c.method, c.path, c.body); got.Status != 403 {
					t.Errorf("%s %s by a reader = %d, want 403", c.method, c.path, got.Status)
				}
				if !maps.Equal(machineState(t, r), before) {
					t.Errorf("%s %s refused changed the machine", c.method, c.path)
				}
			}
		})
	})
}
