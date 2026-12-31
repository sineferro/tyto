// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// TestResetReachesTheMachine pins that a controller's own reset is the machine's BMC reset for that controller, so
// firmware that a BMC reset realises activates on it, and that what is no reset of the controller issues none.
func TestResetReachesTheMachine(t *testing.T) {
	for _, c := range []struct {
		what string
		do   func(w *wrig)
	}{
		{"an operator's reset", func(w *wrig) { w.sim.Reset() }},
		{"an operator's factory default", func(w *wrig) { w.sim.FactoryDefault() }},
		{"the manager's reset action", func(w *wrig) {
			w.wantDone("the manager reset", w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`))
		}},
	} {
		t.Run(c.what+" is the controller's BMC reset", func(t *testing.T) {
			for _, f := range families {
				w := writeRigOn(t, f, tagged(), managing(t, managerAt))
				w.wantNoCommand("before")
				c.do(w)
				w.wantCommands(c.what, ownReset)
			}
		})
	}
	t.Run("a refused manager reset, a lockdown and a host reset issue no BMC reset", func(t *testing.T) {
		for _, f := range families {
			w := writeRigOn(t, f, tagged(), managing(t, managerAt))
			w.sim.Lockdown(true)
			w.sim.Lockdown(false)
			w.wantRefusal("a type no restart", w.write("POST", managerResetAt, `{"ResetType":"ForceOff"}`),
				f.forms.Unsupported)
			w.wantDone("a host reset", w.write("POST", reset1, resetBody("ForceRestart")))
			w.wantCommands("the host reset alone", machine.Reset{Target: "host", Class: machine.HostReset})
		}
	})
	t.Run("a controller that judges no writes has no identity to reset by", func(t *testing.T) {
		w := writeRigOn(t, families[0], tagged())
		sim, err := controller.New(tagged(), direct, w.m, w.clk)
		if err != nil {
			t.Fatal(err)
		}
		sim.Reset()
		if cs := w.m.Commands(); len(cs) != 0 {
			t.Errorf("a reset with no writes gave the machine %+v, want nothing", cs)
		}
	})
}

// TestResetOfAnUnwiredController pins that a machine refusing the controller's own reset, but for a node with no
// power or a machine that has stopped, is a fault, and that those are none.
func TestResetOfAnUnwiredController(t *testing.T) {
	for _, c := range []struct {
		what   string
		result machine.Result
		panics bool
	}{
		{"an unknown controller", machine.Result{Outcome: machine.Invalid}, true},
		{"another refusal", machine.Result{Outcome: machine.Refused, Constraint: "transition"}, true},
		{"a node with no power", machine.Result{Outcome: machine.Refused, Constraint: statekey.ACOff}, false},
		{"a machine that has stopped", machine.Result{Outcome: machine.Invalid, Constraint: machine.Stopped}, false},
		{"applied", machine.Result{Outcome: machine.Applied}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := writeRigOn(t, families[0], tagged())
			w.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) { return c.result, nil })
			defer func() {
				if got := recover() != nil; got != c.panics {
					t.Errorf("a reset the machine answers %+v panicked: %v, want %v", c.result, got, c.panics)
				}
			}()
			w.sim.Reset()
		})
	}
}

// A controller moved to another level while it boots goes on booting there, though the level it left grew no log: its
// logs take nothing the machine does meanwhile, and log its reset as the boot ends.
func TestBootCarriedToAGrownLog(t *testing.T) {
	const svc = "/redfish/v1/Systems/S/LogServices/L"
	f := families[0]
	tree := writeTree()
	tree[svc] = allowing("GET", `{"@odata.id":"`+svc+`","Entries":{"@odata.id":"`+svc+`/Entries"}}`)
	tree[svc+"/Entries"] = allowing("GET", `{"@odata.id":"`+svc+`/Entries","Members":[],"Members@odata.count":0}`)
	entry := func(message string, on platform.LogTrigger) platform.LogEntry {
		return platform.LogEntry{EntryType: "Event", Severity: "OK", Message: message, On: []platform.LogTrigger{on}}
	}
	logs := []controller.EventLog{{Name: "sel", Service: svc, Entries: svc + "/Entries", Model: platform.LogModel{
		Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{
			"up":  entry("the reset", platform.LogTrigger{Event: "controller-reset"}),
			"fan": {EntryType: "Event", Severity: "OK", Message: "the fan"}}}}}
	told := controller.Alarms{Own: map[string]platform.Alarm{"fan": {Log: []platform.AlarmLog{{In: "sel", Entry: "fan"}}}},
		Told: func(platform.Alarm, platform.AlarmLog, platform.LogChange) (platform.LogEntry, bool) {
			return logs[0].Model.Entries["fan"], true
		}}
	level := func(logged bool) *wrig {
		w := withReset(writesWith(f.forms, nil))
		if logged {
			w.Logs, w.Alarms = logs, told
		}
		return writeRigOn(t, f, tree, controller.WithWrites(w))
	}
	for name, logged := range map[string]bool{"from a level with a log": true, "from a level with none": false} {
		t.Run(name, func(t *testing.T) {
			from, to := level(logged), level(true)
			from.sim.Reset()
			to.sim.Continue(from.sim)
			to.m.Publish(machine.Command{}, machine.Change{Key: "a:fan:fan.power", Value: ok(statekey.SinceText(time.Unix(0, 0),
				"On"))})
			to.after(time.Hour)
			list := string(to.do("GET", svc+"/Entries", "", basicFor(admin)).Body)
			first := string(to.do("GET", svc+"/Entries/1", "", basicFor(admin)).Body)
			if !strings.Contains(list, `"Members@odata.count":1`) || !strings.Contains(first, "the reset") {
				t.Errorf("the log holds %s, the first %s; want the reset's entry alone", list, first)
			}
		})
	}
}
