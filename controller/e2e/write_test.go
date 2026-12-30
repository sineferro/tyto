// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

func resetBody(resetType string) string { return `{"ResetType":"` + resetType + `"}` }

// resetActs are the machine acts each ResetType the model carries out stands for, on computer c.
func resetActs(c string) map[string]machine.Act {
	return map[string]machine.Act{
		"On": machine.Power{Computer: c, Op: machine.On}, "ForceOn": machine.Power{Computer: c, Op: machine.On},
		"ForceOff":         machine.Power{Computer: c, Op: machine.Off},
		"GracefulShutdown": machine.Power{Computer: c, Op: machine.Shutdown},
		"GracefulRestart":  machine.Power{Computer: c, Op: machine.Restart},
		"ForceRestart":     machine.Reset{Target: c, Class: machine.HostReset},
		"PowerCycle":       machine.Reset{Target: c, Class: machine.DCCycle},
		"Nmi":              machine.Power{Computer: c, Op: machine.NMI},
		"PushPowerButton":  machine.Power{Computer: c, Op: machine.Button},
	}
}

// powerAfter is the power the scripted machine shows for a computer once it has applied act.
func powerAfter(act machine.Act) machine.Value {
	switch a := act.(type) {
	case machine.Power:
		return ok(string(a.Op))
	case machine.Reset:
		return ok(string(a.Class))
	}
	return machine.Value{}
}

