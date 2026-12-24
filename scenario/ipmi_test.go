// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/scenario"
)

// A scenario with a command under a suite that is not served fails at its step before any step is run.
func TestIPMISuiteNotServed(t *testing.T) {
	const first = "  - request: {login: admin, method: GET, path: /redfish/v1/Plain}\n"
	for name, step := range map[string]string{
		"a command": cmd(", suite: 4"),
		"a wait":    "  - wait: {polls: 1, ipmi: {login: admin, netFn: 6, command: 1, suite: 19}, expect: {code: 0}}\n",
		"a login":   "  - ipmi: {login: {user: a, password: b}, suite: 4, expect: {login: refused}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			b, c := newSCBMC(t), &scConsole{}
			tg := b.target()
			tg.IPMI = c
			scFailed(t, scRun(t, scNeeds, first+cmd("")+step, tg), 2, -1, -1, "suite")
			c.wantLog(t)
			if got := b.sent(); len(got) != 0 {
				t.Errorf("the service was sent %v", got)
			}
		})
	}
}

// scConsole is a console whose node takes the password pw at any level but a callback's, and answers as answer says. It
// tells what was asked of it, in order, in log.
type scConsole struct {
	log    []string
	answer func(data []byte) (uint8, []byte, error)
	down   error // what every login fails with
	opened int
	opens  func()                          // told of each session as it opens
	closes func(ctx context.Context) error // how the node takes a close
}

func (c *scConsole) Open(_ context.Context, l scenario.IPMILogin) (scenario.IPMISession, error) {
	if c.down != nil {
		return nil, c.down
	}
	if l.Password != scPW || l.Level == 1 {
		return nil, fmt.Errorf("of PLANTED-LOGIN: %w", scenario.ErrRefused)
	}
	c.opened++
	s := scSession{c, fmt.Sprintf("%s@%d/%d", l.User, l.Level, l.Suite.ID)}
	c.log = append(c.log, "open "+s.name)
	if c.opens != nil {
		c.opens()
	}
	return s, nil
}

type scSession struct {
	c    *scConsole
	name string
}

func (s scSession) Command(_ context.Context, netFn, command uint8, data []byte) (uint8, []byte, error) {
	s.c.log = append(s.c.log, fmt.Sprintf("%s %02x%02x %x", s.name, netFn, command, data))
	if s.c.answer == nil {
		return 0, []byte{0x20, 0x8f, 0x00, 0x01}, nil
	}
	return s.c.answer(data)
}

func (s scSession) Close(ctx context.Context) error {
	if ctx.Err() != nil {
		s.c.log = append(s.c.log, "a close that is cancelled")
	}
	s.c.log = append(s.c.log, "close "+s.name)
	if s.c.closes != nil {
		return s.c.closes(ctx)
	}
	return nil
}

// overIPMI is the target of a run whose machine serves IPMI by c.
func overIPMI(t *testing.T, c *scConsole) scenario.Target {
	t.Helper()
	tg := newSCBMC(t).target()
	tg.IPMI = c
	return tg
}

const scNeeds = "needs: [ipmi]\nwith: {who: oper, long: \"" + "123456789012345678901" + "\"}\n"

// cmd is a step of one command with the members given beside its login, which is admin's.
func cmd(rest string) string { return "  - ipmi: {login: admin, netFn: 6, command: 1" + rest + "}\n" }

func (c *scConsole) wantLog(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(c.log, want) {
		t.Errorf("the console was asked\n%s\nwant\n%s", strings.Join(c.log, "\n"), strings.Join(want, "\n"))
	}
}

