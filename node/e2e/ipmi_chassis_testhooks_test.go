// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
	surf "github.com/sineferro/tyto/view/life"
)

// wantNone checks that Redfish drops a read unanswered.
func (r *replay) wantNone(t *testing.T, what string) {
	t.Helper()
	read := func(*wire.Response, io.Reader) error { return nil }
	if got, _, err := r.Client.Do(context.Background(), r.Request("GET", theSystem, nil), read); err == nil {
		t.Errorf("%s: Redfish answers %d, want no answer", what, got.Status)
	}
}

// unanswers checks that nothing comes of a command that the node reads and drops.
func (l *lan) unanswers(what string, s *ipmiclient.Session, netFn, command uint8, data ...byte) {
	l.T.Helper()
	dropped := make(chan struct{}, 8)
	faulting(l.T, func(_ int, unit string) {
		if unit == "ipmi-dropped" {
			dropped <- struct{}{}
		}
	})
	defer node.OnCrashPoint(nil)
	err := l.Unanswered(func() { nodetest.Within(l.T, dropped) }, func() error {
		_, err := s.Command(l.Ctx, netFn, command, data...)
		return err
	})
	if err != ipmiclient.ErrSilent {
		l.T.Errorf("%s: %v, want no answer", what, err)
	}
}

// hostState is the power, the boot and the resets of the counted machine's host, and its signals but the one that its
// controller counts.
func hostState(r *replay) map[statekey.Key]machine.Value {
	out := map[statekey.Key]machine.Value{}
	snap := r.n.Machine().View()
	for _, k := range []statekey.Key{statekey.Region("host", statekey.PowerRegion), statekey.Region("host",
		statekey.BootProgress),
		statekey.Region("host", statekey.Resets),
		statekey.Region("card1", statekey.PowerRegion), statekey.Quantity("card1.temp0"),
		statekey.Quantity("card1.errors0"), statekey.Quantity("card1.retrains0"), statekey.Quantity("card1.lifetime0"),
		statekey.Quantity("chassis.energy0"), statekey.Quantity("chassis.inlet0")} {
		if v, ok := snap.Value(k); ok {
			out[k] = v
		}
	}
	return out
}

// A control does what the set has it do, through which Redfish shows the same, or is refused and does nothing.
func TestIPMIChassisControl(t *testing.T) {
	t.Run("T-IPMI-021", func(t *testing.T) {
		controlsDo(t)
		controlsRefused(t)
		t.Run("under an update that locks writes", func(t *testing.T) { underUpdate(t, "writes", busy, 0) })
		t.Run("a cycle of a host that is off, whatever its act", cyclesOff)
		t.Run("as the controller boots", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "surface"))
			l := lanOf(t, r)
			s := l.As(replayAccount, proto.PrivilegeOperator)
			done := since(r.n.Machine())
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			l.unanswers("down", s, ipmitable.NetFnChassis, chassisControl, chassisDown)
			bmcBooted(t, r)
			if got := powerState(t, r); got != "On" || len(done()) != 0 {
				t.Errorf("the system is %s and the machine did %+v, want it on and nothing", got, done())
			}
		})
		t.Run("in lockdown", controlsLocked)
	})
}

// A power cycle of a host that is off does nothing, whatever act the set has it do: the question is of the command.
func cyclesOff(t *testing.T) {
	for _, act := range []string{"dc-cycle", `"on"`, "button", "restart", "ac-cycle"} {
		r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {control: {cycle: "+act+"}}")))
		l := lanOf(t, r)
		s := l.As(replayAccount, proto.PrivilegeOperator)
		resetAs(t, r, "ForceOff")
		advancedBy(t, r.n, "2s")
		done := since(r.n.Machine())
		l.chassis(act, s, 0xd5, chassisControl, chassisCycle)
		advancedBy(t, r.n, "30s")
		if got := powerState(t, r); got != "Off" || len(done()) != 0 {
			t.Errorf("%s: the system is %s and the machine did %+v, want it off and nothing", act, got, done())
		}
		l.wantChassis(act, s, 0x60, 0, 0x40, 0)
	}
}

// managed is the surface machine with a manager that a client can reset.
func managed() []machines.Change {
	return append(ipmiSwitchable("true"), machines.Replace(surfaceFile, "{Name: Manager, ",
		"{Name: Manager, Actions: {\"#Manager.Reset\": {target: "+managerResetAt+", "+
			"\"ResetType@Redfish.AllowableValues\": [GracefulRestart]}}, "),
		machines.Replace(surfaceFile, "      Name: System\n",
			"      Name: System\n      Links: {ManagedBy: [{\"@odata.id\": /redfish/v1/Managers/1}]}\n"))
}