func TestComputerSystemReset(t *testing.T) {
	t.Run("T-MODEL-020", func(t *testing.T) {
		for _, f := range families {
			for _, rt := range advertised1 {
				if rt == "Nmi" {
					continue
				}
				w := writeRig(t, f)
				act := resetActs("host")[rt]
				w.wantDone("Reset "+rt, w.write("POST", reset1, resetBody(rt)))
				w.wantCommands("Reset "+rt, act)
				if got, _ := w.m.View().Value("host.power"); got != powerAfter(act) {
					t.Errorf("%s: after Reset %s the machine's power is %+v, want %+v", f.name, rt, got, powerAfter(act))
				}
			}
			w := writeRig(t, f)
			w.wantDone("Reset PushPowerButton on the system advertising it", w.write("POST", reset2,
				resetBody("PushPowerButton")))
			w.wantCommands("Reset PushPowerButton", resetActs("host2")["PushPowerButton"])
			if got, _ := w.m.View().Value("host.power"); got != ok("On") {
				t.Errorf("%s: a reset of the second system moved the first's power to %+v", f.name, got)
			}
		}
	})
	t.Run("a reset act given over the defaults is carried out in its place; the others keep theirs", func(t *testing.T) {
		writes := writesWith(families[0].forms, &recBinder{})
		writes.Resets = resetSet(map[string]platform.ResetAct{"GracefulRestart": platform.ActDCCycle})
		w := writeRig(t, families[0], controller.WithWrites(writes))
		w.wantDone("Reset GracefulRestart", w.write("POST", reset1, resetBody("GracefulRestart")))
		w.wantCommands("Reset GracefulRestart", machine.Reset{Target: "host", Class: machine.DCCycle})
		w.wantDone("Reset ForceOff", w.write("POST", reset1, resetBody("ForceOff")))
		w.wantCommands("Reset ForceOff", machine.Reset{Target: "host", Class: machine.DCCycle}, resetActs("host")["ForceOff"])
	})
	t.Run("with no reset run, a system's reset is refused as unsupported and recorded, and the machine is not asked",
		func(t *testing.T) {
			writes := writesWith(families[0].forms, &recBinder{})
			w := writeRig(t, families[0], controller.WithWrites(writes))
			w.wantRefusal("Reset On", w.write("POST", reset1, resetBody("On")), families[0].forms.Unsupported)
			w.wantNoCommand("Reset On")
			w.wantUnmodelled("Reset On",
				controller.UnmodelledWrite{Method: "POST", Path: reset1, Property: "ResetType", Count: 1})
		})
	t.Run("with no reset run, a ResetType is still judged first: one not advertised or not a string is refused as such",
		func(t *testing.T) {
			writes := writesWith(families[0].forms, &recBinder{})
			w := writeRig(t, families[0], controller.WithWrites(writes))
			w.wantRefusal("Reset Bogus", w.write("POST", reset1, resetBody("Bogus")), families[0].forms.NotInList,
				"Bogus", "ResetType")
			w.wantRefusal("Reset 7", w.write("POST", reset1, `{"ResetType":7}`), families[0].forms.TypeError, "7", "ResetType")
			w.wantNoCommand("Reset of a type refused")
			w.wantUnmodelled("Reset of a type refused")
		})
	t.Run("the acts a reset can do are the platform's", func(t *testing.T) {
		for _, name := range platform.ResetActs {
			writes := writesWith(families[0].forms, &recBinder{})
			writes.Resets = resetSet(map[string]platform.ResetAct{"On": name})
			var cycled []string
			w := writeRig(t, families[0], controller.WithWrites(writes),
				controller.WithACCycle(func(computer string) { cycled = append(cycled, computer) }))
			w.wantDone("Reset On as "+string(name), w.write("POST", reset1, resetBody("On")))
			if want := map[bool][]string{true: {"host"}}[name == platform.ActACCycle]; !slices.Equal(cycled, want) {
				t.Errorf("Reset On as %s handed on AC cycles of %v, want %v", name, cycled, want)
			}
		}
	})
	t.Run("an AC cycle is handed on once answered, the controller down from its answer until the cycle is over; with "+
		"nowhere to hand it, refused", func(t *testing.T) {
		writes := writesWith(families[0].forms, &recBinder{})
		writes.Resets = resetSet(map[string]platform.ResetAct{"On": platform.ActACCycle})
		var (
			w                  *wrig
			down, held         bool
			queued, afterwards controller.Answer
		)
		w = writeRig(t, families[0], controller.WithWrites(writes),
			controller.WithACCycle(func(string) {
				down = w.sim.Down()
				queued = w.write("POST", reset1, resetBody("On"))
				// A hold the cycle's own act takes and lets go of, which reboots nothing.
				w.sim.Hold()("")
				held, afterwards = w.sim.Down(), w.do("GET", sys1, "", basicFor(admin))
			}))
		w.wantDone("Reset On as an AC cycle", w.write("POST", reset1, resetBody("On")))
		if !down || !held || w.sim.Down() {
			t.Errorf("the controller down as the cycle is handed on: %v, past a hold let go: %v, after the cycle: %v; "+
				"want down until the cycle is over", down, held, w.sim.Down())
		}
		if !queued.Unanswered || !afterwards.Unanswered {
			t.Errorf("a write after the answer = %d, and a read past a hold let go = %d; want both unanswered, as "+
				"without power", queued.Status, afterwards.Status)
		}
		w.wantNoCommand("Reset On as an AC cycle handed on")
		w = writeRig(t, families[0], controller.WithWrites(writes))
		w.wantRefusal("Reset On as an AC cycle", w.write("POST", reset1, resetBody("On")), families[0].forms.Machine)
		w.wantNoCommand("Reset On as an AC cycle with nowhere to hand it")
		if w.sim.Down() {
			t.Error("a controller that refused an AC cycle is down")
		}
	})
	t.Run("an Nmi is carried to the machine", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.wantDone("Reset Nmi", w.write("POST", reset1, resetBody("Nmi")))
		w.wantCommands("Reset Nmi", resetActs("host")["Nmi"])
	})
	t.Run("T-MODEL-021", func(t *testing.T) {
		for _, f := range families {
			for _, rt := range []string{"PushPowerButton", "FullPowerCycle", "Pause", "Bogus", "", "on", "forceOff"} {
				w := writeRig(t, f)
				w.wantRefusal("Reset "+rt+" where it is not advertised", w.write("POST", reset1, resetBody(rt)),
					f.forms.NotInList, rt, "ResetType")
				w.wantNoCommand("Reset " + rt + " where it is not advertised")
				w.wantUnmodelled("Reset " + rt + " where it is not advertised")
			}
		}
	})
	t.Run("a system advertising no ResetType inline refuses every one", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("Reset On with no inline list", w.write("POST", reset3, resetBody("On")), f.forms.NotInList,
				"On", "ResetType")
			w.wantNoCommand("Reset On with no inline list")
		})
	})
	t.Run("an advertised ResetType the model does not carry out is refused as unsupported and recorded", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("Reset FullPowerCycle", w.write("POST", reset2, resetBody("FullPowerCycle")), f.forms.Unsupported)
			w.wantNoCommand("Reset FullPowerCycle")
			w.wantUnmodelled("Reset FullPowerCycle", controller.UnmodelledWrite{Method: "POST", Path: reset2,
				Property: "ResetType", Count: 1})
		})
	})
	t.Run("a reset the machine does not carry out gets the family's machine refusal", func(t *testing.T) {
		for _, f := range families {
			for _, out := range []machine.Outcome{machine.Refused, machine.Invalid, machine.Unreachable} {
				w := writeRig(t, f)
				w.outcome = out
				w.wantRefusal("Reset On answered "+string(out), w.write("POST", reset1, resetBody("On")), f.forms.Machine)
			}
		}
	})
	t.Run("a write refused for a transition gets the family's form for it, else that of any refusal", func(t *testing.T) {
		own := refusalOf(425, profile.Redfish, "ServiceInUnknownState")
		for _, c := range []struct {
			name, constraint string
			transition, want profile.Value[profile.Refusal]
		}{
			{"with a form", machine.InTransition, own, own},
			{"with no form", machine.InTransition, profile.Value[profile.Refusal]{}, formsA.Machine},
			{"another refusal, with a form", "psu-min", own, formsA.Machine},
		} {
			f := families[0]
			f.forms.Transition = c.transition
			w := writeRig(t, f)
			w.m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
				return machine.Result{Outcome: machine.Refused, Constraint: c.constraint}, nil
			})
			w.wantRefusal(c.name, w.write("POST", reset1, resetBody("On")), c.want)
			w.wantRefusal("a bound property, "+c.name,
				w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`), c.want)
		}
	})
	t.Run("a reset body that is not one string ResetType is refused and nothing is asked of the machine", func(t *testing.T) {
		for _, f := range families {
			for what, val := range map[string]string{
				"an array ResetType": `["On"]`, "a number ResetType": `1`, "a null ResetType": `null`,
				"a boolean ResetType": `true`, "an empty object ResetType": `{}`,
			} {
				w := writeRig(t, f)
				w.wantRefusal(what, w.write("POST", reset1, `{"ResetType":`+val+`}`), f.forms.TypeError, val, "ResetType")
				w.wantNoCommand(what)
			}
			for what, body := range map[string]string{
				"no ResetType": `{}`, "a parameter Reset does not take": `{"ResetType":"On","Delay":5}`, "an empty body": ``,
				"a link Reset does not take":   `{"ResetType":"On","Target":{"@odata.id":"` + sys1 + `"}}`,
				"a ResetType within an object": `{"ResetType":{"Type":"On"}}`,
			} {
				w := writeRig(t, f)
				w.wantRefusal(what, w.write("POST", reset1, body), f.forms.Malformed)
				w.wantNoCommand(what)
			}
			w := writeRig(t, f)
			w.wantRefusal("a body the view refused", w.writeAs("POST", reset1,
				[]byte(`{"ResetType":"On","ResetType":"ForceOff"}`), nil), f.forms.Malformed)
			w.wantNoCommand("a body the view refused")
		}
	})
}

func TestBootOverrideTarget(t *testing.T) {
	t.Run("T-MODEL-205", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			for _, bad := range []string{"UefiShell", "pxe", "Pxe ", ""} {
				w.wantRefusal("PATCH target "+bad, w.write("PATCH", sys1,
					`{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"`+bad+`"}}`),
					f.forms.NotInList, bad, "Boot/BootSourceOverrideTarget")
			}
			w.wantNoCommand("PATCHes of targets not in the allowable list")
			if calls := w.binder.called(); len(calls) != 0 {
				t.Errorf("%s: refused PATCHes reached the binding: %+v", f.name, calls)
			}
			w.wantDone("PATCH target Pxe", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`))
			w.wantCommands("PATCH target Pxe", machine.Boot{Computer: "host", Target: "Pxe"})
		})
	})
}

