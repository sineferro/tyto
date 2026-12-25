// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/scenario"
)

// scClient is a client that answers as told and keeps each call it is given and its arguments.
type scClient struct {
	calls []scenario.Call
	ran   [][]string
	out   scenario.Ran
	err   error
}

func (c *scClient) Run(_ context.Context, call scenario.Call, args ...string) (scenario.Ran, error) {
	c.calls = append(c.calls, call)
	c.ran = append(c.ran, args)
	return c.out, c.err
}

// lastArgs is what the last run was given.
func (c *scClient) lastArgs(t *testing.T) []string {
	t.Helper()
	if len(c.ran) == 0 {
		t.Fatal("the client never ran")
	}
	return c.ran[len(c.ran)-1]
}

// clientStep is a run of the client of a name, as basic, with the expect given.
func clientStep(name, expect string) string {
	return "  - client: {name: " + name + ", auth: basic, args: [x], expect: {" + expect + "}}\n"
}

// cStep is a run of the client c, given the rest of its members.
func cStep(opts string) string { return "  - client: {name: c, " + opts + "}\n" }

const clientAddr = "127.0.0.1:1"

func clientTarget(t *testing.T, clients map[string]scenario.Client) scenario.Target {
	t.Helper()
	tg := newSCBMC(t).target()
	tg.Clients, tg.ClientAddr = clients, clientAddr
	return tg
}

// oneClient is a target carrying one client, named c.
func oneClient(t *testing.T) (*scClient, scenario.Target) {
	t.Helper()
	c := &scClient{}
	return c, clientTarget(t, map[string]scenario.Client{"c": c})
}

