// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
)

// overIPMI is how the scenario of the steps given, which needs IPMI, ends on each machine of the test roost.
func overIPMI(t *testing.T, steps ...string) map[string]Result {
	t.Helper()
	return changed(t, nil, steps...)
}

// changed is overIPMI on the test roost with the changes given.
func changed(t *testing.T, changes []machines.Change, steps ...string) map[string]Result {
	t.Helper()
	body := "apiVersion: tyto/v1\nkind: Scenario\nneeds: [ipmi]\nsteps:\n  - " + strings.Join(steps, "\n  - ") + "\n"
	rs, err := ran(t, Options{Roost: machines.Crafted(t, append(changes,
		machines.Write("scenarios/t.yaml", body))...), Scenarios: []string{"t"}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Result{}
	for _, r := range rs {
		out[r.Machine] = r
	}
	return out
}

// serving are the machines of the test roost that serve IPMI over LAN.
var serving = []string{"counted", "desync", "host", "host-on", "stored", "surface"}

// asOperator are the members of a command in an operator's session, and info those of Get Session Info of that session.
const (
	asOperator = "login: admin, level: operator, "
	info       = asOperator + "netFn: 0x06, command: 0x3d, data: \"00\""
)

func TestIPMISteps(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-091", func(t *testing.T) {
		t.Run("a step runs in a session of its login at its level, and on no machine without IPMI", func(t *testing.T) {
			rs := overIPMI(t,
				"ipmi: {"+info+", save: [{name: handle, at: 0, length: 1}], "+
					"expect: {code: 0x00, at: {2: \"01\", 4: {mask: \"0f\", equal: \"03\"}}}}",
				"ipmi: {"+strings.Replace(info, "operator", "operator, suite: 3", 1)+", expect: {at: {2: \"02\"}}}",
				"ipmi: {"+info+", expect: {at: {0: {same: handle}, 2: \"02\"}}}",
				"operator: {act: clock-advance, body: {by: 1s}}",
				"ipmi: {"+info+", expect: {at: {2: \"01\"}}}")
			for name, r := range rs {
				if slices.Contains(serving, name) {
					want(t, r, Pass, "")
				} else {
					want(t, r, NotApplicable, whyNeeds)
				}
			}
			if len(rs) < 10 {
				t.Errorf("%d machines, want the test roost's", len(rs))
			}
		})
		t.Run("the completion code and the data are held to what the step expects", func(t *testing.T) {
			rs := overIPMI(t, "ipmi: {"+info+", expect: {code: 0xc7}}")
			rs2 := overIPMI(t, "ipmi: {"+info+", expect: {at: {4: {mask: \"0f\", equal: \"04\"}}}}")
			for _, name := range serving {
				want(t, rs[name], Fail, "step 0 check 0: code")
				want(t, rs2[name], Fail, "step 0 check 1: equals")
			}
		})
	})
	t.Run("the most data of a command is answered, under each suite", func(t *testing.T) {
		most := "netFn: 0x06, command: 0xff, data: \"" + strings.Repeat("a5", 512) + "\", expect: {code: 0xc1}"
		want(t, overIPMI(t, "ipmi: {login: admin, "+most+"}", "ipmi: {login: admin, suite: 3, "+most+"}")["surface"], Pass, "")
	})
	t.Run("a level over the channel's is a login refused, which leaves no session", func(t *testing.T) {
		rs := overIPMI(t, "ipmi: {login: admin, level: administrator, expect: {login: refused}}",
			"ipmi: {"+info+", expect: {at: {2: \"01\"}}}")
		want(t, rs["counted"], Pass, "")
		want(t, rs["surface"], Fail, "step 0 check 0: login")
	})
	t.Run("a password or a user that the node does not have is a login refused", func(t *testing.T) {
		rs := overIPMI(t, "ipmi: {login: {user: nobody, password: wrong-one}, expect: {login: refused}}",
			"request: {login: admin, method: POST, path: /redfish/v1/AccountService/Accounts, body: {UserName: op, "+
				"Password: the-password, RoleId: Operator, Enabled: true}}",
			"ipmi: {login: {user: op, password: wrong-one}, level: user, expect: {login: refused}}",
			"ipmi: {login: {user: op, password: the-password}, level: user, netFn: 6, command: 1}")
		want(t, rs["surface"], Pass, "")
	})
	t.Run("a session is of the suite that the step names", func(t *testing.T) {
		rs := changed(t, []machines.Change{machines.Replace("families/plain.yaml", "\ndefaults:\n",
			"\ndefaults:\n  ipmi: {cipherSuites: {value: [{id: 3}], from: manual}}\n")},
			"ipmi: {login: admin, suite: 3, netFn: 6, command: 1}", "ipmi: {login: admin, expect: {login: refused}}")
		want(t, rs["surface"], Pass, "")
	})
	const made = "request: {login: admin, method: POST, path: /redfish/v1/AccountService/Accounts, body: {UserName: op, " +
		"Password: the-password, RoleId: Operator, Enabled: true}, save: [{name: op, header: Location}]}"
	const held = "ipmi: {login: {user: op, password: the-password}, level: user, netFn: 6, command: 1}"
	t.Run("a step after one that ends the sessions of its user logs in afresh", func(t *testing.T) {
		password := func(p string) string {
			return "request: {login: admin, method: PATCH, path: \"{$op}\", body: {Password: " + p + "}}"
		}
		want(t, overIPMI(t, made, held, password("another-one"), password("the-password"), held,
			"request: {login: admin, method: DELETE, path: \"{$op}\"}",
			"ipmi: {login: {user: op, password: the-password}, level: user, expect: {login: refused}}")["surface"], Pass, "")
	})
	t.Run("wrong passwords lock the account where the family counts them", func(t *testing.T) {
		wrong := "ipmi: {login: {user: op, password: wrong-one}, level: user, expect: {login: refused}}"
		redfish := func(status string) string {
			return "request: {login: admin, method: POST, path: /redfish/v1/SessionService/Sessions, " +
				"body: {UserName: op, Password: the-password}, expect: {status: " + status + "}}"
		}
		counting := machines.Replace("families/plain.yaml", "\ndefaults:\n",
			"\ndefaults:\n  ipmi: {lockout: {value: true, from: manual}}\n")
		want(t, changed(t, []machines.Change{counting}, made, wrong, wrong, held, wrong, wrong, redfish("201"),
			wrong, wrong, wrong, redfish("401"),
			"ipmi: {login: {user: op, password: the-password}, level: user, expect: {login: refused}}",
			"operator: {act: clock-advance, body: {by: 31s}}", held)["surface"], Pass, "")
	})
	t.Run("a node with no room for a session refuses no login", func(t *testing.T) {
		rs := changed(t, []machines.Change{machines.Replace("families/plain.yaml", "\ndefaults:\n",
			"\ndefaults:\n  ipmi: {sessions: {cap: {value: 1, from: manual}}}\n")},
			"ipmi: {login: admin, netFn: 6, command: 1}", "ipmi: {login: admin, expect: {login: refused}}")
		want(t, rs["surface"], Fail, "step 1: session")
	})
	t.Run("a fault of the command that sets the level refuses no login", func(t *testing.T) {
		rs := overIPMI(t, "operator: {act: protocol-faults-add, body: {kind: ipmi-code, netFn: 6, command: 59, code: 192}}",
			"ipmi: {login: admin, expect: {login: refused}}")
		want(t, rs["surface"], Fail, "step 1: session")
	})
	t.Run("a command that is not answered is no login refused", func(t *testing.T) {
		const fault = "operator: {act: protocol-faults-add, body: {netFn: 6, kind: "
		const drop = fault + "ipmi-drop, command: "
		rs := overIPMI(t, drop+"1}}", "ipmi: {"+asOperator+"netFn: 6, command: 1}")
		want(t, rs["surface"], Fail, "step 1: transport")
		rs = overIPMI(t, fault+"ipmi-latency, command: 1, delay: 1s}}", "ipmi: {"+asOperator+"netFn: 6, command: 1}")
		want(t, rs["surface"], Fail, "step 1: transport")
		rs = overIPMI(t, drop+"59}}", "ipmi: {login: admin, expect: {login: refused}}")
		want(t, rs["surface"], Fail, "step 1: transport")
	})
}