func TestReadinessAndLockdown(t *testing.T) {
	override := `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`
	t.Run("T-MODEL-212", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.sim.Reset()
			w.wantNotReady("PATCH the override while booting", w.write("PATCH", sys1, override))
			w.wantNotReady("Reset while booting", w.write("POST", reset1, resetBody("On")))
			w.after(bootPause - 1)
			w.wantNotReady("PATCH the override a second before ready", w.write("PATCH", sys1, override))
			w.wantCommands("writes while booting", ownReset)
			w.after(1)
			w.sim.Lockdown(true)
			w.wantRefusal("PATCH the override in lockdown", w.write("PATCH", sys1, override), f.forms.Lockdown)
			w.wantRefusal("PATCH controller state in lockdown", w.write("PATCH", syslog, `{"EnableSyslog":true}`),
				f.forms.Lockdown)
			w.wantCommands("PATCHes in lockdown", ownReset)
			w.wantStore("PATCHes in lockdown")
			w.sim.Lockdown(false)
			w.wantDone("PATCH the override once ready and out of lockdown", w.write("PATCH", sys1, override))
			w.wantCommands("PATCH the override once ready", machine.Reset{Target: "bmc", Class: machine.ControllerReset},
				machine.Boot{Computer: "host", Target: "Pxe"})
		})
	})
	t.Run("lockdown leaves power control and identify", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.sim.Lockdown(true)
			w.wantDone("Reset ForceOff in lockdown", w.write("POST", reset1, resetBody("ForceOff")))
			w.wantCommands("Reset ForceOff in lockdown", resetActs("host")["ForceOff"])
			w.wantRefusal("PATCH identify in lockdown", w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`),
				f.forms.NotWritable, "LocationIndicatorActive")
			w.wantUnmodelled("PATCH identify in lockdown", controller.UnmodelledWrite{Method: "PATCH", Path: sys1,
				Property: "LocationIndicatorActive", Count: 1})
			w.wantRefusal("PATCH identify beside controller state in lockdown", w.write("PATCH", sys1,
				`{"LocationIndicatorActive":true,"AssetTag":"x"}`), f.forms.Lockdown)
		})
	})
	t.Run("every upload is answered not ready while booting and refused in lockdown, and none is recorded", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.sim.Reset()
			for _, p := range []string{pushURI, multiURI, simpleURI} {
				w.wantNotReady("an upload to "+p+" while booting", w.writeAs("POST", p, []byte{0, 1}, nil))
			}
			w.after(bootPause)
			w.sim.Lockdown(true)
			for _, p := range []string{pushURI, multiURI, simpleURI} {
				w.wantRefusal("an upload to "+p+" in lockdown", w.writeAs("POST", p, []byte{0, 1}, nil), f.forms.Lockdown)
			}
			w.wantUnmodelled("uploads refused before their landing")
		})
	})
	t.Run("reads go unanswered while booting, and are served once booted", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.sim.Reset()
		w.wantDown("a read while booting", w.do("GET", sys1, "", basicFor(admin)))
		w.wantDown("an open read while booting", w.do("GET", "/redfish/v1", ""))
		w.after(bootPause)
		w.read(sys1)
		w.read(syslog)
	})
	t.Run("nothing is relayed while booting; relayed writes are refused in lockdown, relayed reads are not", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.sim.Reset()
			for _, m := range []string{"PATCH", "POST", "PUT", "DELETE", "GET"} {
				if m == "GET" {
					w.wantDown("a relayed read while booting", w.write(m, relayedWrite, `{"A":true}`))
				} else {
					w.wantNotReady("a relayed "+m+" while booting", w.write(m, relayedWrite, `{"A":true}`))
				}
			}
			w.after(bootPause)
			if got := w.do("GET", relayedWrite, "", basicFor(admin)); got.Status != 200 || len(w.spy.Seen()) != 1 {
				t.Errorf("%s: a relayed GET once booted = %d, relayed %d times; want it relayed once", f.name, got.Status,
					len(w.spy.Seen()))
			}
			w.sim.Lockdown(true)
			for _, m := range []string{"PATCH", "POST", "PUT", "DELETE"} {
				w.wantRefusal("a relayed "+m+" in lockdown", w.write(m, relayedWrite, `{"A":true}`), f.forms.Lockdown)
			}
			if seen := w.spy.Seen(); len(seen) != 1 {
				t.Errorf("%s: the relay saw %+v, want the one GET", f.name, seen)
			}
		})
	})
	t.Run("boot is timed on the node clock, not on the machine's last instant", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.clk.Advance(10 * time.Second)
			w.sim.Reset()
			w.after(bootPause - 1)
			w.wantNotReady("PATCH a second before the boot ends on the node clock", w.write("PATCH", syslog,
				`{"EnableSyslog":true}`))
			w.clk.Advance(1)
			w.wantDone("PATCH once booted", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		})
	})
	t.Run("a reset drops the sessions and keeps lockdown; a factory default boots too", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			tok, _ := w.login(admin)
			w.sim.Lockdown(true)
			w.sim.Reset()
			w.wantDown("GET with a session from before the reset, while booting", w.do("GET", systemsPath, "", bearing(tok)))
			w.after(bootPause)
			w.wantForm(f.name+": GET with a session from before the reset", w.do("GET", systemsPath, "", bearing(tok)),
				f.rules.Unauthorized)
			w.wantRefusal("PATCH after a reset in lockdown", w.write("PATCH", syslog, `{"EnableSyslog":true}`),
				f.forms.Lockdown)
			w.sim.Lockdown(false)
			w.sim.FactoryDefault()
			w.wantNotReady("PATCH after a factory default", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
			w.after(bootPause)
			w.wantDone("PATCH once booted from the factory default", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
		})
	})
	t.Run("lockdown is saved and restored; readiness is not, and a restored controller is ready", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.sim.Lockdown(true)
			saved := w.sim.Save()
			if !saved.Lockdown {
				t.Fatalf("%s: a locked controller saves %+v, want its lockdown", f.name, saved)
			}
			fresh := writeRig(t, f)
			fresh.sim.Reset()
			testkit.Must(t, fresh.sim.Restore(saved))
			fresh.wantRefusal("PATCH after restoring a lockdown onto a booting controller", fresh.write("PATCH", syslog,
				`{"EnableSyslog":true}`), f.forms.Lockdown)
			w.sim.Lockdown(false)
			w.sim.Reset()
			testkit.Must(t, fresh.sim.Restore(w.sim.Save()))
			fresh.wantDone("PATCH after restoring a booting controller's state", fresh.write("PATCH", syslog,
				`{"EnableSyslog":true}`))
		})
	})
	t.Run("the unmodelled writes stay listed through a reset and a restore", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`)
		listed := controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "LocationIndicatorActive", Count: 1}
		w.sim.Reset()
		w.after(bootPause)
		w.wantUnmodelled("after a reset", listed)
		testkit.Must(t, w.sim.Restore(controller.Durable{}))
		w.wantUnmodelled("after a restore", listed)
	})
}

