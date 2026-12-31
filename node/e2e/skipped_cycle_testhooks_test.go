// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

const (
	storedSet      = "platforms/stored/controllers/bmc/L1.yaml"
	storedHardware = "platforms/stored/hardware.yaml"
	storedEntries  = theManager + "/LogServices/System/Entries"
	exampleCycle   = theSystem + "/Oem/Example/Cycle"
	exampleOEM     = 0x20 // under the network function 32h, the cycle of a vendor's own
)

// fanGuarded is the stored machine with a guard on its DC cycle, that its fan is healthy, and a constraint, that a power supply
// is, whose controller does act for a cycle asked of it in any way there is. Its log has an entry for each way that this can go,
// one for the fan, and one for what a reset does.
func fanGuarded(act string, more ...machines.Change) []machines.Change {
	entry := func(name, on string) string {
		return "          " + name + ": {" + on + "entryType: Event, severity: OK, message: " + name + "}\n"
	}
	return append([]machines.Change{
		machines.Replace(storedHardware, "alarms:\n", "alarms:\n"+
			"  fan: {when: {key: fan1.health, is: critical}, log: [{in: system, entry: fan}]}\n"+
			"  restarted: {when: {key: host.resets}, log: [{in: system, entry: restarted}]}\n"),
		machines.Replace(storedHardware, "computers:\n  host: {}\n",
			"computers:\n  host: {}\ncomponents:\n  fan1: {kind: fan}\n  psu1: {kind: psu}\n"),
		machines.Replace(storedHardware, "  graph: {feed-a: []}\n", "  graph: {feed-a: [psu1]}\n"+
			"  constraints: {psu-min: {require: \"count(psu, healthy) >= 1\", for: dc-cycle}}\n"),
		machines.Replace(storedHardware, "    regions: [power, boot-progress]\n",
			"    regions: [power, boot-progress]\n    guards: {dc-cycle: \"mirror(fan1.health) == ok\"}\n"),
		machines.Replace(storedSet, "ForceRestart: restart, PowerCycle: dc-cycle}}\n",
			"ForceRestart: host-reset, PowerCycle: "+act+"}}\n  machine-acts:\n    acts:\n"+
				"      - {path: "+exampleCycle+", act: "+act+", method: POST, computer: host}\n"+
				"      - {path: "+theManager+", pointer: /Oem/Example/Host, value: Cycle, act: "+act+", computer: host}\n"),
		machines.Replace(storedSet, "        entries:\n", "        entries:\n"+entry("fan", "")+
			entry("restarted", "")+entry("cycled", "on: [{event: dc-cycle}], ")+entry("reset", "on: [{event: host-reset}], ")+
			entry("skipped", "on: [{event: dc-cycle-skipped}], ")),
		machines.Replace(storedSet, "        capacity: 4\n", "        capacity: 64\n"),
		machines.Replace(storedSet, "ipmi:\n", "ipmi:\n  control: {cycle: "+act+"}\n"),
		machines.Replace(storedMachine, "      Name: Manager\n", "      Name: Manager\n      Oem: {Example: {Host: Steady}}\n"),
		machines.Replace("families/plain.yaml", "  writes:\n", "  ipmi:\n    oem:\n      value: [{netFn: 0x32, command: "+
			strconv.Itoa(exampleOEM)+", level: operator, length: 0, act: "+act+"}]\n      from: manual\n  writes:\n"),
	}, more...)
}

// logOf is what the entries of the stored machine's log say, oldest first.
func logOf(t *testing.T, r *replay) []string { t.Helper(); return messagesAt(t, r, storedEntries) }

func messagesAt(t *testing.T, r *replay, entries string) (messages []string) {
	t.Helper()
	var log struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", entries).Body, &log))
	for _, m := range log.Members {
		var e struct{ Message string }
		testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", m.ID).Body, &e))
		messages = append(messages, e.Message)
	}
	return messages
}

func healthOf(t *testing.T, r *replay, part, health string) {
	t.Helper()
	operated(t, r.n, "condition", `{"component":"`+part+`","health":"`+health+`"}`)
}

// cyclers are the ways to ask a controller for a power cycle: each says whether the answer to it is that all is well.
func cyclers(l *lan, s *rmcptest.Session, r *replay) map[string]func(t *testing.T) bool {
	over := func(method, path, body string) func(*testing.T) bool {
		return func(t *testing.T) bool { return r.Fetch(t, method, path, body).Status/100 == 2 }
	}
	run := func(netFn, command uint8, data ...byte) func(*testing.T) bool {
		return func(t *testing.T) bool {
			_, err := s.Command(l.Ctx, netFn, command, data...)
			return err == nil
		}
	}
	return map[string]func(*testing.T) bool{
		"a Redfish reset":         over("POST", theSystem+"/Actions/ComputerSystem.Reset", `{"ResetType":"PowerCycle"}`),
		"an act by POST":          over("POST", exampleCycle, `{}`),
		"an act by PATCH":         over("PATCH", theManager, `{"Oem":{"Example":{"Host":"Cycle"}}}`),
		"a chassis control":       run(0, chassisControl, chassisCycle),
		"a vendor's IPMI command": run(0x32, exampleOEM),
	}
}