func TestIPMISessions(t *testing.T) {
	t.Run("a login's session is kept for the ipmi steps right after it, and each is closed at the end", func(t *testing.T) {
		c := &scConsole{}
		scPassed(t, scRun(t, scNeeds, cmd("")+cmd(", data: \"0a\"")+
			cmd(", level: operator, suite: 3")+
			"  - ipmi: {login: {user: \"{who}\", password: pw}, netFn: 0, command: 2}\n"+cmd(""), overIPMI(t, c)))
		c.wantLog(t, "open admin@4/17", "admin@4/17 0601 ", "admin@4/17 0601 0a", "open admin@3/3", "admin@3/3 0601 ",
			"open oper@4/17", "oper@4/17 0002 ", "admin@4/17 0601 ", "close oper@4/17", "close admin@3/3", "close admin@4/17")
	})
	t.Run("none is kept over a step of another kind, which may end it on the node", func(t *testing.T) {
		for name, step := range map[string]string{
			"a session":           ses(get("/redfish/v1/Plain", "")),
			"a client's run":      clientStep("c", "exit: 0"),
			"an act":              "  - operator: {act: clock-advance, body: {by: 1h}}\n",
			"a wait":              "  - wait: {request: " + get("/redfish/v1/Plain", "") + ", expect: {outcome: ok}, polls: 1}\n",
			"a move to a bundle":  "  - bundle: {bundle: b2}\n",
			"a wait for an ipmi ": "  - wait: {ipmi: {login: admin, netFn: 6, command: 1}, expect: {code: 0}, polls: 1}\n",
		} {
			c := &scConsole{}
			n := newSCNode()
			n.level = func(string) error { return nil }
			tg := overIPMI(t, c)
			tg.Bench, tg.Clients, tg.ClientAddr = n, map[string]scenario.Client{"c": &scClient{}}, clientAddr
			scPassed(t, scRun(t, scNeeds, cmd("")+step+cmd(""), tg))
			if c.opened < 2 || len(c.log) < 3 || c.log[2] != "close admin@4/17" {
				t.Errorf("%s: the console was asked %q", name, c.log)
			}
		}
	})
	t.Run("a session is of its password too", func(t *testing.T) {
		as := func(password string) string {
			return "  - ipmi: {login: {user: oper, password: " + password + "}, netFn: 6, command: 1}\n"
		}
		scFailed(t, scRun(t, scNeeds, as("pw")+as("wrong"), overIPMI(t, &scConsole{})), 1, -1, -1, "login")
	})
	two := cmd("") + cmd(", level: operator")
	opened := []string{"open admin@4/17", "admin@4/17 0601 ", "open admin@3/17", "admin@3/17 0601 ", "close admin@3/17"}
	t.Run("one that the node has ended keeps it from no other", func(t *testing.T) {
		c := &scConsole{closes: func(context.Context) error { return errors.New("PLANTED-ANSWER") }}
		scPassed(t, scRun(t, scNeeds, two, overIPMI(t, c)))
		c.wantLog(t, append(opened, "close admin@4/17")...)
	})
	t.Run("a node that answers nothing is given up at the first, within a second", func(t *testing.T) {
		c := &scConsole{closes: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		tg := overIPMI(t, c)
		synctest.Test(t, func(t *testing.T) { // the bound is the context's, of no clock that is given
			from := time.Now()
			scPassed(t, scRun(t, scNeeds, two, tg))
			if took := time.Since(from); took > time.Second {
				t.Errorf("the run took %v", took)
			}
		})
		c.wantLog(t, opened...)
	})
	t.Run("a step that fails closes them", func(t *testing.T) {
		c := &scConsole{answer: func([]byte) (uint8, []byte, error) { return 0xc1, nil, nil }}
		scFailed(t, scRun(t, scNeeds, cmd(""), overIPMI(t, c)), 0, -1, 0, "code")
		c.wantLog(t, "open admin@4/17", "admin@4/17 0601 ", "close admin@4/17")
	})
	t.Run("a run that is cancelled closes them", func(t *testing.T) {
		ctx, cancel := context_WithCancel(t)
		c := &scConsole{answer: func([]byte) (uint8, []byte, error) { cancel(); return 0, nil, ctx.Err() }}
		if _, err := scenario.Run(ctx, scn(t, scNeeds, cmd("")), overIPMI(t, c)); !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want the cancel", err)
		}
		c.wantLog(t, "open admin@4/17", "admin@4/17 0601 ", "close admin@4/17")
	})
	t.Run("a panic closes them", func(t *testing.T) {
		c := &scConsole{answer: func([]byte) (uint8, []byte, error) { panic("broken") }}
		func() {
			defer func() { _ = recover() }()
			_, _ = scenario.Run(t.Context(), scn(t, scNeeds, cmd("")), overIPMI(t, c))
		}()
		c.wantLog(t, "open admin@4/17", "admin@4/17 0601 ", "close admin@4/17")
	})
}