// A lockdown lets each surface control the power, and neither reset the controller.
func controlsLocked(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", managed()...))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.chassis("down", s, 0, chassisControl, chassisDown)
	advancedBy(t, r.n, "2s")
	if got := powerState(t, r); got != "Off" {
		t.Errorf("after a power down over IPMI the system is %s", got)
	}
	resetAs(t, r, "On")
	advancedBy(t, r.n, "2s")
	if got := powerState(t, r); got != "On" {
		t.Errorf("after a power on over Redfish the system is %s", got)
	}
	l.Runs("Cold Reset", s, 0xd5, coldReset)
	locked := r.Fetch(t, "PATCH", theSystem, `{"AssetTag":"a"}`)
	got := r.Fetch(t, "POST", managerResetAt, `{"ResetType":"GracefulRestart"}`)
	if got.Status != locked.Status || !bytes.Equal(got.Body, locked.Body) || got.Status/100 != 4 {
		t.Errorf("a reset of the manager = %d %s, want the refusal of a lockdown, %d", got.Status, got.Body, locked.Status)
	}
	if r.n.Sim().Down() {
		t.Error("the controller is down")
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/unlock", `{"controller":"bmc"}`)
	l.last("Cold Reset, unlocked", s, proto.NetFnApp, coldReset)
	bmcBooted(t, r)
}

func controlsDo(t *testing.T) {
	power := func(op machine.PowerOp) machine.Act { return machine.Power{Computer: "host", Op: op} }
	reset := func(c machine.ResetClass) machine.Act { return machine.Reset{Target: "host", Class: c} }
	for _, m := range []struct {
		name, control string
		acts          [6]machine.Act // none where the machine changes nothing
	}{
		{"by default", "{}", [6]machine.Act{power(machine.Off), power(machine.On), reset(machine.DCCycle),
			reset(machine.HostReset), nil, power(machine.Shutdown)}},
		{"as stated", "{control: {down: shutdown, up: button, cycle: host-reset, hardReset: dc-cycle, diagnostic: off, " +
			"soft: restart}}", [6]machine.Act{power(machine.Shutdown), power(machine.Button), reset(machine.HostReset),
			reset(machine.DCCycle), power(machine.Off), power(machine.Restart)}},
	} {
		for n, want := range m.acts {
			t.Run(fmt.Sprintf("%s, control %d", m.name, n), func(t *testing.T) {
				t.Parallel()
				r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "ipmi: {}", "ipmi: "+m.control),
					machines.Replace(surfaceHardware, "statechart:", "hosts: {host: {powerTime: 7s}}\nstatechart:")))
				l := lanOf(t, r)
				s := l.As(replayAccount, proto.PrivilegeOperator)
				before, going, after := "On", "PoweringOff", "Off"
				if n == chassisUp {
					before, going, after = "Off", "PoweringOn", "On"
					resetAs(t, r, "ForceOff")
					advancedBy(t, r.n, "7s")
				}
				done := since(r.n.Machine())
				resets := machineAt(t, r.n, statekey.Region("host", statekey.Resets))
				l.chassis("the control", s, 0, chassisControl, byte(n))
				if n == chassisDiagnostic && want == nil || n == chassisCycle || n == resetsChassis {
					going, after = before, before
				}
				if want == power(machine.Shutdown) || want == power(machine.Restart) {
					if got := powerState(t, r); got != before {
						t.Errorf("as the OS is asked the system is %s", got)
					}
					advancedBy(t, r.n, "1s")
				}
				if want == power(machine.Restart) {
					going, after = before, before
				}
				if got := powerState(t, r); got != going {
					t.Errorf("at once the system is %s, want %s", got, going)
				}
				advancedBy(t, r.n, "6s")
				if got := powerState(t, r); got != going {
					t.Errorf("a second before its time the system is %s, want %s", got, going)
				}
				advancedBy(t, r.n, "1s")
				if got := powerState(t, r); got != after {
					t.Errorf("after its time the system is %s, want %s", got, after)
				}
				if got := l.chassis("the last power event", s, 0, chassisStatus); (got[1] == 0x10) !=
					(n == chassisUp || want == reset(machine.DCCycle)) {
					t.Errorf("the last power event is %02x", got[1])
				}
				// Which changes nothing until the OS acts.
				asked := want == power(machine.Shutdown) || want == power(machine.Restart)
				if acts := done(); (want == nil || asked) != (len(acts) == 0) || len(acts) > 0 && acts[0] != want {
					t.Errorf("the machine did %+v, want %+v", acts, want)
				}
				now := machineAt(t, r.n, statekey.Region("host", statekey.Resets))
				if reset := now != resets; reset != (want != nil && n != chassisUp) {
					t.Errorf("the host was reset: %v", reset)
				}
			})
		}
	}
}