func TestConfigurationStore(t *testing.T) {
	t.Run("T-MODEL-219", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantDone("PATCH Syslog", w.write("PATCH", syslog, `{"EnableSyslog":true,"SyslogServer":"192.0.2.7"}`))
			w.wantNoCommand("PATCH of controller state")
			w.wantAt("after the PATCH", syslog, "/SyslogServer", `"192.0.2.7"`, "/EnableSyslog", `true`)
			w.wantAt("a property not written", syslog, "/SyslogPortNumber", `514`)

			w.sim.Reset()
			w.after(bootPause)
			w.wantAt("after a controller reset", syslog, "/SyslogServer", `"192.0.2.7"`)

			saved := w.sim.Save()
			fresh := writeRig(t, f)
			fresh.wantDone("PATCH the fresh controller", fresh.write("PATCH", syslog, `{"SyslogPortNumber":6514}`))
			if err := fresh.sim.Restore(saved); err != nil {
				t.Fatalf("%s: restore of a saved store: %v", f.name, err)
			}
			fresh.wantAt("after the restore", syslog, "/SyslogServer", `"192.0.2.7"`)
			fresh.wantAt("after the restore", syslog, "/EnableSyslog", `true`)
			fresh.wantAt("a value the restore replaced", syslog, "/SyslogPortNumber", `514`)

			w.sim.FactoryDefault()
			w.after(bootPause)
			w.wantAt("after a factory default", syslog, "/SyslogServer", `""`, "/EnableSyslog", `false`)
			w.wantStore("after a factory default")

			w.wantRefusal("PATCH an unclassified property", w.write("PATCH", sys1, `{"HostName":"node-7"}`),
				f.forms.NotWritable, "HostName")
			w.wantAt("after the refused PATCH", sys1, host, `""`)
			w.wantStore("after the refused PATCH")
			w.wantCommands("the refused PATCH", ownReset, ownReset)
		})
	})
	t.Run("a PATCH of controller state alone asks nothing of the binding or the machine", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.wantDone("PATCH four stored properties", w.write("PATCH", syslog,
			`{"EnableSyslog":true,"SyslogPortNumber":6514,"SyslogServer":"192.0.2.7","SyslogProtocol":"TCP"}`))
		w.wantNoCommand("PATCH of four stored properties")
		w.wantBound("PATCH of four stored properties")
	})
	t.Run("a stored number keeps its decimal text", func(t *testing.T) {
		w := writeRig(t, families[0])
		w.wantDone("PATCH a port beyond a float's precision", w.write("PATCH", syslog,
			`{"SyslogPortNumber":18446744073709551617}`))
		w.wantAt("the port", syslog, "/SyslogPortNumber", `18446744073709551617`)
	})
	t.Run("the store holds its own copies: of what a request sets, and of what Save hands out", func(t *testing.T) {
		w := writeRig(t, families[0])
		req := handed(t, `{"SyslogServer":"192.0.2.7"}`)
		w.writeAs("PATCH", syslog, []byte(`{}`), req)
		copy(req.Props[0].Value, `"xxxxxxxxx"`)
		saved := w.sim.Save()
		copy(saved.Store[0].Value, `"yyyyyyyyy"`)
		w.wantAt("after the request and the saved copy were changed", syslog, "/SyslogServer", `"192.0.2.7"`)
		w.wantStore("after the request and the saved copy were changed", kept(syslog, "/SyslogServer", `"192.0.2.7"`))
	})
}

