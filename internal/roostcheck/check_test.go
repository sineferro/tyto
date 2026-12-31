// SPDX-License-Identifier: BSD-3-Clause

package roostcheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// What a node refuses of a machine's start, the check of the roost refuses, naming the machine and the kind's words, and
// what it starts, the check takes: tyto's own roost, and each crafted one.
func TestCheckRoost(t *testing.T) {
	t.Parallel()
	t.Run("tyto's own roost is taken", func(t *testing.T) {
		if _, err := CheckRoost(t.Context(), machines.Own(t)); err != nil {
			t.Errorf("CheckRoost = %v", err)
		}
	})
	for _, c := range machines.ModelCases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			_, err := CheckRoost(t.Context(), machines.Crafted(t, c.Changes...))
			if c.Refusal == machines.Taken {
				if err != nil {
					t.Errorf("CheckRoost = %v, want the roost taken as a node takes it", err)
				}
				return
			}
			kind, _ := admission.KindOf(err)
			want := c.Refused() + " is refused: " + admission.Refuse(kind, nil).Error()
			if kind.String() != string(c.Refusal) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("CheckRoost = %v, want %q", err, want)
			}
		})
	}
}

// The check holds each place that a tree declares to every capture of it, and names the one that a capture does not bear out.
func TestCheckRoostPlacement(t *testing.T) {
	t.Parallel()
	const slot, active = "/redfish/v1/Chassis/Self#/Slot", "/redfish/v1/UpdateService/FirmwareInventory/Active#/Slot"
	check := func(places string) error {
		_, err := CheckRoost(t.Context(), machines.Crafted(t,
			machines.Replace("machines/levels.yaml", "Model: LEVELS-BOARD}", "Model: LEVELS-BOARD, Slot: 8, Index: 7}"),
			// At the first level alone.
			machines.Replace("machines/levels.yaml", "Version: IMG-ALPHA-STD-L1.bin}", "Version: IMG-ALPHA-STD-L1.bin, Slot: 8}"),
			machines.Write("platforms/levels/placement.yaml", "apiVersion: roost/v1\nkind: Placement\nentries:\n"+places)))
		return err
	}
	if err := check("  slot: {type: integer, min: 1, max: 27, at: [" + slot + "]}\n"); err != nil {
		t.Errorf("CheckRoost = %v, want the placement taken", err)
	}
	for places, want := range map[string]string{
		"  slot: {type: integer, min: 1, max: 27, at: [" + slot + ", " + active + "]}\n": "/entries/slot/at/1: " +
			placement.ErrAbsent.Error(),
		"  slot: {type: string, min: 1, max: 27, at: [" + slot + "]}\n": "/entries/slot/at/0: " + placement.ErrType.Error(),
		"  slot: {type: integer, min: 1, max: 27, at: [" + slot + ", /redfish/v1/Chassis/Self#/Index]}\n": "/entries/slot/" +
			"at/1: " + placement.ErrValue.Error(),
		"  power: {type: string, min: 1, max: 27, at: [/redfish/v1/Systems/Self#/PowerState]}\n": "/entries/power/at/0: " +
			placement.ErrBound.Error(),
	} {
		err := check(places)
		if !refusedAs(err, admission.KindModel) || !strings.HasSuffix(err.Error(), ": placement.yaml: "+want) {
			t.Errorf("CheckRoost = %v, want it to end in %q", err, want)
		}
	}
}