func TestScenarioClients(t *testing.T) {
	t.Run("a step runs the client its name picks and no other", func(t *testing.T) {
		a := &scClient{out: scenario.Ran{Exit: 1}}
		b := &scClient{}
		tg := clientTarget(t, map[string]scenario.Client{"a": a, "b": b})
		scPassed(t, scRun(t, "", clientStep("b", "exit: 0")+clientStep("a", "exit: nonzero"), tg))
		if len(a.ran) != 1 || len(b.ran) != 1 {
			t.Errorf("a ran %d times and b %d, want once each", len(a.ran), len(b.ran))
		}
		scFailed(t, scRun(t, "", clientStep("b", "exit: nonzero"), tg), 0, -1, 0, "exit")
	})
	t.Run("a name no client carries, or a target with no address, fails the step, and none runs", func(t *testing.T) {
		a := &scClient{}
		tg := clientTarget(t, map[string]scenario.Client{"a": a})
		scFailed(t, scRun(t, "", clientStep("other", "exit: 0"), tg), 0, -1, -1, "unavailable")
		scFailed(t, scRun(t, "", clientStep("A", "exit: 0"), tg), 0, -1, -1, "unavailable")
		tg.ClientAddr = ""
		scFailed(t, scRun(t, "", clientStep("a", "exit: 0"), tg), 0, -1, -1, "unavailable")
		tg.Clients, tg.ClientAddr = nil, clientAddr
		scFailed(t, scRun(t, "", clientStep("a", "exit: 0"), tg), 0, -1, -1, "unavailable")
		if len(a.ran) != 0 {
			t.Errorf("a client ran %d times for a step it cannot take", len(a.ran))
		}
	})
	t.Run("a client that cannot run fails the step with no word of why", func(t *testing.T) {
		c, tg := oneClient(t)
		c.err = errors.New("PLANTED-ERROR")
		rep := scRun(t, "", cStep("auth: basic, args: [x]"), tg)
		scFailed(t, rep, 0, -1, -1, "transport")
		if strings.Contains(rep.String(), "PLANTED") {
			t.Errorf("the report %q quotes the client's error", rep)
		}
	})
	t.Run("a tool step runs the tool its name picks, from Tools only, and a name step never reaches a tool", func(t *testing.T) {
		tool, c := &scClient{out: scenario.Ran{Exit: 1}}, &scClient{}
		tg := clientTarget(t, map[string]scenario.Client{"c": c, "p": c})
		tg.Tools = map[string]scenario.Client{"p": tool, "q": c}
		step := "  - client: {tool: p, auth: basic, args: [x], expect: {exit: nonzero}}\n"
		scPassed(t, scRun(t, "", step, tg))
		if len(tool.ran) != 1 || len(c.ran) != 0 {
			t.Errorf("tool ran %d times and the client %d, want 1 and 0", len(tool.ran), len(c.ran))
		}
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: 0}"), tg))
		if len(tool.ran) != 1 || len(c.ran) != 1 {
			t.Errorf("tool ran %d times and the client %d, want 1 and 1", len(tool.ran), len(c.ran))
		}
	})
	t.Run("a tool the target lacks, or a target with no address, fails the step, and none runs", func(t *testing.T) {
		c := &scClient{}
		tg := clientTarget(t, map[string]scenario.Client{"p": c})
		tg.Tools = map[string]scenario.Client{"q": c}
		step := "  - client: {tool: p, auth: basic, args: [x], expect: {exit: 0}}\n"
		scFailed(t, scRun(t, "", step, tg), 0, -1, -1, "unavailable")
		tg.Tools = nil
		scFailed(t, scRun(t, "", "  - client: {tool: q, auth: basic, args: [x]}\n", tg), 0, -1, -1, "unavailable")
		tg.Tools, tg.ClientAddr = map[string]scenario.Client{"p": c}, ""
		scFailed(t, scRun(t, "", step, tg), 0, -1, -1, "unavailable")
		if len(c.ran) != 0 {
			t.Errorf("a tool ran %d times for a step it cannot take", len(c.ran))
		}
	})
	t.Run("a tool that times out or cannot run fails as the client does", func(t *testing.T) {
		c := &scClient{err: scenario.ErrTimeout}
		tg := clientTarget(t, nil)
		tg.Tools = map[string]scenario.Client{"p": c}
		step := "  - client: {tool: p, auth: basic, args: [x]}\n"
		scFailed(t, scRun(t, "", step, tg), 0, -1, -1, "timeout")
		c.err = errors.New("PLANTED-ERROR")
		rep := scRun(t, "", step, tg)
		scFailed(t, rep, 0, -1, -1, "transport")
		if strings.Contains(rep.String(), "PLANTED") {
			t.Errorf("the report %q quotes the tool's error", rep)
		}
	})
	t.Run("contains needs every text in the output, as bytes and by case, and quotes none", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte("PowerState On\nid=7")}
		pass := func(e string) { scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {"+e+"}"), tg)) }
		pass("contains: [PowerState]")
		pass("contains: [id=7, \"On\\nid\", Power]")
		pass("contains: [PowerState], excludes: [Off]")
		fail := func(e string, idx int) scenario.Report {
			rep := scRun(t, "", cStep("auth: basic, args: [x], expect: {"+e+"}"), tg)
			scFailed(t, rep, 0, -1, idx, "contains")
			return rep
		}
		fail("contains: [powerstate]", 0)
		if rep := fail("contains: [PowerState, PLANTED-ABSENT]", 1); strings.Contains(rep.String(), "PLANTED") {
			t.Errorf("the report %q quotes a text", rep)
		}
		fail("contains: [PowerState, \"id=7 \"]", 1)
		fail("exit: 0, contains: [nowhere]", 1)
		c.out = scenario.Ran{}
		fail("contains: [x]", 0)
	})
	t.Run("a placeholder of contains is filled in, from a saved value too", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte("PowerState On")}
		scPassed(t, scRun(t, "with: {k: On}\n", cStep("auth: basic, args: [x], expect: {contains: [\"State {k}\"]}"), tg))
		scFailed(t, scRun(t, "with: {k: Off}\n", cStep("auth: basic, args: [x], expect: {contains: [\"State {k}\"]}"), tg),
			0, -1, 0, "contains")
		save := cStep("auth: basic, args: [x], save: [{name: v, at: /V}]")
		c.out = scenario.Ran{Out: []byte(`{"V":"Sta"}`)}
		scPassed(t, scRun(t, "", save+cStep("auth: basic, args: [x], expect: {contains: [\"{$v}\"]}"), tg))
		whole := cStep("auth: basic, args: [x], save: [{name: v, answer: true}]")
		scFailed(t, scRun(t, "", whole+cStep("auth: basic, args: [x], expect: {contains: [\"{$v}\"]}"), tg), 1, -1, 0, "contains")
		c.out = scenario.Ran{Out: []byte(`{"V":"zzz"}`)}
		scFailed(t, scRun(t, "", save+cStep("auth: basic, args: [x], expect: {contains: [\"{$v}te\"]}"), tg),
			1, -1, 0, "contains")
	})
	t.Run("a placeholder of excludes is filled in, and one that cannot be fails", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte(`{"V":"on"}`)}
		save := cStep("auth: basic, args: [x], save: [{name: v, at: /V}, {name: whole, answer: true}]")
		excludes := func(s string) string { return save + cStep("auth: basic, args: [x], expect: {excludes: [\""+s+"\"]}") }
		scPassed(t, scRun(t, "", excludes("{$v}ward"), tg))
		scFailed(t, scRun(t, "", excludes("{$v}"), tg), 1, -1, 0, "excludes")
		scFailed(t, scRun(t, "", excludes("{$whole}"), tg), 1, -1, 0, "excludes")
	})
	t.Run("a client that times out fails the step as a timeout, and any other error as transport", func(t *testing.T) {
		c, tg := oneClient(t)
		c.err = fmt.Errorf("PLANTED-ERROR: %w", scenario.ErrTimeout)
		rep := scRun(t, "", cStep("auth: basic, args: [x]"), tg)
		scFailed(t, rep, 0, -1, -1, "timeout")
		if strings.Contains(rep.String(), "PLANTED") {
			t.Errorf("the report %q quotes the client's error", rep)
		}
		c.err = context.DeadlineExceeded
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x]"), tg), 0, -1, -1, "transport")
	})
	t.Run("a run is judged by its exit, its status and its body, and is given the step's arguments", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Status: 200, Out: []byte(`{"Id":"x"}`)}
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [Systems, list], expect: {exit: 0, status: 200, at: {/Id: x}}"), tg))
		if got := c.lastArgs(t); !slices.Equal(got, []string{"Systems", "list"}) {
			t.Errorf("args %q", got)
		}
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {at: {/Id: y}}"), tg), 0, -1, 0, "equals")
		c.out = scenario.Ran{Exit: 1, Status: 401}
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: nonzero, status: 401}"), tg))
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: 0}"), tg), 0, -1, 0, "exit")
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: nonzero, status: 200}"), tg), 0, -1, 0, "status")
	})
	t.Run("excludes and a capture are judged on the body, with a path of their own", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte(`{"Id":"x"}`)}
		n := newSCNode()
		n.captured["/redfish/v1/Plain"] = []byte(`{"Id": "x"}`)
		tg.Bench = n
		both := "expect: {excludes: [nowhere], captured: {json: /redfish/v1/Plain}}"
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], "+both), tg))
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {excludes: [Id]}"), tg), 0, -1, 0, "excludes")
		n.captured["/redfish/v1/Plain"] = []byte(`{"Id": "y"}`)
		scFailed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {captured: {json: /redfish/v1/Plain}}"), tg),
			0, -1, 0, "captured")
	})
	t.Run("the call is the target's address and admin by Basic, unless the step names a session, a login or a token",
		func(t *testing.T) {
			c, tg := oneClient(t)
			admin := tg.Admin
			c.out = scenario.Ran{Out: []byte(`{"X-Auth-Token":"T1"}`)}
			steps := cStep("auth: basic, args: [x], save: [{name: tok, at: /X-Auth-Token}]") +
				cStep("auth: session, args: [x]") +
				cStep("auth: session, login: {user: \"{u}\", password: p}, args: [x]") +
				cStep("auth: basic, login: {user: carol, password: q}, args: [x]") +
				cStep("auth: token, token: \"{$tok}\", args: [x]")
			scPassed(t, scRun(t, "with: {u: bob}\n", steps, tg))
			want := []scenario.Call{
				{Addr: clientAddr, Login: admin, Auth: "Basic"},
				{Addr: clientAddr, Login: admin, Auth: "Session"},
				{Addr: clientAddr, Login: scenario.Login{User: "bob", Password: "p"}, Auth: "Session"},
				{Addr: clientAddr, Login: scenario.Login{User: "carol", Password: "q"}, Auth: "Basic"},
			}
			if len(c.calls) != 5 || !slices.Equal(c.calls[:4], want) {
				t.Fatalf("calls %+v, want %+v and a token", c.calls, want)
			}
			if tok := c.calls[4]; tok.Token != "T1" || tok.Addr != clientAddr {
				t.Errorf("the token's call %+v, want the saved token T1 at %s", tok, clientAddr)
			}
		})
	t.Run("a substituted value that begins with a dash is refused, argument or token; a literal one is not", func(t *testing.T) {
		c, tg := oneClient(t)
		c.out = scenario.Ran{Out: []byte(`{"V":"-x","W":"x-","T":"-t"}`)}
		save := cStep("auth: basic, args: [x], save: [{name: v, at: /V}, {name: w, at: /W}, {name: tk, at: /T}]")
		scFailed(t, scRun(t, "", save+cStep("auth: basic, args: [x, \"{$v}\"]"), tg), 1, -1, -1, "substitution")
		scFailed(t, scRun(t, "", save+cStep("auth: token, token: \"{$tk}\", args: [x]"), tg), 1, -1, -1, "substitution")
		scPassed(t, scRun(t, "", save+cStep("auth: basic, args: [x, \"{$w}\", \"a{$v}\"]"), tg))
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x, -I, \"1\"]"), tg))
		if got := c.lastArgs(t); !slices.Equal(got, []string{"x", "-I", "1"}) {
			t.Fatalf("args %q", got)
		}
	})
	t.Run("a saved URL or option never reaches the client, so its login never reaches another listener", func(t *testing.T) {
		c, tg := oneClient(t)
		bmc := newSCBMC(t)
		bmc.res["/redfish/v1/Evil"] = `{"Url":"http://192.0.2.1:9/x","Cluster":"a-vr192.0.2.1:9","Slashes":"//192.0.2.1:9/x",` +
			`"Path":"/redfish/v1/Systems/1","Word":"Once"}`
		tg.Client, tg.Redfish = bmc.target().Client, bmc.target().Redfish
		save := func(name string) string {
			return ses(get("/redfish/v1/Evil", "save: [{name: v, at: /"+name+"}]"))
		}
		for _, name := range []string{"Url", "Cluster", "Slashes"} {
			scFailed(t, scRun(t, "", save(name)+cStep("auth: basic, args: [raw, GET, \"{$v}\"]"), tg), 1, -1, -1, "substitution")
		}
		if len(c.ran) != 0 {
			t.Errorf("the client was run with a saved URL or option: %q", c.ran)
		}
		for _, name := range []string{"Path", "Word"} {
			scPassed(t, scRun(t, "", save(name)+cStep("auth: basic, args: [raw, GET, \"{$v}\"]"), tg))
		}
		if len(c.ran) != 2 || c.ran[0][2] != "/redfish/v1/Systems/1" || c.ran[1][2] != "Once" {
			t.Errorf("args %q, want the saved path and then the saved word", c.ran)
		}
	})
	t.Run("data is given to the client beside its arguments, its placeholders substituted and typed", func(t *testing.T) {
		c, tg := oneClient(t)
		steps := cStep("auth: basic, args: [raw, PATCH, \"{system}\"], data: {Order: \"{list}\", N: 1, Who: \"a{who}\"}")
		scPassed(t, scRun(t, "roles: [system]\nwith: {list: [x, y], who: z}\n", steps, tg))
		want := []string{"raw", "PATCH", "/redfish/v1/Systems/1"}
		if got := c.lastArgs(t); !slices.Equal(got, want) {
			t.Fatalf("args %q, want %q", got, want)
		}
		if got := c.calls[len(c.calls)-1].Data; got != `{"Order":["x","y"],"N":1,"Who":"az"}` {
			t.Fatalf("data %q", got)
		}
	})
	t.Run("a step without data gives none, and its arguments are all arguments", func(t *testing.T) {
		c, tg := oneClient(t)
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x, y]"), tg))
		if got := c.calls[len(c.calls)-1]; got.Data != "" || !slices.Equal(c.lastArgs(t), []string{"x", "y"}) {
			t.Fatalf("call %+v, args %q", got, c.lastArgs(t))
		}
	})
	t.Run("an argument that substitutes to more than 256 bytes is refused", func(t *testing.T) {
		c, tg := oneClient(t)
		long := func(n int) string { return "with: {a: " + strings.Repeat("a", n) + "}\n" }
		scPassed(t, scRun(t, long(256), cStep("auth: basic, args: [\"{a}\"]"), tg))
		scFailed(t, scRun(t, long(257), cStep("auth: basic, args: [\"{a}\"]"), tg), 0, -1, -1, "substitution")
		if len(c.ran) != 1 {
			t.Errorf("the client ran %d times, want only for the argument within the bound", len(c.ran))
		}
	})
	t.Run("the status a client reports is the status judged", func(t *testing.T) {
		c := &scClient{out: scenario.Ran{Status: 404}}
		tg := clientTarget(t, map[string]scenario.Client{"c": c})
		scPassed(t, scRun(t, "", clientStep("c", "status: 404"), tg))
		scFailed(t, scRun(t, "", clientStep("c", "status: 200"), tg), 0, -1, 0, "status")
	})
	t.Run("output of 4 MiB is judged, and one byte more, or a run its client cut, fails as bound exceeded", func(t *testing.T) {
		c, tg := oneClient(t)
		step := cStep("auth: basic, args: [x], expect: {exit: 0}")
		for _, ran := range []scenario.Ran{{Out: make([]byte, 4<<20)}, {Err: make([]byte, 4<<20)}} {
			c.out = ran
			scPassed(t, scRun(t, "", step, tg))
		}
		for _, ran := range []scenario.Ran{{Out: make([]byte, 4<<20+1)}, {Err: make([]byte, 4<<20+1)}, {Cut: true}} {
			c.out = ran
			scFailed(t, scRun(t, "", step, tg), 0, -1, -1, "bound exceeded")
		}
	})
}