// A run that ends with a step failed leaves no session on the node.
func TestIPMISessionsEnd(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t, machines.Write("scenarios/t.yaml", "apiVersion: tyto/v1\nkind: Scenario\nneeds: [ipmi]\nsteps:\n"+
		"  - ipmi: {"+info+"}\n  - ipmi: {login: admin, netFn: 6, command: 1, expect: {code: 1}}\n"))
	w := worldAt(t, dir)
	s, err := w.r.Scenario("t")
	if err != nil {
		t.Fatal(err)
	}
	e := servedOn(t, w, "surface", "b1")
	tg := e.target()
	if rep, err := scenario.Run(t.Context(), s, tg); err != nil || rep.Failure.Step != 1 {
		t.Fatalf("Run = %v, %v; want the second step failed", rep, err)
	}
	open, err := tg.IPMI.Open(t.Context(), operatorOn(tg))
	if err != nil {
		t.Fatal(err)
	}
	if code, data, err := open.Command(t.Context(), 0x06, 0x3d, []byte{0}); err != nil || code != 0 || data[2] != 1 {
		t.Errorf("Get Session Info = %#02x % x, %v; want one session, its own", code, data, err)
	}
	e.close()
	if err := e.lan.c.Close(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the console's connection closes with %v after the engine has closed, want %v", err, net.ErrClosed)
	}
	if tg := servedOn(t, w, "levels", "b1").target(); tg.IPMI != nil {
		t.Error("a machine that serves no IPMI has a console")
	}
}