func TestIPMILoginRefused(t *testing.T) {
	step := func(password string) string {
		return "  - ipmi: {login: {user: oper, password: " + password + "}, expect: {login: refused}}\n"
	}
	t.Run("a login that is refused passes", func(t *testing.T) {
		scPassed(t, scRun(t, scNeeds, step("wrong"), overIPMI(t, &scConsole{})))
	})
	t.Run("one that holds fails and is closed, though a session of it is open", func(t *testing.T) {
		c := &scConsole{}
		scFailed(t, scRun(t, scNeeds, "  - ipmi: {login: {user: oper, password: pw}, netFn: 6, command: 1}\n"+step("pw"),
			overIPMI(t, c)), 1, -1, -1, "login")
		c.wantLog(t, "open oper@4/17", "oper@4/17 0601 ", "open oper@4/17", "close oper@4/17", "close oper@4/17")
	})
	t.Run("one that holds is closed though the run is cancelled", func(t *testing.T) {
		ctx, cancel := context_WithCancel(t)
		c := &scConsole{opens: cancel}
		if _, err := scenario.Run(ctx, scn(t, scNeeds, step("pw")), overIPMI(t, c)); !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want the cancel", err)
		}
		c.wantLog(t, "open oper@4/17", "close oper@4/17")
	})
	t.Run("one that is not answered, or is for another reason, fails", func(t *testing.T) {
		for why, err := range map[string]error{"transport": errors.New("PLANTED-ANSWER"),
			"session": fmt.Errorf("PLANTED-ANSWER: %w", scenario.ErrUnopened)} {
			scFailed(t, scRun(t, scNeeds, step("wrong"), overIPMI(t, &scConsole{down: err})), 0, -1, -1, why)
		}
	})
}

func TestIPMIFails(t *testing.T) {
	long := func([]byte) (uint8, []byte, error) { return 0, make([]byte, scenariofile.MaxIPMIData+1), nil }
	lost := func([]byte) (uint8, []byte, error) { return 0, nil, errors.New("PLANTED-ANSWER") }
	half := strings.Repeat("{$whole}", 2)
	whole := func([]byte) (uint8, []byte, error) { return 0, make([]byte, scenariofile.MaxIPMIData), nil }
	for _, c := range []struct {
		name, steps string
		console     *scConsole
		at          int
		why         string
	}{
		{"a machine that serves no IPMI", cmd(""), nil, 0, "unavailable"},
		{"a login refused on a machine that serves no IPMI", "  - ipmi: {login: admin, expect: {login: refused}}\n", nil, 0,
			"unavailable"},
		{"a login that is refused", cmd(", level: callback"), &scConsole{}, 0, "login"},
		{"a login that is not answered", cmd(""), &scConsole{down: errors.New("PLANTED-ANSWER")}, 0, "transport"},
		{"a session that the node has no room for", cmd(""), &scConsole{down: scenario.ErrUnopened}, 0, "session"},
		{"a command that is not answered", cmd(""), &scConsole{answer: lost}, 0, "transport"},
		{"an answer past the bound", cmd(""), &scConsole{answer: long}, 0, "bound exceeded"},
		{"data past the bound once filled in", cmd(", save: [{name: whole, at: 0}]") + cmd(", data: \""+half+"\""),
			&scConsole{answer: whole}, 1, "bound exceeded"},
		{"data of a saved value that is a number", ses(get("/redfish/v1/Systems/1", "save: [{name: n, at: /N}]")) +
			cmd(", data: \"00{$n}\""), &scConsole{}, 1, "substitution"},
		{"a user past the bytes of a name once filled in",
			"  - ipmi: {login: {user: \"{long}\", password: pw}, netFn: 6, command: 1}\n", &scConsole{}, 0, "substitution"},
		{"a password past its bytes once filled in",
			"  - ipmi: {login: {user: a, password: \"{long}\"}, expect: {login: refused}}\n", &scConsole{}, 0, "substitution"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tg := newSCBMC(t).target()
			if c.console != nil {
				tg.IPMI = c.console
			}
			scFailed(t, scRun(t, scNeeds, c.steps, tg), c.at, -1, -1, c.why)
		})
	}
	t.Run("a password of the node's own account past the bytes of one is the node's to refuse", func(t *testing.T) {
		tg := overIPMI(t, &scConsole{})
		tg.Admin.Password = strings.Repeat("p", scenariofile.MaxIPMIPassword+1)
		scFailed(t, scRun(t, scNeeds, cmd(""), tg), 0, -1, -1, "login")
	})
	t.Run("a run of more commands than a run may have", func(t *testing.T) {
		sent := 0
		c := &scConsole{answer: func([]byte) (uint8, []byte, error) {
			if sent++; sent%1024 != 0 {
				return 1, nil, nil
			}
			return 0, nil, nil
		}}
		tg := overIPMI(t, c)
		tg.Bench = newSCNode()
		wait := "  - wait: {ipmi: {login: admin, netFn: 6, command: 1}, expect: {code: 0}, polls: 1024, every: 1s}\n"
		scFailed(t, scRun(t, scNeeds, strings.Repeat(wait, 4)+cmd(""), tg), 4, -1, -1, "bound exceeded")
		if sent != 4096 {
			t.Errorf("%d commands were sent, want 4096", sent)
		}
	})
}