func controlsRefused(t *testing.T) {
	family := machines.Replace(plainFamily, "defaults:\n",
		"defaults:\n  ipmi: {codes: {state: {value: 0xcd, from: manual}, busy: {value: 0xce, from: manual}}}\n")
	cases := []struct {
		name    string
		changes []machines.Change
		stage   func(t *testing.T, r *replay)
		control byte
	}{
		{"a power constraint", []machines.Change{machines.Replace(surfaceHardware, "wiring:\n",
			"  constraints: {supplied: {require: \"count(psu, healthy) >= 1\", for: power-off}}\nwiring:\n"),
			machines.Replace(surfaceHardware, "power:\n  sources", "components: {psu1: {kind: psu}}\npower:\n  sources"),
			machines.Replace(surfaceHardware, "{feed-a: []}", "{feed-a: [psu1]}")},
			func(t *testing.T, r *replay) {
				operated(t, r.n, "condition", `{"component":"psu1","health":"critical"}`)
			}, chassisDown},
		{"a transition under way", nil, func(t *testing.T, r *replay) { resetAs(t, r, "ForceOff") }, chassisUp},
		{"a cycle of a host that is off", nil, func(t *testing.T, r *replay) {
			resetAs(t, r, "ForceOff")
			advancedBy(t, r.n, "2s")
		}, chassisCycle},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "surface", append(c.changes, family)...))
			l := lanOf(t, r)
			s := l.As(replayAccount, proto.PrivilegeAdministrator)
			c.stage(t, r)
			done, state := since(r.n.Machine()), powerState(t, r)
			l.chassis(c.name, s, 0xcd, chassisControl, c.control)
			if got, now := done(), powerState(t, r); len(got) != 0 || now != state {
				t.Errorf("refused, the machine did %+v and the system is %s, want nothing and %s", got, now, state)
			}
		})
	}
}