func TestUncapturedTypes(t *testing.T) {
	for _, c := range []struct {
		what, pointer, good, bad string
	}{
		{what: "a property captured as null takes any type", pointer: "/Facility", good: `5`},
		{what: "a stored property absent from the body takes any type", pointer: "/SyslogTag", good: `[1]`},
		{what: "a stored property with allowable values takes only those", pointer: "/SyslogProtocol", good: `"TCP"`,
			bad: `"SCTP"`},
	} {
		t.Run(c.what, func(t *testing.T) {
			forFamilies(t, func(f family, w *wrig) {
				body := `{"` + c.pointer[1:] + `":` + c.good + `}`
				w.wantDone("PATCH "+body, w.write("PATCH", syslog, body))
				w.wantAt("after "+body, syslog, c.pointer, c.good)
				state := controller.Durable{Store: []controller.StoredValue{kept(syslog, c.pointer, c.good)}}
				if err := writeRig(t, f).sim.Restore(state); err != nil {
					t.Errorf("%s: restore of %s at %s = %v, want it taken as a PATCH is", f.name, c.good, c.pointer, err)
				}
				if c.bad == "" {
					return
				}
				body = `{"` + c.pointer[1:] + `":` + c.bad + `}`
				w.wantRefusal("PATCH "+body, w.write("PATCH", syslog, body), f.forms.NotInList, "SCTP", c.pointer[1:])
				state = controller.Durable{Store: []controller.StoredValue{kept(syslog, c.pointer, c.bad)}}
				err := writeRig(t, f).sim.Restore(state)
				if !errors.Is(err, controller.ErrDurable) {
					t.Errorf("%s: restore of %s at %s = %v, want ErrDurable as a PATCH is refused", f.name, c.bad,
						c.pointer, err)
				}
			})
		})
	}
}