func operatorOn(tg scenario.Target) scenario.IPMILogin {
	suite, _ := ipmi.LookupSuite(17)
	return scenario.IPMILogin{Login: tg.Admin, Level: ipmi.PrivilegeOperator, Suite: suite}
}

// A console reaches its node after a move to another bundle, as a bundle step makes.
func TestIPMIAfterMove(t *testing.T) {
	t.Parallel()
	const set = "platforms/levels/controllers/bmc/"
	e := servedOn(t, worldAt(t, machines.Crafted(t, machines.Replace(set+"L1.yaml", "stated:", "ipmi: {}\nstated:"),
		machines.Replace(set+"L2.yaml", "stated:", "ipmi: {}\nstated:"))), "levels", "b1")
	tg := e.target()
	for _, bundle := range []string{"b1", "b2"} {
		if bundle != "b1" {
			if err := e.Level(t.Context(), bundle); err != nil {
				t.Fatal(err)
			}
		}
		s, err := tg.IPMI.Open(t.Context(), operatorOn(tg))
		if err != nil {
			t.Fatalf("a login at %s = %v", bundle, err)
		}
		if code, data, err := s.Command(t.Context(), 0x06, 0x3d, []byte{0}); err != nil || code != 0 || data[2] != 1 {
			t.Errorf("Get Session Info at %s = %#02x % x, %v; want its own session alone", bundle, code, data, err)
		}
	}
}

// Whether the node answers a command is told while no time passes, though the command takes the node down.
func TestIPMISilence(t *testing.T) {
	t.Parallel()
	e := servedOn(t, worldAt(t, machines.Crafted(t)), "surface", "b1")
	tg := e.target()
	e.lan.clk = clock.NewDriven(time.Unix(0, 0))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second) // which a wait on the clock ends with
	defer cancel()
	login := operatorOn(tg)
	login.Level = ipmi.PrivilegeAdministrator
	s, err := tg.IPMI.Open(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := e.Operate(ctx, "protocol-faults-add", []byte(`{"kind":"ipmi-drop","count":1}`))
	if err != nil || code != 200 {
		t.Fatalf("the fault was answered %d, %v", code, err)
	}
	if _, _, err := s.Command(ctx, 0x06, 0x01, nil); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("a command dropped = %v, want %v", err, ipmiclient.ErrSilent)
	}
	const coldReset = 0x02
	if code, _, err := s.Command(ctx, 0x06, coldReset, nil); err != nil || code != 0 {
		t.Errorf("a cold reset = %#02x, %v", code, err)
	}
}