func TestIPMIColdReset(t *testing.T) {
	cfg := levelRig(t, "surface", ipmiWithLife)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	t.Run("T-IPMI-012", func(t *testing.T) {
		r := modelServed(t, cfg)
		l := lanOf(t, r)
		made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
		r.Enrolled(t, made)
		for _, stuck := range []bool{false, true} {
			s, other, token := l.As(replayAccount, proto.PrivilegeAdministrator), l.In(replayAccount), loginToken(t, r.n)
			if stuck {
				wantSet(t, r.n, "stuck", "")
			}
			l.last("Cold Reset", s, proto.NetFnApp, coldReset)
			at := func() {
				t.Helper()
				l.wantSilent("as the controller boots", s)
				if !stuck {
					r.wantNone(t, "as the controller boots")
				}
			}
			at()
			advanced(t, r.n, r.bootTime(t)-time.Second)
			at()
			advanced(t, r.n, time.Second)
			if got := r.n.Surface().Status().State; got != surf.Up {
				t.Errorf("after the boot Redfish is %s, want it up", got)
			}
			if got := tokenStatus(t, r.n, token); got != 401 {
				t.Errorf("after the boot the Redfish session reads with %d, want 401", got)
			}
			l.Ended("after the boot", s)
			l.Ended("after the boot, another", other)
			l.wantChassis("after the boot", l.In(made), 0x61, 0, 0x40, 0)
			if got := powerState(t, r); got != "On" {
				t.Errorf("after the boot the system is %s, want it on", got)
			}
		}
	})
	t.Run("a platform's Redfish sessions that a reset keeps outlast it, but not out of a stuck service", func(t *testing.T) {
		keeps := levelRig(t, "surface", ipmiWithLife,
			machines.Replace(surfaceSet, "  surface-life:", "  reset-keeps-sessions: {}\n  surface-life:"))
		keeps.Accounts = append(keeps.Accounts, nodeAdmin)
		r := modelServed(t, keeps)
		l := lanOf(t, r)
		token := loginToken(t, r.n)
		for _, want := range []int{200, 401} {
			s := l.As(replayAccount, proto.PrivilegeAdministrator)
			if want == 401 {
				wantSet(t, r.n, "stuck", "")
			}
			l.last("Cold Reset", s, proto.NetFnApp, coldReset)
			bmcBooted(t, r)
			if got := tokenStatus(t, r.n, token); got != want {
				t.Errorf("the Redfish session reads with %d, want %d", got, want)
			}
			l.Ended("after the reset", s)
		}
	})
	t.Run("T-IPMI-014", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", machines.Replace(plainFamily, "defaults:\n",
			"defaults:\n  ipmi: {warmReset: {value: controller-reset, from: manual}}\n")))
		l := lanOf(t, r)
		l.Runs("Warm Reset of an operator", l.As(replayAccount, proto.PrivilegeOperator), 0xd4, warmReset)
		s := l.As(replayAccount, proto.PrivilegeAdministrator)
		l.last("Warm Reset", s, proto.NetFnApp, warmReset)
		l.wantSilent("as the controller boots", s)
		bmcBooted(t, r)
		l.Works("after the boot", l.In(replayAccount))

		l = lanOf(t, modelServed(t, levelRig(t, "surface")))
		s = l.As(replayAccount, proto.PrivilegeAdministrator)
		l.Runs("Warm Reset that no family states", s, 0xc1, warmReset)
		l.Works("after it", s)
	})
	t.Run("T-IPMI-027", func(t *testing.T) {
		rig := levelRig(t, "counted", machines.Replace("platforms/counted/controllers/bmc/L1.yaml",
			"  channel: {number: 8, limit: operator}", "  channel: {number: 8}"))
		r := modelServed(t, rig)
		l := lanOf(t, r)
		s := l.As(replayAccount, proto.PrivilegeAdministrator)
		advancedBy(t, r.n, "1m")
		before := hostState(r)
		l.last("Cold Reset", s, proto.NetFnApp, coldReset)
		if after := hostState(r); !maps.Equal(before, after) {
			t.Errorf("the reset changed the machine from\n%v\nto\n%v", before, after)
		}
		// Beside it a node whose controller is never reset, whose signals tell what the host's are to be.
		beside := modelServed(t, rig)
		advancedBy(t, beside.n, "1m")
		for range int(r.bootTime(t)/time.Second) + 1 {
			advancedBy(t, r.n, "1s")
			advancedBy(t, beside.n, "1s")
			if a, b := hostState(r), hostState(beside); !maps.Equal(a, b) {
				t.Fatalf("as the controller boots the machine is\n%v\nwant\n%v", a, b)
			}
		}
		if len(before) < 8 || maps.Equal(before, hostState(r)) {
			t.Errorf("the machine's %d values did not move", len(before))
		}
		l.In(replayAccount)
	})
}