// A refusal quotes only the words of its kind and the words of a sentinel its cause is, never the cause's own.
func TestDescribe(t *testing.T) {
	t.Parallel()
	const canary = "zq9canary"
	const model = "the platform cannot model the capture"
	for name, c := range map[string]struct {
		ref  *admission.Refusal
		want string
	}{
		"the kind alone": {admission.Refuse(admission.KindModel, errors.New(canary)), "m.yaml is refused: " + model},
		"a sentinel the cause is": {admission.Refuse(admission.KindModel, fmt.Errorf("%s: %w", canary, machine.ErrUnreplaceable)),
			"m.yaml is refused: " + model + ": " + machine.ErrUnreplaceable.Error()},
		"the refusal's own place": {&admission.Refusal{Kind: admission.KindPlatform, Where: "platforms/p"},
			"platforms/p is refused: the platform tree does not load"},
		"an import's refusal, by its cause and place": {admission.Refuse(admission.KindCapture,
			fmt.Errorf("%s: %w", canary, &importer.Refusal{Cause: importer.ErrLine, Place: "requests.jsonl line 3"})),
			"m.yaml is refused: " + admission.Refuse(admission.KindCapture, nil).Error() + ": " + importer.ErrLine.Error() +
				", at requests.jsonl line 3"},
		"a platform's sentinel": {admission.Refuse(admission.KindPlatform, fmt.Errorf("%s: %w", canary, platform.ErrReference)),
			"m.yaml is refused: the platform tree does not load: " + platform.ErrReference.Error()},
		"a row of a set, not the step of the model": {admission.Refuse(admission.KindModel, &blueprint.ModelError{
			Step: "the step",
			Err:  &quantity.StatedError{Set: "bmc/L1", Row: 3, Err: fmt.Errorf("%s %w", canary, quantity.ErrWord)}}),
			"m.yaml is refused: " + model + ": row 3 of controllers/bmc/L1.yaml " + quantity.ErrWord.Error()},
		"a row of no index": {admission.Refuse(admission.KindModel, fmt.Errorf("%s %w", canary, quantity.ErrQuantity)),
			"m.yaml is refused: " + model + ": a row " + quantity.ErrQuantity.Error()},
		"rows over a bound together": {admission.Refuse(admission.KindModel, fmt.Errorf("%s %w", canary, binding.ErrTooLarge)),
			"m.yaml is refused: " + model + ": the stated rows are over a bound they are read within"},
		"rows over the bound on tries": {admission.Refuse(admission.KindModel, fmt.Errorf("%s %w %w", canary,
			quantity.ErrManyTries, binding.ErrTooLarge)), "m.yaml is refused: " + model + ": " + quantity.ErrManyTries.Error()},
		"rows over the bound on places": {admission.Refuse(admission.KindModel, fmt.Errorf("%s %w %w", canary,
			quantity.ErrManyPlaces, binding.ErrTooLarge)),
			"m.yaml is refused: " + model + ": " + quantity.ErrManyPlaces.Error()},
		"the step of the model where its cause is no sentinel": {admission.Refuse(admission.KindModel,
			&blueprint.ModelError{Step: "the step", Err: errors.New(canary)}), "m.yaml is refused: " + model + ": the step"},
		"the firmware that IPMI tells of": {admission.Refuse(admission.KindModel,
			&blueprint.ModelError{Step: "the step", Err: &blueprint.FirmwareError{Among: []string{"a.b", "a.c"}}}),
			"m.yaml is refused: " + model + ": /ipmi/firmware: left out, where it could be any of a.b, a.c"},
		"what a sensor of IPMI reads": {admission.Refuse(admission.KindModel,
			&blueprint.ModelError{Step: "the step", Err: &blueprint.ReadingError{Set: "bmc/L2", Record: 3, Key: "source",
				Err: errors.New("the reason")}}),
			"m.yaml is refused: " + model + ": controllers/bmc/L2.yaml: /ipmi/sdr/3/reading/source: the reason"},
		"what a FRU device of IPMI has": {admission.Refuse(admission.KindModel, &blueprint.ModelError{Step: "the step",
			Err: &blueprint.DeviceError{Set: "bmc/L2", Device: 2, Key: "board/serialNumber", Err: errors.New("the reason")}}),
			"m.yaml is refused: " + model + ": controllers/bmc/L2.yaml: /ipmi/fru/2/board/serialNumber: the reason"},
		"a parameter of the LAN": {admission.Refuse(admission.KindModel, &blueprint.ModelError{Step: "the step",
			Err: &blueprint.ParameterError{Set: "bmc/L2",
				LANError: &controller.LANError{Key: "mask", Err: controller.ErrLANPlace}}}),
			"m.yaml is refused: " + model + ": controllers/bmc/L2.yaml: /ipmi/lan/mask: " + controller.ErrLANPlace.Error()},
		"an OEM command of the family": {admission.Refuse(admission.KindModel, &blueprint.ModelError{Step: "the step",
			Err: &blueprint.CommandError{Family: "fam", OEMError: &controller.OEMError{Row: 3, Key: "write/at",
				Err: controller.ErrOEMSet}}}),
			"m.yaml is refused: " + model + ": families/fam.yaml: /ipmi/oem/value/3/write/at: " + controller.ErrOEMSet.Error()},
		"a family of no cipher suite to offer": {admission.Refuse(admission.KindModel, &blueprint.ModelError{Step: "the step",
			Err: &blueprint.SuitesError{Family: "fam"}}),
			"m.yaml is refused: " + model + ": families/fam.yaml: /ipmi/cipherSuites/value: no cipher suite that tyto serves"},
		"a sentinel, not the step of the model": {admission.Refuse(admission.KindModel,
			&blueprint.ModelError{Step: "the step", Err: machine.ErrNeverCleared}),
			"m.yaml is refused: " + model + ": " + machine.ErrNeverCleared.Error()},
	} {
		if got := c.ref.Describe("m.yaml", modelled); got != c.want || strings.Contains(got, canary) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	for _, place := range []error{controller.ErrLAN, controller.ErrChassis, controller.ErrIdentifyPlace,
		controller.ErrIdentifyValue, controller.ErrBootStore} {
		ref := admission.Refuse(admission.KindModel, &blueprint.ModelError{Step: "the step", Err: place})
		if got, want := ref.Describe("m.yaml", modelled), "m.yaml is refused: "+model+": "+place.Error(); got != want {
			t.Errorf("a place of IPMI's: %q, want %q", got, want)
		}
	}
	if got := admission.Refuse(admission.KindBundle, nil).Describe("", modelled); got !=
		"the tree has several bundles: name one" {
		t.Errorf("a refusal with no place: %q, want its words alone", got)
	}
}

// A capture that turns a switch on has the check take the machine so, which its default switches do not.
func TestCheckRoostReferenceVariant(t *testing.T) {
	t.Parallel()
	const system = "  - path: /redfish/v1/Systems/1/Bios\n"
	lean := []machines.Change{
		machines.Replace("machines/stage.yaml", "\nplatform: stage\n", "\nplatform: stage\nswitches: [lean]\n"),
		machines.Replace("machines/stage.yaml", system, system+"    when: [\"!lean\"]\n"),
	}
	t.Run("a variant a reference starts, which the node refuses, is refused", func(t *testing.T) {
		ref := machines.Replace("platforms/stage/controllers/bmc/L1.yaml", "captures: [{machine: stage}]",
			"captures: [{machine: stage, on: [lean]}]")
		_, err := CheckRoost(t.Context(), machines.Crafted(t, append(lean, ref)...))
		const want = "machines/stage.yaml is refused: the platform cannot model the capture"
		if !refusedAs(err, admission.KindModel) || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("CheckRoost = %v, want %q", err, want)
		}
	})
	t.Run("the same roost with the reference as it was is taken: only its default switches are checked", func(t *testing.T) {
		if _, err := CheckRoost(t.Context(), machines.Crafted(t, lean...)); err != nil {
			t.Errorf("CheckRoost = %v", err)
		}
	})
}