func TestUnmodelledWrite(t *testing.T) {
	t.Run("T-MODEL-220", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("PATCH LocationIndicatorActive", w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`),
				f.forms.NotWritable, "LocationIndicatorActive")
			w.wantAt("after the refusal", sys1, locate, `false`)
			w.wantNoCommand("the machine-effect PATCH")
			w.wantStore("the machine-effect PATCH")
			first := controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "LocationIndicatorActive", Count: 1}
			w.wantUnmodelled("one machine-effect PATCH", first)

			w.wantDone("PATCH a bound property", w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideTarget":"Hdd"}}`))
			w.wantCommands("the bound PATCH", machine.Boot{Computer: "host", Target: "Hdd"})
			w.wantDone("PATCH a stored property", w.write("PATCH", sys1, `{"AssetTag":"rack-7"}`))
			w.wantUnmodelled("after a bound and a stored PATCH", first)

			w.write("PATCH", sys1, `{"LocationIndicatorActive":true}`)
			first.Count = 2
			w.wantUnmodelled("the same machine-effect PATCH twice", first)
			w.write("PATCH", sys1, `{"Oem":{"Vendor":{"Fan":"Full"}},"HostName":"h"}`)
			w.wantUnmodelled("a PATCH of two unclassified properties", first,
				controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "Oem/Vendor/Fan", Count: 1},
				controller.UnmodelledWrite{Method: "PATCH", Path: sys1, Property: "HostName", Count: 1})
		})
	})
	t.Run("a redirected write is listed under the path the client wrote", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("PATCH an unknown attribute through the live BIOS", w.write("PATCH", biosLive,
				`{"Attributes":{"Unknown":"x"}}`), f.forms.NotWritable, "Attributes/Unknown")
			w.wantUnmodelled("the redirected PATCH", controller.UnmodelledWrite{Method: "PATCH", Path: biosLive,
				Property: "Attributes/Unknown", Count: 1})
		})
	})
}