// With IPMI stuck too, and with a load that holds the whole controller, no reset that a client can ask for is answered.
func TestIPMIStuckReset(t *testing.T) {
	reset := func(t *testing.T, r *replay) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		bmcBooted(t, r)
	}
	acCycle := func(t *testing.T, r *replay) {
		t.Helper()
		operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
		bmcBooted(t, r)
	}
	const graceful = `{"ResetType":"GracefulRestart"}`
	managed := append(managed(), ipmiWithLife)
	laddered := func(t *testing.T, scope, clears string) (*replay, *lan, *ipmiclient.Session, *tls.Conn) {
		t.Helper()
		r := modelServed(t, levelRig(t, "surface", append(slices.Clone(managed),
			machines.Replace(surfaceSet, "  stored-settings:",
				"  load: {scope: "+scope+", clears: ["+clears+"], last: {when: {requests: 2, within: 1h}, recovers: 0}}\n"+
					"  stored-settings:"))...))
		l := lanOf(t, r)
		s := l.As(replayAccount, proto.PrivilegeAdministrator)
		r.ReadsAs(t, replayAccount)
		c, _ := nodetest.Answered(t, r.n)
		nodetest.Sent(t, r.n.RedfishAddr().String(), "/redfish/v1", "") // the one that finds it stuck
		awaitSurface(t, r.n, surf.Stuck)
		return r, l, s, c
	}
	// refuses tries each reset that a client can ask for, of which none is answered and none does anything: that of Redfish on
	// c, which was open before it stuck, as a stuck surface takes no connection.
	refuses := func(t *testing.T, r *replay, l *lan, s *ipmiclient.Session, c *tls.Conn) {
		t.Helper()
		l.unanswers("Cold Reset", s, proto.NetFnApp, coldReset)
		testkit.Must(t, c.SetDeadline(time.Now().Add(nodetest.Failsafe)))
		testkit.Must(t, wire.WriteRequestHead(c, r.Request("POST", managerResetAt, r.Extra, graceful)))
		_, err := io.WriteString(c, graceful)
		testkit.Must(t, err)
		advancedBy(t, r.n, "1h")
		if got := r.n.Surface().Status().State; got != surf.Stuck || r.n.Sim().Down() {
			t.Errorf("Redfish is %s, and the controller down: %v; want it stuck, and not reset", got, r.n.Sim().Down())
		}
		// Until the surface has seen the client go, or it would carry the reset out once it is up.
		testkit.Must(t, c.CloseWrite())
		if got, err := io.ReadAll(c); len(got) != 0 || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("a Redfish reset of the manager is answered %q, %v", got, err)
		}
	}
	works := func(t *testing.T, r *replay, l *lan) {
		t.Helper()
		if got := r.ReadsAs(t, replayAccount); got != 200 {
			t.Errorf("Redfish answers %d, want 200", got)
		}
		s := l.In(replayAccount)
		l.Works("after it", s)
		// Which the Redfish reset does that had no answer.
		if got := r.Fetch(t, "POST", managerResetAt, graceful); got.Status/100 != 2 || !r.n.Sim().Down() {
			t.Errorf("a reset of the manager = %d, and the controller down: %v", got.Status, r.n.Sim().Down())
		}
		bmcBooted(t, r)
		l.Ended("after a reset of the manager", s)
	}
	t.Run("T-IPMI-013", func(t *testing.T) {
		for what, end := range map[string]func(*testing.T, *replay){"the operator's reset": reset, "an AC cycle": acCycle} {
			t.Run("stuck by act, until "+what, func(t *testing.T) {
				r := modelServed(t, levelRig(t, "surface", managed...))
				l := lanOf(t, r)
				s := l.As(replayAccount, proto.PrivilegeAdministrator)
				c, _ := nodetest.Answered(t, r.n)
				wantSet(t, r.n, "stuck", "")
				ipmiSet(t, r.n, "stuck", 204)
				refuses(t, r, l, s, c)
				end(t, r)
				works(t, r, l)
			})
		}
		for _, c := range []struct {
			clears     string
			idle, ends func(*testing.T, *replay) // the act that the set does not state, and the one it does
		}{
			{"controller-reset", acCycle, reset},
			{"ac-cycle", reset, acCycle},
		} {
			t.Run("stuck by a load of the controller, until "+c.clears, func(t *testing.T) {
				r, l, s, conn := laddered(t, "controller", c.clears)
				refuses(t, r, l, s, conn)
				c.idle(t, r)
				if got := r.n.Surface().Status().State; got != surf.Stuck {
					t.Errorf("an act that the set does not state leaves Redfish %s, want it stuck", got)
				}
				c.ends(t, r)
				works(t, r, l)
			})
		}
		t.Run("stuck by a load of the surface, until a Cold Reset", func(t *testing.T) {
			r, l, s, _ := laddered(t, "surface", "ac-cycle")
			l.Works("with Redfish stuck", s)
			l.last("Cold Reset", s, proto.NetFnApp, coldReset)
			bmcBooted(t, r)
			works(t, r, l)
		})
	})
}

// A power cycle that takes the controller's own power is answered, and then takes it.
func TestIPMIControlACCycle(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {control: {cycle: ac-cycle}}")))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	l.last("cycle", s, ipmitable.NetFnChassis, chassisControl, chassisCycle)
	l.wantSilent("as the controller boots", s)
	bmcBooted(t, r)
	l.Ended("after the cycle", s)
	l.wantChassis("after the cycle", l.In(replayAccount), 0x61, 1, 0x40, 0)
}