// An operator step is held to the operator API as a node serves it, for each machine that runs the scenario, and once for
// a scenario no machine runs: a step it refuses is refused with the file and the step, and nothing of the step's body.
// pastBound declares a list parameter of 64 KiB: two uses of it take a body past the bound of one as encoded.
var pastBound = "with: {l: [" + strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 1<<10)+", ", 64), ", ") + "]}\n"

// The acts that the scenario format names are acts of the operator API.
func TestNamedActs(t *testing.T) {
	for _, name := range []string{scenariofile.ActLevel, scenariofile.ActScheduleAdd, scenariofile.ActClockAdvance} {
		if !slices.ContainsFunc(operator.Acts(), func(a operator.Act) bool { return a.Name == name }) {
			t.Errorf("%s is no act of the operator API", name)
		}
	}
}

func TestCheckRoostActs(t *testing.T) {
	t.Parallel()
	const canary = "HUNTER2"
	const (
		words    = "the operator API does not take it: "
		noAct    = words + "it has no such act; a later release may"
		noBody   = words + "the act refuses the body; a later release may take it"
		noStatus = words + "the act never answers the status expected; a later release may"
		noEntry  = words + "the schedule refuses the act, the wait or the body; a later release may take it"
		tooLong  = words + "the body is past the bound of one"
	)
	scenario := func(steps string) []machines.Change {
		return []machines.Change{machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\nsteps:\n"+
			"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, save: [{name: s, answer: true}]}]}\n"+steps)}
	}
	const at = "scenarios/act.yaml step 1"
	step := func(act, body, status string) []machines.Change {
		if status != "" {
			status = ", expect: {status: " + status + "}"
		}
		return scenario("  - operator: {act: " + act + ", body: " + body + status + "}\n")
	}
	dormant := []machines.Change{
		machines.Write("families/lone.yaml",
			"apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\nroles: {lone: /redfish/v1/x}\n"),
		machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\nroles: [lone]\nsteps:\n"+
			"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"+
			"  - operator: {act: no-such-act, body: {a: "+canary+"}}\n"),
	}
	// Its member names are the act's, so only the bound refuses it.
	past := []machines.Change{machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\n"+
		"with: {a: "+strings.Repeat("a", 1<<10)+"}\nsteps:\n"+
		"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"+
		"  - operator: {act: machine-button, body: {computer: ["+strings.Repeat("\"{a}\", ", 70)+"]}}\n")}
	t.Run("T-MODEL-246", func(t *testing.T) {
		if k := kindScenario; k.Exit() != exit.Policy {
			t.Errorf("the kind exits %v, want %v", k.Exit(), exit.Policy)
		}
		for _, c := range []struct {
			name    string
			changes []machines.Change
			where   string // empty: taken
			why     string
		}{
			{"a body the act takes", step("clock-advance", "{by: 24h}", ""), "", ""},
			{"a body of a saved value with the members the act takes",
				step("machine-button", "{computer: \"{$s}\"}", ""), "", ""},
			{"a refusal the node makes, expected", step("machine-button", "{computer: nosuch}", "400"), "", ""},
			{"a conflict, expected", step("clock-advance", "{by: 1s}", "409"), "", ""},
			{"an act the API lacks", step("no-such-act", "{a: "+canary+"}", ""), at, noAct},
			{"a body the API refuses", step("clock-advance", "{by: 25h}", ""), at, noBody},
			{"a body the API refuses, though a 400 is expected", step("clock-advance", "{by: 25h}", "400"), at, noBody},
			{"a member emptied", step("machine-button", "{computer: \"\"}", ""), at, noBody},
			{"a status the API does not document", step("machine-button", "{computer: c}", "404"), at, noStatus},
			{"a status that is no answer of the act", step("machine-button", "{computer: c}", "201"), at, noStatus},
			{"a body of a saved value and a member the act does not take",
				step("machine-button", "{computer: \"{$s}\", "+canary+": 1}", ""), at, noBody},
			{"a body the machine's values alone take past its bound as encoded", past, at, tooLong},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				_, err := CheckRoost(t.Context(), machines.Crafted(t, c.changes...))
				if c.where == "" {
					if err != nil {
						t.Errorf("CheckRoost = %v, want the roost taken", err)
					}
					return
				}
				want := c.where + " is refused: " + c.why
				if !refusedAs(err, kindScenario) || err.Error() != want || strings.Contains(err.Error(), canary) {
					t.Errorf("CheckRoost = %v, want %q", err, want)
				}
			})
		}
	})
	t.Run("T-MODEL-443", func(t *testing.T) {
		entry := func(after, act, body string) []machines.Change {
			return []machines.Change{machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\n"+
				"needs: [reset]\nschedule:\n  - {after: 1m, act: machine-button, body: {computer: c}}\n  - {after: "+after+
				", act: "+act+", body: "+body+
				"}\nsteps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n")}
		}
		const sched = "scenarios/act.yaml schedule 1"
		for _, c := range []struct {
			name    string
			changes []machines.Change
			where   string // empty: taken
			why     string
		}{
			{"an entry of an act and a body the API takes", entry("0s", "machine-button", "{computer: c}"), "", ""},
			{"the longest wait", entry("720h", "machine-button", "{computer: c}"), "", ""},
			{"an act the API lacks", entry("1m", "no-such-act", "{a: "+canary+"}"), sched, noAct},
			{"a body the API refuses", entry("1m", "machine-button", "{computer: \"\"}"), sched, noEntry},
			{"a member the act does not take", entry("1m", "machine-button", "{computer: c, "+canary+": 1}"), sched, noEntry},
			{"a wait past the bound", entry("720h0m1s", "machine-button", "{computer: c}"), sched, noEntry},
			{"an advance of the clock", entry("1m", "clock-advance", "{by: 1s}"), sched, noEntry},
			{"an entry added",
				entry("1m", "schedule-add", "{after: 1m, act: machine-button, body: {computer: c}}"), sched, noEntry},
			{"an entry cleared", entry("1m", "schedule-clear", "{all: true}"), sched, noEntry},
			{"a body over 4 KiB", entry("1m", "machine-button", "{computer: "+strings.Repeat("c", 5<<10)+"}"), sched, noEntry},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				_, err := CheckRoost(t.Context(), machines.Crafted(t, c.changes...))
				if c.where == "" {
					if err != nil {
						t.Errorf("CheckRoost = %v, want the roost taken", err)
					}
					return
				}
				want := c.where + " is refused: " + c.why
				if !refusedAs(err, kindScenario) || err.Error() != want || strings.Contains(err.Error(), canary) {
					t.Errorf("CheckRoost = %v, want %q", err, want)
				}
			})
		}
		for name, e := range map[string]struct{ entry, why string }{
			"an act the API lacks":    {"act: no-such-act, body: {a: \"{lone}\"}", noAct},
			"an advance of the clock": {"act: clock-advance, body: {by: 1s}", noEntry},
			"a wait past the bound":   {"after: 721h, act: machine-button, body: {computer: \"{lone}\"}", noEntry},
		} {
			t.Run("an entry of a scenario no machine runs, with a role in its body: "+name, func(t *testing.T) {
				if !strings.Contains(e.entry, "after") {
					e.entry = "after: 1m, " + e.entry
				}
				dir := machines.Crafted(t, machines.Write("families/lone.yaml",
					"apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\nroles: {lone: /redfish/v1/x}\n"),
					machines.Write("scenarios/act.yaml",
						"apiVersion: roost/v1\nkind: Scenario\nroles: [lone]\nschedule:\n  - {"+e.entry+"}\n"))
				if _, err := CheckRoost(t.Context(), dir); err == nil ||
					err.Error() != "scenarios/act.yaml schedule 0 is refused: "+e.why {
					t.Errorf("CheckRoost = %v, want the entry refused", err)
				}
			})
		}
		t.Run("an entry the machine's values take past the bound of a body is refused", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\n"+
				pastBound+"schedule:\n  - {after: 1m, act: machine-button, body: {computer: \"{l}\", other: \"{l}\"}}\n"))
			if _, err := CheckRoost(t.Context(), dir); err == nil ||
				err.Error() != "scenarios/act.yaml schedule 0 is refused: "+tooLong {
				t.Errorf("CheckRoost = %v, want the schedule refused", err)
			}
		})
		t.Run("a scenario of entries alone is checked", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Write("scenarios/act.yaml", "apiVersion: roost/v1\nkind: Scenario\nschedule:\n"+
				"  - {after: 1m, act: no-such-act, body: {a: 1}}\n"))
			if _, err := CheckRoost(t.Context(), dir); err == nil ||
				err.Error() != "scenarios/act.yaml schedule 0 is refused: "+noAct {
				t.Errorf("CheckRoost = %v, want the schedule refused", err)
			}
		})
	})
	t.Run("T-MODEL-248", func(t *testing.T) {
		if _, err := CheckRoost(t.Context(), machines.Crafted(t, dormant[:1]...)); err != nil {
			t.Fatalf("the roost with the family alone = %v", err)
		}
		_, err := CheckRoost(t.Context(), machines.Crafted(t, dormant...))
		if want := at + " is refused: " + noAct; !refusedAs(err, kindScenario) || err.Error() != want ||
			strings.Contains(err.Error(), canary) {
			t.Errorf("CheckRoost = %v, want a scenario no machine runs checked: %q", err, want)
		}
	})
}