func TestIPMIExpect(t *testing.T) {
	t.Parallel()
	answer := []byte{0x20, 0x8f, 0x00, 0x01}
	for _, c := range []struct {
		expect string
		check  int
		why    string // none for a pass
	}{
		{"{code: 0xc1}", 0, "code"},
		{"{length: 4}", 0, ""},
		{"{length: 3}", 1, "length"},
		{"{at: {0: \"20\", 2: \"0001\"}}", 0, ""},
		{"{at: {1: \"8F\"}}", 0, ""},
		{"{at: {1: \"20\"}}", 1, "equals"},
		{"{at: {3: \"0100\"}}", 1, "equals"},
		{"{at: {4: {not: \"00\"}}}", 1, "not"},
		{"{at: {10: {not: \"00\"}}}", 1, "not"},
		{"{at: {3: {not: \"0000\"}}}", 1, "not"},
		{"{at: {3: {not: \"00\"}}}", 0, ""},
		{"{at: {3: {not: \"01\"}}}", 1, "not"},
		{"{at: {2: {oneOf: [\"01\", \"0001\"]}}}", 0, ""},
		{"{at: {2: {oneOf: [\"01\", \"0002\"]}}}", 1, "oneOf"},
		{"{at: {2: {same: two}}}", 0, ""},
		{"{at: {1: {same: two}}}", 1, "same"},
		{"{at: {1: {same: text}}}", 1, "substitution"},
		{"{at: {0: {not: \"{$number}\"}}}", 1, "substitution"},
		{"{at: {0: {oneOf: [\"20\", \"{$number}\"]}}}", 1, "substitution"},
		{"{at: {2: \"{$two}\"}}", 0, ""},
		{"{at: {0: {same: whole}}}", 0, ""},
		{"{at: {1: {mask: \"0f\", equal: \"ff\"}}}", 0, ""},
		{"{at: {1: {mask: \"7f\", equal: \"1f\"}}}", 1, "equals"},
		{"{at: {1: {not: \"0f\", mask: \"0f\"}}}", 1, "not"},
		{"{at: {1: {not: \"0f\", mask: \"80\"}}}", 0, ""},
		{"{at: {1: {mask: \"0f01\", equal: \"0f02\"}}}", 0, ""},
		{"{at: {2: {mask: \"ff\", same: two}}}", 1, "same"},
		{"{at: {2: {mask: \"ff01\", same: two}}}", 0, ""},
		{"{length: 4, at: {3: \"01\", 0: \"21\", 2: \"01\"}}", 2, "equals"},
		{"{at: {10: {not: \"00\"}, 2: {oneOf: [\"01\"]}}}", 1, "oneOf"},
	} {
		t.Run(c.expect, func(t *testing.T) {
			tg := overIPMI(t, &scConsole{answer: func([]byte) (uint8, []byte, error) { return 0, answer, nil }})
			saves := "save: [{name: text, at: /PowerState}, {name: number, at: /N}]"
			rep := scRun(t, scNeeds, ses(get("/redfish/v1/Systems/1", saves))+
				cmd(", save: [{name: two, at: 2, length: 2}, {name: whole, at: 0}]")+cmd(", expect: "+c.expect), tg)
			if c.why == "" {
				scPassed(t, rep)
				return
			}
			scFailed(t, rep, 2, -1, c.check, c.why)
		})
	}
	t.Run("a code but none is judged with no expect, and met where it is expected", func(t *testing.T) {
		tg := overIPMI(t, &scConsole{answer: func([]byte) (uint8, []byte, error) { return 0xc1, []byte{7}, nil }})
		scPassed(t, scRun(t, scNeeds, cmd(", expect: {code: 0xc1, at: {0: \"07\"}}"), tg))
		scFailed(t, scRun(t, scNeeds, cmd(", expect: {at: {0: \"07\"}}"), tg), 0, -1, 0, "code")
	})
}