// A stale IPMI answers of the chassis and the device as they were, carries out what it is told, and a reset of the controller
// asked of it ends it.
func TestIPMIChassisStale(t *testing.T) {
	r := updating(t, "", machines.Replace(updateSet, "  password-keeps-sessions: {}\n",
		"  password-keeps-sessions: {}\n  surface-life: {ipmi: {restart: 30s}}\n"))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	ipmiSet(t, r.n, "stale", 204)
	l.chassis("down", s, 0, chassisControl, chassisDown)
	l.chassis("identify", s, 0, chassisIdentify, 0, 1)
	operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"active","version":"7.8"}`)
	advancedBy(t, r.n, "2s")
	if got := powerState(t, r); got != "Off" {
		t.Errorf("the system that a stale IPMI put off is %s", got)
	}
	l.wantChassis("stale", s, 0x61, 0, 0x40, 0)
	if got := l.revision(s); got != [2]byte{1, 0} {
		t.Errorf("stale, the firmware revision is % x, want 01 00", got)
	}
	ipmiSet(t, r.n, "up", 204)
	l.wantChassis("up again", s, 0x60, 0, 0x60, 0)
	if got := l.revision(s); got != [2]byte{7, 8} {
		t.Errorf("up again, the firmware revision is % x, want 07 08", got)
	}
	ipmiSet(t, r.n, "stale", 204)
	l.last("Cold Reset", s, proto.NetFnApp, coldReset)
	bmcBooted(t, r)
	wantIPMI(t, r.n, "after the reset", "up", "", 0)
}

// A fault that names a command of the chassis or the device holds for it alone, and one that loses a reset's answer does not
// lose the reset.
func TestIPMIChassisFaults(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface"))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	armed(t, r.n, `{"kind":"ipmi-code","netFn":0,"command":2,"code":195,"count":1}`)
	l.wantChassis("a command that the fault does not name", s, 0x61, 0, 0x40, 0)
	l.chassis("under the fault", s, 0xc3, chassisControl, chassisDown)
	if got := powerState(t, r); got != "On" {
		t.Errorf("a control that a fault took is done: the system is %s", got)
	}
	faultsCleared(t, r.n)
	armed(t, r.n, `{"kind":"ipmi-drop","netFn":6,"command":2,"count":1}`)
	if _, err := s.Command(l.Ctx, ipmitable.NetFnChassis, chassisStatus); err != nil {
		t.Errorf("a command of another function: %v", err)
	}
	// The fence's ping comes after the command, to a controller that is down by then and drops it.
	dropped := make(chan struct{}, 8)
	faulting(t, func(_ int, unit string) {
		if unit == "ipmi-dropped" {
			dropped <- struct{}{}
		}
	})
	ended := make(chan error, 1)
	go func() { _, err := s.Command(l.Ctx, proto.NetFnApp, coldReset); ended <- err }()
	testkit.Must(t, l.Clk.BlockUntil(1, surfaceWait))
	nodetest.Within(t, dropped)
	l.Clk.Advance(l.C.Wait)
	if err := nodetest.Within(t, ended); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("a Cold Reset whose answer is lost: %v", err)
	}
	if !r.n.Sim().Down() {
		t.Error("a Cold Reset whose answer is lost resets nothing")
	}
	node.OnCrashPoint(nil)
	bmcBooted(t, r)
	l.Ended("after the reset", s)
	l.In(replayAccount)
	faultsCleared(t, r.n)

	// One that a fault delays comes once its wait is over, and is answered.
	c := patientOf(t, r)
	testkit.Must(t, nodetest.Within(t, c.Asks(l, sessionLevel, 4)))
	armed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":2,"delay":"3s","count":1}`)
	done := c.Asks(l, coldReset)
	advancedBy(t, r.n, "2s")
	if len(done) != 0 || r.n.Sim().Down() {
		t.Error("a Cold Reset that a fault delays is done before its time")
	}
	advancedBy(t, r.n, "1s")
	if err := nodetest.Within(t, done); err != nil || !r.n.Sim().Down() {
		t.Errorf("at its time a Cold Reset ends with %v, and the controller down: %v", err, r.n.Sim().Down())
	}
}

// An update that locks the controller's reset has the resets refused, and not the commands that write.
func TestIPMIChassisUpdating(t *testing.T) {
	underUpdate(t, "manager-reset", 0, busy)
}

// busy is the code that underUpdate's family gives a write that an update locks.
const busy = 0xce