func TestWholePatch(t *testing.T) {
	t.Run("T-MODEL-221", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("the second fails the writable set, the third a value", w.write("PATCH", sys1,
				`{"AssetTag":"rack-7","PowerState":"Off","Boot":{"BootSourceOverrideTarget":"Bogus"}}`),
				f.forms.NotWritable, "PowerState")
			w.wantRefusal("one machine-effect property among valid ones", w.write("PATCH", sys1,
				`{"AssetTag":"rack-7","LocationIndicatorActive":true,"Boot":{"BootSourceOverrideTarget":"Pxe"}}`),
				f.forms.NotWritable, "LocationIndicatorActive")
			w.wantNoCommand("the refused PATCHes")
			w.wantStore("the refused PATCHes")
			w.wantAt("after the refused PATCHes", sys1, tag, `""`)
			w.wantUnmodelled("the refused PATCHes", controller.UnmodelledWrite{Method: "PATCH", Path: sys1,
				Property: "LocationIndicatorActive", Count: 1})
			if calls := w.binder.called(); len(calls) != 0 {
				t.Errorf("%s: refused PATCHes reached the binding: %+v", f.name, calls)
			}

			w.wantDone("a PATCH whose properties all pass", w.write("PATCH", sys1,
				`{"AssetTag":"rack-7","Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`))
			w.wantCommands("the PATCH that passes", machine.Boot{Computer: "host", Target: "Pxe"})
			w.wantAt("the PATCH that passes", sys1, tag, `"rack-7"`)
			w.wantBound("the PATCH that passes", bindCall{sys1, []controller.Property{
				{Pointer: enabled, Value: []byte(`"Once"`)}, {Pointer: target, Value: []byte(`"Pxe"`)}}})

			b := writeRig(t, f)
			b.sim.Lockdown(true)
			b.sim.Reset()
			b.wantNotReady("a write to a controller booting and in lockdown", b.write("PATCH", syslog,
				`{"EnableSyslog":true}`))
		})
	})
	t.Run("the gates run in order over the whole PATCH, before the order of its properties", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantRefusal("a value failure before a writable-set failure", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideTarget":"Bogus"},"PowerState":"Off"}`), f.forms.NotWritable, "PowerState")
			w.wantRefusal("a writable-set failure before a machine-effect property", w.write("PATCH", sys1,
				`{"PowerState":"Off","LocationIndicatorActive":true}`), f.forms.NotWritable, "PowerState")
			w.wantRefusal("a machine-effect property before a value failure", w.write("PATCH", sys1,
				`{"LocationIndicatorActive":true,"Boot":{"BootSourceOverrideTarget":"Bogus"}}`), f.forms.NotInList,
				"Bogus", "Boot/BootSourceOverrideTarget")
			w.wantUnmodelled("PATCHes refused at any gate record their unclassified properties", controller.UnmodelledWrite{
				Method: "PATCH", Path: sys1, Property: "LocationIndicatorActive", Count: 2})
		})
	})
	t.Run("a machine refusal, or a binding with no act, applies nothing", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.outcome = machine.Refused
			w.wantRefusal("a bound and a stored property, the machine refusing", w.write("PATCH", sys1,
				`{"AssetTag":"rack-7","Boot":{"BootSourceOverrideTarget":"Pxe"}}`), f.forms.Machine)
			w.wantStore("after the machine's refusal")

			n := writeRig(t, f)
			n.wantRefusal("a bound property the binding carries no act for", n.write("PATCH", sys1,
				`{"AssetTag":"rack-7","Boot":{"UefiTargetBootSourceOverride":"x"}}`), f.forms.Machine)
			n.wantNoCommand("a write the binding carries no act for")
			n.wantStore("a write the binding carries no act for")
			n.wantBound("a write the binding carries no act for", bindCall{sys1,
				[]controller.Property{{Pointer: uefi, Value: []byte(`"x"`)}}})
		})
	})
	t.Run("a redirected bound write reaches the binding at its settings object", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			w.wantDone("PATCH a bound attribute through the live BIOS", w.write("PATCH", biosLive,
				`{"Attributes":{"BootMode":"Legacy","QuietBoot":"Disabled","Banner":"y"}}`))
			w.wantBound("the redirected PATCH", bindCall{biosPending,
				[]controller.Property{{Pointer: "/Attributes/BootMode", Value: []byte(`"Legacy"`)}}})
			w.wantCommands("the redirected PATCH", machine.Boot{Computer: "host", Target: "Legacy"})
			w.wantStore("the redirected PATCH", kept(biosPending, "/Attributes/QuietBoot", `"Disabled"`),
				kept(biosPending, "/Attributes/Banner", `"y"`))
		})
	})
}