func TestIPMISave(t *testing.T) {
	c := &scConsole{}
	scPassed(t, scRun(t, scNeeds, cmd(", save: [{name: mid, at: 1, length: 2}, {name: end, at: 3}]")+
		cmd(", data: \"{$end}ff{$mid}\""), overIPMI(t, c)))
	if got := c.log[2]; got != "admin@4/17 0601 01ff8f00" {
		t.Errorf("the bytes saved were sent as %q", got)
	}
	tg := overIPMI(t, c)
	full := newSCBMC(t)
	full.res["/redfish/v1/Big"] = `"` + strings.Repeat("a", 64<<10-2) + `"`
	tg.Client, tg.Redfish = full.srv.Client(), full.srv.URL
	var saves []string
	for i := range 16 { // 1 MiB, the most that a run saves
		saves = append(saves, fmt.Sprintf("{name: v%d, answer: true}", i))
	}
	scFailed(t, scRun(t, scNeeds, ses(get("/redfish/v1/Big", "save: ["+strings.Join(saves, ", ")+"]"))+
		cmd(", save: [{name: a, at: 0}]"), tg), 1, -1, -1, "bound exceeded")
	for _, save := range []string{"{name: a, at: 4}", "{name: a, at: 3, length: 2}"} {
		scFailed(t, scRun(t, scNeeds, cmd(", save: ["+save+"]"), overIPMI(t, &scConsole{})), 0, -1, -1, "save")
	}
}

func TestIPMIWait(t *testing.T) {
	run := func(polls int) (*scConsole, *scNode, scenario.Report) {
		c, n := &scConsole{}, newSCNode()
		c.answer = func([]byte) (uint8, []byte, error) { return 0, bytes.Repeat([]byte{1}, c.opened), nil }
		tg := overIPMI(t, c)
		tg.Bench = n
		return c, n, scRun(t, scNeeds, fmt.Sprintf("  - wait: {ipmi: {login: admin, netFn: 6, command: 1}, "+
			"expect: {length: 3}, polls: %d, every: 2s}\n", polls), tg)
	}
	c, n, rep := run(3)
	scPassed(t, rep)
	c.wantLog(t, slices.Repeat([]string{"open admin@4/17", "admin@4/17 0601 ", "close admin@4/17"}, 3)...)
	if got := n.advanced(); len(got) != 2 {
		t.Errorf("the clock advanced %v, want twice", got)
	}
	_, _, rep = run(2)
	scFailed(t, rep, 0, -1, 1, "wait bound")
}