func underUpdate(t *testing.T, lock string, writes, reset uint8) {
	t.Helper()
	moved := make(chan struct{}, 64)
	t.Cleanup(update.OnMove(func() {
		select {
		case moved <- struct{}{}:
		default:
		}
	}))
	r := updating(t, "{codes: {busy: {value: 0xce, from: manual}}, oem: {value: [{netFn: 0x32, command: 1, level: operator, "+
		"write: {at: \"/redfish/v1/Systems/1#/AssetTag\", text: 1}}], from: manual}}",
		machines.Replace("machines/update.yaml", "    allow: GET\n    build: ComputerSystem\n    version: v1_29_0\n    body:\n",
			"    allow: GET, PATCH\n    build: ComputerSystem\n    version: v1_29_0\n    body:\n      AssetTag: a\n"),
		machines.Replace("machines/update.yaml", "      PowerState: \"On\"\n", "      PowerState: \"On\"\n      Boot: "+
			"{BootSourceOverrideEnabled: Disabled, BootSourceOverrideTarget: None, BootSourceOverrideMode: UEFI, "+
			"BootOrder: [Boot0001]}\n"),
		machines.Replace(updateSet, "ipmi: {}\n", "  stored-settings: {pointers: [{pointer: /AssetTag, kind: string}]}\n"+
			"  boot-override: {}\n  boot-order: {}\n"+
			"  event-log: {logs: {log: {service: /redfish/v1/Log, capacity: 2, full: wrap, entries: "+
			"{note: {entryType: Oem, severity: OK, message: Note}}}}}\nipmi: {sel: {log: log}}\n"),
		machines.Replace("machines/update.yaml", "      UpdateService: {",
			"      Log: {\"@odata.id\": /redfish/v1/Log}\n      UpdateService: {"),
		machines.Replace("machines/update.yaml", "\nresources:\n", "\nresources:\n"+
			"  - path: /redfish/v1/Log\n    style: bmc\n    allow: GET\n    build: LogService\n    version: v1_9_0\n"+
			"    body: {Name: Log, Entries: {\"@odata.id\": /redfish/v1/Log/Entries}}\n"+
			"  - path: /redfish/v1/Log/Entries\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: LogEntryCollection, name: Entries, members: []}\n"),
		machines.Replace(updateSet, "      bad-image: {now:", "      busy: {now: {status: 409, form: redfish, messageId: "+
			"ResourceInUse}}\n      bad-image: {now:"),
		machines.Replace(updateSet, "    mismatch: unknown-image\n", "    mismatch: unknown-image\n    busy: busy\n"+
			"    lock: ["+lock+"]\n    phases: {verify: {for: 10s}, apply: {for: 90s}}\n"))
	l := lanOf(t, r)
	image := "tyto-synthetic-image-A"
	req := r.Request("POST", "/redfish/v1/UpdateService/update", r.Extra)
	req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/octet-stream"},
		wire.Header{Name: "Content-Length", Value: "22"})
	req.Body = strings.NewReader(image)
	if got := r.Send(t, req); got.Status != 202 {
		t.Fatalf("the update = %d %s", got.Status, got.Body)
	}
	runs := func(phase string) {
		t.Helper()
		for !strings.Contains(nodetest.AdminRead(t, r.n, "/admin/v1/updates"), `"phase":"`+phase+`"`) {
			nodetest.Within(t, moved)
		}
	}
	runs(update.PhaseVerify)
	advanced(t, r.n, 10*time.Second)
	runs(update.PhaseApply)
	s := l.As(replayAccount, proto.PrivilegeAdministrator)
	l.chassis("an identify", s, writes, chassisIdentify, 0, 1)
	l.chassis("boot flags", s, writes, setBootOptions, bootFlags, onceUEFI, toPXE, 0, 0, 0)
	l.sets("LAN parameters being set", s, writes, 0, 1)
	l.Answers("an OEM command that writes", s, writes, countedOEM, 1, 'b')
	l.adds("a record", s, writes, "eeee02aaaaaaaa20000412406f01ffff")
	l.SetsTime("a time", s, writes, epoch)
	l.clears("a clear", s, writes, l.reserves(s))
	l.chassis("a control", s, writes, chassisControl, chassisDown)
	want := []byte{0x61, 0, 0x60, 0}
	if writes != 0 {
		want[2] = 0x40
	}
	l.wantChassis("as it applies", s, want...)
	if got := powerState(t, r); (got == "On") != (writes != 0) {
		t.Errorf("the system is %s", got)
	}
	l.C.Fence = false
	l.Runs("a Cold Reset", s, reset, coldReset)
	l.C.Fence = true
	if got := r.n.Sim().Down(); got != (reset == 0) {
		t.Errorf("the controller is down: %v", got)
	}
}