// A recipe of an emulation file, at whatever level, and a command over IPMI that ask what tyto cannot do are refused at their
// place, though no start of the check emulates a controller.
func TestCheckRoostUnable(t *testing.T) {
	t.Parallel()
	const (
		recipe = "    machine: {type: m}\n    storage: [{as: flash, size: 1MiB}]\n    network: [{port: eth0, serves: true}]\n"
		clock  = "    i2c: [{bus: b, address: 0x51, kind: clock, chip: "
		levels = "platforms/levels/emulation/bmc.yaml"
		relay  = "platforms/relay/emulation/satellite.yaml"
		words  = " is refused: it asks what the simulator cannot do: "
		suite  = "/suite: a cipher suite that tyto does not serve"
	)
	emulation := func(file, recipes string) machines.Change {
		return machines.Write(file, "apiVersion: roost/v1\nkind: Emulation\nrecipes:\n"+recipes)
	}
	sent := func(step string) machines.Change {
		return machines.Write("scenarios/sent.yaml", "apiVersion: roost/v1\nkind: Scenario\nneeds: [ipmi]\nsteps:\n"+
			"  - ipmi: {login: admin, netFn: 6, command: 1}\n  - "+step+"\n")
	}
	both := func(second string) string {
		return "  - levels: [L1]\n" + recipe + clock + "nct3018y}]\n  - levels: [L2]\n" + recipe + clock + second + "}]\n"
	}
	for _, c := range []struct {
		name   string
		change machines.Change
		want   string // empty: taken
	}{
		{"chips that are played", emulation(levels, both("nct3018y")), ""},
		{"a chip that is not, at the second level", emulation(levels, both("ds1338")),
			levels + words + "/recipes/1/i2c/0/chip: a clock chip that tyto does not play"},
		{"another controller's recipe", emulation(relay, "  -"+recipe[3:]), ""},
		{"another controller's recipe with parts", emulation(relay, "  -"+recipe[3:]+clock+"nct3018y}]\n"),
			relay + words + "/recipes/0/i2c: parts that tyto plays on the BMC's board alone"},
		{"a command under a suite that is served", sent("ipmi: {login: admin, suite: 3, netFn: 6, command: 1}"), ""},
		{"a command under one that is not", sent("ipmi: {login: admin, suite: 4, netFn: 6, command: 1}"),
			"scenarios/sent.yaml" + words + "/steps/1/ipmi" + suite},
		{"a wait under one that is not",
			sent("wait: {polls: 1, ipmi: {login: admin, suite: 4, netFn: 6, command: 1}, expect: {code: 0}}"),
			"scenarios/sent.yaml" + words + "/steps/1/wait/ipmi" + suite},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := CheckRoost(t.Context(), machines.Crafted(t, c.change))
			switch {
			case c.want == "" && err != nil:
				t.Errorf("CheckRoost = %v, want the roost taken", err)
			case c.want != "" && (!refusedAs(err, blueprint.KindUnable) || err.Error() != c.want):
				t.Errorf("CheckRoost = %v, want %q", err, c.want)
			}
		})
	}
}