// wantBound fails unless the binding was called exactly so.
func (w *wrig) wantBound(what string, want ...bindCall) {
	w.t.Helper()
	got := w.binder.called()
	if !slices.EqualFunc(got, want, func(a, b bindCall) bool {
		return a.path == b.path && slices.EqualFunc(a.props, b.props, func(x, y controller.Property) bool {
			return x.Pointer == y.Pointer && bytes.Equal(x.Value, y.Value)
		})
	}) {
		w.t.Errorf("%s: %s: the binding was called %+v, want %+v", w.f.name, what, got, want)
	}
}

func TestFirmwareUploads(t *testing.T) {
	image := []byte{0x7f, 'E', 'L', 'F', 0, 1, 2, 0xff}
	multipart := []byte("--b\r\nContent-Disposition: form-data; name=\"UpdateFile\"; filename=\"f.bin\"\r\n\r\n" +
		"\x00\x01\r\n--b--\r\n")
	simple := `{"ImageURI":"http://192.0.2.9/fw.bin","TransferProtocol":"HTTP"}`
	t.Run("T-MODEL-222", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			before := w.read(inventory)
			w.wantRefusal("a push", w.writeAs("POST", pushURI, image, nil), f.forms.Unsupported)
			w.wantRefusal("a multipart push", w.writeAs("POST", multiURI, multipart, nil,
				basicFor(admin), wire.Header{Name: "Content-Type", Value: "multipart/form-data; boundary=b"}),
				f.forms.Unsupported)
			w.wantRefusal("a SimpleUpdate", w.write("POST", simpleURI, simple), f.forms.Unsupported)
			w.wantNoCommand("the uploads")
			uploads := []controller.UnmodelledWrite{{Method: "POST", Path: pushURI, Count: 1},
				{Method: "POST", Path: multiURI, Count: 1}, {Method: "POST", Path: simpleURI, Count: 1}}
			w.wantUnmodelled("the uploads", uploads...)
			w.read(updateService)
			if after := w.read(inventory); !bytes.Equal(after.Body, before.Body) {
				t.Errorf("%s: the inventory read %q after the uploads, want %q as before", f.name, after.Body, before.Body)
			}
			w.wantUnmodelled("the uploads, then reads of the service and its inventory", uploads...)
		})
	})
	t.Run("an upload declared over the view's cap is refused unread, and recorded", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			unread := func(method, path string, h ...wire.Header) controller.Answer {
				return w.sim.Do(t.Context(), &controller.Request{Method: method, Path: path, Header: h, Unread: true})
			}
			w.wantForm(f.name+": an unread push without credentials", unread("POST", pushURI), f.rules.Unauthorized)
			w.wantForm(f.name+": an unread push by a ReadOnly account", unread("POST", pushURI, basicFor(viewer)),
				f.rules.Forbidden)
			w.wantUnmodelled("unread pushes refused before the write path")
			w.wantRefusal("an unread push", unread("POST", pushURI, basicFor(admin)), f.forms.Unsupported)
			w.wantRefusal("an unread multipart push", unread("POST", multiURI, basicFor(admin)), f.forms.Unsupported)
			w.wantRefusal("an unread PATCH", unread("PATCH", syslog, basicFor(admin)), f.forms.Malformed)
			w.wantUnmodelled("the unread requests", controller.UnmodelledWrite{Method: "POST", Path: pushURI, Count: 1},
				controller.UnmodelledWrite{Method: "POST", Path: multiURI, Count: 1})
			w.wantStore("the unread requests")
		})
	})
	t.Run("a POST to a path that is no upload is not one, nor another method to an upload's path", func(t *testing.T) {
		forFamilies(t, func(f family, w *wrig) {
			if got := w.writeAs("POST", updateService+"/elsewhere", image, nil); got.Status != 404 {
				t.Errorf("%s: POST to a path the update service does not name = %d, want 404", f.name, got.Status)
			}
			if got := w.write("PATCH", pushURI, `{"A":1}`); got.Status != 404 {
				t.Errorf("%s: PATCH of the push target = %d, want 404", f.name, got.Status)
			}
			w.wantUnmodelled("a POST to a path that is no upload")
		})
	})
	t.Run("without an update service captured nothing is an upload", func(t *testing.T) {
		tree := writeTree()
		delete(tree, updateService)
		w := writeRigOn(t, families[0], tree)
		if got := w.writeAs("POST", pushURI, image, nil); got.Status != 404 {
			t.Errorf("a push where no update service is captured = %d, want 404", got.Status)
		}
		w.wantUnmodelled("a push where no update service is captured")
	})
}