// However a client asks for it, a cycle that the guard alone keeps is answered as one that is done, does nothing and is logged as
// skipped; what else refuses a cycle refuses it, and one that nothing keeps is a cycle.
func TestSkippedCycle(t *testing.T) {
	t.Parallel()
	served := func(t *testing.T, act string) (*replay, map[string]func(*testing.T) bool) {
		r := modelServed(t, levelRig(t, "stored", fanGuarded(act)...))
		l := lanOf(t, r)
		return r, cyclers(l, l.As(replayAccount, ipmi.PrivilegeAdministrator), r)
	}
	for _, way := range slices.Sorted(maps.Keys(cyclers(&lan{}, nil, nil))) {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			r, ways := served(t, "dc-cycle-or-skip")
			asks := func(what string, done, changes bool, log ...string) {
				t.Helper()
				before := r.n.Machine().View().Seq()
				if got := ways[way](t); got != done {
					t.Errorf("%s the cycle is answered as done: %v, want %v", what, got, done)
				}
				if got := logOf(t, r); !slices.Equal(got, log) {
					t.Errorf("%s the log is %q, want %q", what, got, log)
				}
				advancedBy(t, r.n, "30s")
				if got := r.n.Machine().View().Seq() != before; got != changes || powerState(t, r) != "On" {
					t.Errorf("%s the cycle changed the machine: %v, want %v, and the host on at the end", what, got, changes)
				}
			}
			healthOf(t, r, "fan1", "critical")
			asks("with the fan failed", true, false, "fan", "skipped")
			healthOf(t, r, "psu1", "critical")
			asks("with the power supply failed too", false, false, "fan", "skipped")
			healthOf(t, r, "psu1", "ok")
			healthOf(t, r, "fan1", "ok")
			asks("with all well", true, true, "fan", "skipped", "cycled", "restarted")
		})
		t.Run(way+", of a controller that refuses it", func(t *testing.T) {
			t.Parallel()
			r, ways := served(t, "dc-cycle")
			healthOf(t, r, "fan1", "critical")
			if ways[way](t) {
				t.Error("a cycle that the guard keeps is answered as done")
			}
			if got := logOf(t, r); !slices.Equal(got, []string{"fan"}) {
				t.Errorf("the log is %q, want the fan alone", got)
			}
		})
	}
}

// The log has the resets that a client asked for, once each, as they begin.
func TestAskedResetsLogged(t *testing.T) {
	t.Parallel()
	const cycles, resets, off = "PowerCycle", "ForceRestart", "ForceOff"
	starts := machines.Replace(storedHardware, "statechart:\n",
		"hosts:\n  host: {resetWhenOff: start, powerTime: 1m}\nstatechart:\n")
	served := func(t *testing.T, act string, more ...machines.Change) *replay {
		r := modelServed(t, levelRig(t, "stored", fanGuarded(act, more...)...))
		healthOf(t, r, "fan1", "ok") // which the capture does not say, and the guard reads
		return r
	}
	for name, c := range map[string]struct {
		more []machines.Change
		off  bool // the host is, as they are asked for
		asks []string
		want []string
	}{
		"a host reset": {nil, false, []string{resets}, []string{"reset", "restarted"}},
		"a forced cycle": {[]machines.Change{machines.Replace(storedSet, "PowerCycle: dc-cycle", "PowerCycle: dc-cycle-forced")},
			false, []string{cycles}, []string{"cycled", "restarted"}},
		"none of a host that stays off": {nil, true, []string{cycles, resets}, nil},
		"one that turns the host on, and none asked for again meanwhile": {[]machines.Change{starts}, true,
			[]string{cycles, resets, cycles}, []string{"cycled"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := served(t, "dc-cycle", c.more...)
			if c.off {
				resetAs(t, r, off)
				advancedBy(t, r.n, "2m")
			}
			before := len(logOf(t, r))
			for _, kind := range c.asks {
				resetAs(t, r, kind)
			}
			if got := logOf(t, r)[before:]; !slices.Equal(got, c.want) {
				t.Errorf("the log goes on with %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a cycle that a desync keeps from the machine, which the controller believes done", func(t *testing.T) {
		t.Parallel()
		r := served(t, "dc-cycle-or-skip", machines.Replace(storedSet, "  machine-acts:\n",
			"  desync: {effects: [{effect: power-cycle, outcome: deferred, until: host-reset}]}\n  machine-acts:\n"))
		adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-cycle","count":1}`)
		resetAs(t, r, cycles)
		if got := logOf(t, r); !slices.Equal(got, []string{"cycled"}) {
			t.Errorf("the log is %q, want the cycle alone", got)
		}
		operated(t, r.n, "reset-button", `{"computer":"host"}`)
		if got, want := logOf(t, r), []string{"cycled", "restarted", "restarted"}; !slices.Equal(got, want) {
			t.Errorf("once it lands, at a reset of the operator's, the log is %q, want %q", got, want)
		}
	})
	t.Run("none that the controller makes by itself after an update", func(t *testing.T) {
		t.Parallel()
		const set = "platforms/uplevels/controllers/bmc/L1.yaml"
		r := modelServed(t, levelRig(t, "uplevels", machines.Replace(set, "    mismatch: unknown-image\n",
			"    mismatch: unknown-image\n    phases: {activate: {resets: [host-reset]}}\n"),
			machines.Replace(set, "          note: {", "          reset: {on: [{event: host-reset}, {event: dc-cycle}], "+
				"entryType: Event, severity: OK, message: asked}\n          note: {")))
		before := machineAt(t, r.n, statekey.Region("host", statekey.Resets))
		if got := pushImage(t, r, imageGood); got.Status/100 != 2 {
			t.Fatalf("push = %d", got.Status)
		}
		advancedBy(t, r.n, "1h")
		if got := machineAt(t, r.n, statekey.Region("host", statekey.Resets)); got == before {
			t.Fatal("the update reset nothing")
		}
		log := messagesAt(t, r, "/redfish/v1/Systems/Self/LogServices/Log1/Entries")
		if len(log) == 0 || slices.Contains(log, "asked") {
			t.Errorf("the log is %q, want no reset that a client asked for", log)
		}
	})
}