// A set that states none for the target after a one-time boot, where the capture lists no none, is remarked on by the
// check, and is taken, as is what a family states and no node serves; where the capture lists none, or the set keeps the
// target, nothing is said.
func TestCheckRoostRemarks(t *testing.T) {
	const (
		set     = "platforms/kept-target/controllers/bmc/L1.yaml"
		machine = "machines/kept-target.yaml"
		listed  = "[None, Pxe, Hdd, BiosSetup, UefiBootNext]"
		lacking = "[Pxe, Hdd, BiosSetup, UefiBootNext]"
		tree    = "platforms/kept-target/"
		watts   = "machines/gpu-node.yaml"
		hotSet  = "platforms/limits/controllers/bmc/L1.yaml"
		hotFrom = ", from machines/limits.yaml"
		remark  = " states targetAfterOnce none, which its capture's allowable targets lack, so the target stays"
	)
	stated := machines.Replace(set, "targetAfterOnce: keep", "targetAfterOnce: none")
	for _, c := range []struct {
		name    string
		changes []machines.Change
		want    []string
	}{
		{"none, where the capture lists no none", []machines.Change{stated, machines.Replace(machine, listed, lacking)},
			[]string{set + remark}},
		{"none, in the sets of two trees", append([]machines.Change{stated, machines.Replace(machine, listed, lacking)},
			twin(t, "kept-two", "none", listed, lacking)...),
			[]string{set + remark, strings.Replace(set, "kept-target", "kept-two", 1) + remark}},
		{"none, where the capture lists none", []machines.Change{stated}, nil},
		{"a cipher suite of the family's that no node serves", []machines.Change{machines.Replace("families/plain.yaml",
			"defaults:\n", "defaults:\n  ipmi: {cipherSuites: {value: [{id: 17}, {id: 4}], from: manual}}\n")},
			[]string{"families/plain.yaml states cipher suite 4 in its profile at /ipmi/cipherSuites/value/1/id, " +
				"which tyto does not serve, so the node does not offer it"}},
		{"settings kept of a resource that the capture shows to be read only", []machines.Change{machines.Replace(
			"machines/pair.yaml", "allow: GET, PATCH\n    build: Memory\n", "allow: GET\n    build: Memory\n")},
			[]string{"platforms/pair/controllers/near/L1.yaml has a client PATCH /redfish/v1/Systems/Near_0/Memory/Dimm_0, " +
				"whose capture gives an Allow without it, so that every PATCH of it is answered 405: add PATCH to the Allow of " +
				"the resource in the capture"}},
		{"a task message with no text", []machines.Change{machines.Replace("platforms/update/controllers/bmc/L1.yaml",
			"    task: {messages: {ImageVerificationFailed: {message: The image could not be verified.}}}\n", "")},
			[]string{"platforms/update/controllers/bmc/L1.yaml names the task message ImageVerificationFailed, and neither it " +
				"nor a registry of its capture gives a text for that with each of its places filled, so that a task shows it " +
				"with no Message: give its text in the set's task.messages"}},
		{"a part at work whose load says that it is idle", []machines.Change{machines.Replace(watts, "Reading: 70.0",
			"Reading: 385")},
			[]string{"platforms/gpu-node/hardware.yaml has parts that draw other watts in the capture than their loads give, " +
				"so they leave those once anything changes: have the loads start from what gives them, gpu5.load 0.50"}},
		{"a part that draws more than all", []machines.Change{machines.Replace(watts, "Reading: 70.0", "Reading: 900")},
			[]string{"platforms/gpu-node/hardware.yaml has parts that draw watts in the capture that no load gives them: gpu5"}},
		{"a part that draws a little more than its load gives", []machines.Change{machines.Replace(watts, "Reading: 70.0",
			"Reading: 130")}, nil},
		{"a hot part whose leakage gives the rest", []machines.Change{machines.Replace(watts, "Reading: 70.0", "Reading: 190"),
			machines.Replace("platforms/gpu-node/hardware.yaml", `"gpu{1..8}": {idle: 70,`,
				`"gpu{1..8}": {leaks: 6, leaksFrom: 20, idle: 70,`)}, nil},
		{"a part with no power, which draws nothing", []machines.Change{machines.Replace(watts, "Reading: 70.0", "Reading: 0"),
			machines.Replace(watts, "      PowerState: \"On\"", "      PowerState: \"Off\"")}, nil},
		{"healths that the alarms do not give, by the capture that shows them", []machines.Change{
			machines.Replace("machines/limits.yaml", "Name: GPU 1\n      ProcessorType: GPU\n      Status: {State: Enabled, "+
				"Health: OK}",
				"Name: GPU 1\n      ProcessorType: GPU\n      Status: {State: Enabled, Health: Critical}"),
			machines.Replace("machines/limits.yaml", "Reading: 61.0\n", "Reading: 95.0\n")},
			[]string{hotSet + " row 2 shows OK of host, which is Critical at the start by the health of gpu1, gpu2: a node " +
				"serves that" + hotFrom, hotSet + " row 3 shows Critical of gpu1, whose alarms give OK at the " +
				"start: a node keeps what is shown as a cause of its own" +
				hotFrom, hotSet + " row 4 shows OK of gpu2, which is Critical at the start by the alarm gpu-hot: a node " +
				"serves that" + hotFrom, hotSet + " row 6 shows OK of gpu2.temp0, which is Critical at the start by the " +
				"limits gpu-hot: a node serves that" + hotFrom}},
		{"a health that an alarm which is off would give", []machines.Change{
			machines.Replace("machines/limits.yaml", "Name: GPU 2\n      ProcessorType: GPU\n      Status: {State: Enabled, "+
				"Health: OK}", "Name: GPU 2\n      ProcessorType: GPU\n      Status: {State: Enabled, Health: Critical}"),
			machines.Replace("machines/limits.yaml", "Reading: 61.0\n", "Reading: 95.0\n"),
			machines.Replace("platforms/limits/hardware.yaml", "standing: true}]}", "standing: true}], enabled: false}")},
			[]string{hotSet + " row 4 shows Critical of gpu2, which is OK at the start by alarms that are off: a node serves " +
				"that" + hotFrom, hotSet + " row 6 shows OK of gpu2.temp0, which is Critical at the start by the " +
				"limits gpu-hot: a node serves that" + hotFrom}},
		{"alarms of parts that no computer has", []machines.Change{machines.Replace("platforms/limits/hardware.yaml",
			"  gpu2:\n    parent: host\n", "  gpu2:\n")},
			[]string{"platforms/limits/hardware.yaml has alarms of parts that its statechart puts below no computer, " +
				"so that the health-rollup of the computer never tells of them: gpu2"}},
		{"sensors with a health and nothing for one that reads nothing", []machines.Change{machines.Replace(
			"families/limited.yaml", `, state: UnavailableOffline}`, "}"), machines.Replace("platforms/gpu-node/topology.yaml",
			"family: limited", "family: plain"), machines.Replace(watts, "family: limited", "family: plain")},
			[]string{"platforms/gpu-node/controllers/bmc/L1.yaml shows the health that the limits of gpu1.temp0, gpu5.temp0 " +
				"give, and its family no form for a sensor that reads nothing, which keeps its captured reading and is OK: " +
				"state bodies.invalid in the family"}},
		{"keep, where the capture lists no none", []machines.Change{machines.Replace(machine, listed, lacking)}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			report, err := besides(CheckRoost(t.Context(), machines.Crafted(t, c.changes...)))
			if err != nil || !slices.Equal(report, c.want) {
				t.Errorf("CheckRoost = %q, %v; want %q and no error", report, err, c.want)
			}
		})
	}
}

// twin is the changes that add a copy of the kept-target machine and its tree, as name, its set stating targetAfterOnce
// as given and its capture listing what is given in place of listed.
func twin(t *testing.T, name, after, listed, lacking string) []machines.Change {
	t.Helper()
	var out []machines.Change
	for _, f := range []string{"machines/kept-target.yaml", "platforms/kept-target/topology.yaml",
		"platforms/kept-target/hardware.yaml", "platforms/kept-target/bundles/b1.yaml",
		"platforms/kept-target/controllers/bmc/L1.yaml"} {
		body, err := os.ReadFile(filepath.Join(machines.Own(t), f))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(body), "kept-target", name)
		text = strings.Replace(strings.Replace(text, "targetAfterOnce: keep", "targetAfterOnce: "+after, 1), listed, lacking, 1)
		out = append(out, machines.Write(strings.ReplaceAll(f, "kept-target", name), text))
	}
	return out
}