// What becomes of an identify, and of the last power event, when the node restarts its controller after a panic, and when it
// moves to another level: what the store holds stays, and nothing else does.
func TestIPMIIdentifyLost(t *testing.T) {
	t.Run("a crash", func(t *testing.T) {
		for _, c := range []struct {
			changes []machines.Change
			kept    byte
		}{{identifiable(true), 0x60}, {identifiable(false), 0x40}} {
			r := modelServed(t, levelRig(t, "surface", c.changes...))
			l := lanOf(t, r)
			for _, set := range []struct {
				data []byte
				want byte
			}{{[]byte{200}, 0x40}, {[]byte{0, 1}, c.kept}} {
				s := l.As(replayAccount, proto.PrivilegeOperator)
				l.chassis("cycle", s, 0, chassisControl, chassisCycle)
				l.chassis("set", s, 0, chassisIdentify, set.data...)
				panicsOnce(t, 1, "redfish")
				addr := r.n.RedfishAddr().String()
				tried(t, addr, "/redfish/v1")
				servingAgain(t, addr)
				l.wantChassis("after a crash", l.In(replayAccount), 0x21, 0, set.want, 0)
			}
		}
	})
	t.Run("a level move", func(t *testing.T) {
		r := modelServed(t, levelsAccounts(t, "L1", "L2"))
		l := lanOf(t, r)
		l.chassis("set", l.As(replayAccount, proto.PrivilegeOperator), 0, chassisIdentify, 0, 1)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		l.wantChassis("after a move", l.In(replayAccount), 0x61, 0, 0x40, 0)
	})
}

// since gives the acts that the BMC has the machine do from here on, where they change something.
func since(m machine.Machine) func() []machine.Act {
	batches, _, _ := m.Events(0)
	past := uint64(0)
	if n := len(batches); n > 0 {
		past = batches[n-1].Events[len(batches[n-1].Events)-1].Seq
	}
	return func() (out []machine.Act) {
		batches, _, _ := m.Events(past)
		for _, b := range batches {
			if b.Cause.From == (machine.Source{Kind: machine.Controller, ID: "bmc"}) {
				out = append(out, b.Cause.Act)
			}
		}
		return out
	}
}

// A control that the machine is already as it asks for is answered as one that was carried out.
func TestIPMIControlSatisfied(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface"))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	done := since(r.n.Machine())
	l.chassis("up when on", s, 0, chassisControl, chassisUp)
	resetAs(t, r, "ForceOff")
	advancedBy(t, r.n, "2s")
	if got := done(); len(got) != 1 {
		t.Errorf("up when on, and then Redfish's power off, did %+v", got)
	}
	done = since(r.n.Machine())
	for _, c := range []byte{chassisDown, resetsChassis, chassisDiagnostic, chassisSoft} {
		l.chassis(fmt.Sprintf("control %d when off", c), s, 0, chassisControl, c)
	}
	advancedBy(t, r.n, "1m")
	if got := powerState(t, r); got != "Off" {
		t.Errorf("a system that is off is %s after every control but up and cycle", got)
	}
	if got := done(); len(got) != 0 {
		t.Errorf("a system that is off did %+v", got)
	}
}

// What is set of the identify state is set whole: nothing reads between a state and the next one that neither is. It is
// not parallel, as other tests would keep the readers from the instant between.
func TestIPMIIdentifyWhole(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", identifiable(true)...))
	ctl := r.n.Sim()
	table := ctl.IPMITable(t.Context(), func() error { return nil })
	lit := func() bool {
		got := ctl.Answer(t.Context(), &controller.Request{Method: "GET", Path: theSystem}, controller.Live(r.n.Machine().View()))
		return bytes.Contains(got.Body, []byte(`"LocationIndicatorActive":true`))
	}
	const readers = 4 // which a state set in two holds would let in between them
	reading := func(seen func() bool, set ...func() error) {
		t.Helper()
		testkit.Must(t, set[0]())
		done, stopped := make(chan struct{}), make(chan int, readers)
		for range readers {
			go func() {
				torn := 0
				for {
					if !seen() {
						torn++
					}
					select {
					case <-done:
						stopped <- torn
						return
					default:
					}
				}
			}()
		}
		for n := range 20000 {
			if err := set[n%len(set)](); err != nil {
				t.Error(err)
			}
		}
		close(done)
		torn := 0
		for range readers {
			torn += nodetest.Within(t, stopped)
		}
		if torn != 0 {
			t.Errorf("%d reads are of no state that was set", torn)
		}
	}
	timed := func() error { return table.Identify(true, time.Hour) }
	reading(lit, timed)
	reading(func() bool { return table.Chassis().Identify != ipmitable.IdentifyForced }, timed,
		func() error { return table.Identify(false, 0) })
}