// A firmware may answer a ping at once, ahead of a command it is still working on, whatever enterprise its pong names: a
// console of an emulated node sends it no ping, and waits for the answer.
func TestIPMIPongFirst(t *testing.T) {
	t.Parallel()
	for _, other := range []bool{false, true} {
		w := worldAt(t, machines.Crafted(t))
		e := servedOn(t, w, "surface", "b1")
		w.emu = emulation()
		tg := e.target()
		e.lan.at = pongingFirst(t, e.cur.n.IPMIAddr(), other)
		login := operatorOn(tg)
		login.Login = scenario.Login{User: adminUser, Password: adminPass}
		s, err := tg.IPMI.Open(t.Context(), login)
		if err != nil {
			t.Errorf("other enterprise %v: a login = %v", other, err)
			continue
		}
		if code, data, err := s.Command(t.Context(), 0x06, 0x3d, []byte{0}); err != nil || code != 0 || len(data) < 3 {
			t.Errorf("other enterprise %v: Get Session Info = %#02x % x, %v; want its answer", other, code, data, err)
		}
	}
}

// pongingFirst is the address of a relay to the node at node that answers each ping itself, before the node has answered
// what came ahead of it, with the enterprise number of ASF in its header, or another where other.
func pongingFirst(t *testing.T, node net.Addr, other bool) net.Addr {
	t.Helper()
	front, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.Dial("udp", node.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { front.Close(); back.Close() })
	peer := make(chan net.Addr, 1)
	go func() {
		b := make([]byte, 1<<16)
		for {
			k, from, err := front.ReadFrom(b)
			if err != nil {
				return
			}
			select {
			case peer <- from:
			default:
			}
			if d, err := ipmi.Decode(b[:k], k); err == nil {
				if p, ok := d.(ipmi.Ping); ok {
					pong, _ := ipmi.Encode(ipmi.Pong{Tag: p.Tag, Enterprise: ipmi.ASFEnterprise, Entities: ipmi.EntitiesIPMI})
					if other {
						slices.Reverse(pong[4:8])
					}
					_, _ = front.WriteTo(pong, from)
					continue
				}
			}
			_, _ = back.Write(b[:k])
		}
	}()
	go func() {
		b := make([]byte, 1<<16)
		to := <-peer
		for {
			k, err := back.Read(b)
			if err != nil {
				return
			}
			_, _ = front.WriteTo(b[:k], to)
		}
	}()
	return front.LocalAddr()
}

// A login that a cancelled run gives up as its level is set leaves no session on the node.
func TestIPMICancelled(t *testing.T) {
	t.Parallel()
	tg := servedOn(t, worldAt(t, machines.Crafted(t)), "surface", "b1").target()
	s, err := tg.IPMI.Open(t.Context(), operatorOn(tg))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, sent := tg.IPMI.(*console).c, 0
	client.Outgoing = func(b []byte) [][]byte {
		if sent++; sent == 4 { // after the three messages of the setup
			cancel()
		}
		return [][]byte{b}
	}
	if _, err := tg.IPMI.Open(ctx, operatorOn(tg)); !errors.Is(err, context.Canceled) {
		t.Errorf("Open = %v, want the cancel", err)
	}
	if _, data, err := s.Command(t.Context(), 0x06, 0x3d, []byte{0}); err != nil || data[2] != 1 {
		t.Errorf("Get Session Info = % x, %v; want its own session alone", data, err)
	}
}

// What the node says of a user, a password, a level or a suite is a login refused, and all else that it may say is not.
func TestIPMIJudged(t *testing.T) {
	var statuses, codes []int
	for i := 1; i <= 0xff; i++ {
		if errors.Is(judged(ipmiclient.StatusError{Status: ipmi.Status(i)}), scenario.ErrRefused) {
			statuses = append(statuses, i)
		} else if err := judged(ipmiclient.StatusError{Status: ipmi.Status(i)}); !errors.Is(err, scenario.ErrUnopened) {
			t.Errorf("status %#02x = %v, want %v", i, err, scenario.ErrUnopened)
		}
		if errors.Is(judged(ipmiclient.CompletionError(i)), scenario.ErrRefused) {
			codes = append(codes, i)
		}
	}
	if want := []int{4, 5, 6, 7, 9, 0x0a, 0x0c, 0x0d, 0x0f, 0x10, 0x11}; !slices.Equal(statuses, want) {
		t.Errorf("the statuses %#02x refuse a login, want %#02x", statuses, want)
	}
	if want := []int{0x80, 0x81}; !slices.Equal(codes, want) {
		t.Errorf("the codes %#02x refuse a level, want %#02x", codes, want)
	}
	if err := judged(ipmiclient.ErrSilent); !errors.Is(err, ipmiclient.ErrSilent) {
		t.Errorf("silence = %v, want it told as it is", err)
	}
}
