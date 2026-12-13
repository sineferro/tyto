// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// A roost of the json tool j, which takes basic, session and token and a body, and of the text tool x, which takes basic
// alone and no body; and the step that uses one of them.
func tlUsing(t *testing.T, step string, tools ...string) error {
	t.Helper()
	all := map[string]string{"j.yaml": tlWith(tlFull, "  src: probe\n", ""), "x.yaml": tlPre}
	for _, gone := range tools {
		delete(all, gone+".yaml")
	}
	return checks(tlRoost(t, all, map[string]string{"scenarios/s.yaml": scSteps("  - client: " + step + "\n")}))
}

func TestToolUse(t *testing.T) {
	for _, c := range []struct{ name, step string }{
		{"a json tool, with every check and save it allows",
			"{tool: j, auth: basic, args: [x], data: {a: 1}, expect: {exit: 0, at: {/a: 1}, " +
				"captured: {json: /redfish/v1, except: [/b]}, contains: [a], excludes: [b]}, " +
				"save: [{name: s, at: /a}, {name: w, answer: true}]}"},
		{"a json tool of a capture of bytes", "{tool: j, auth: basic, args: [x], expect: {captured: {bytes: /redfish/v1}}}"},
		{"a json tool of a token", "{tool: j, auth: token, token: t, args: [x]}"},
		{"a json tool of a session", "{tool: j, auth: session, login: admin, args: [x]}"},
		{"a text tool, with every check it allows", "{tool: x, auth: basic, args: [x], expect: {exit: nonzero, contains: [a], " +
			"excludes: [b], captured: {bytes: /redfish/v1}}}"},
		{"a text tool with an exit alone", "{tool: x, auth: basic, args: [x], expect: {exit: 0}}"},
		{"a built-in client of a tool's name", "{name: j, auth: basic, args: [x]}"},
	} {
		t.Run(c.name+" checks", func(t *testing.T) {
			if err := tlUsing(t, c.step); err != nil {
				t.Errorf("Check = %v", err)
			}
		})
	}
	for _, c := range []struct {
		name, step string
		want       error
	}{
		{"a tool the roost lacks", "{tool: gone, auth: basic, args: [x]}", roost.ErrNoTool},
		{"a tool named as its file is", "{tool: x.yaml, auth: basic, args: [x]}", roost.ErrNoTool},
		{"a tool named in other case", "{tool: J, auth: basic, args: [x]}", roost.ErrNoTool},
		{"an authentication the tool lacks", "{tool: x, auth: session, login: admin, args: [x]}", roost.ErrToolUse},
		{"a token the tool lacks", "{tool: x, auth: token, token: t, args: [x]}", roost.ErrToolUse},
		{"a body the tool has no place for", "{tool: x, auth: basic, args: [x], data: {a: 1}}", roost.ErrToolUse},
		{"a json check of a text tool", "{tool: x, auth: basic, args: [x], expect: {at: {/a: 1}}}", roost.ErrToolUse},
		{"a captured json of a text tool", "{tool: x, auth: basic, args: [x], expect: {captured: {json: /redfish/v1}}}",
			roost.ErrToolUse},
		{"a saved pointer of a text tool", "{tool: x, auth: basic, args: [x], save: [{name: s, at: /a}]}", roost.ErrToolUse},
		{"a saved answer of a text tool", "{tool: x, auth: basic, args: [x], save: [{name: s, answer: true}]}", roost.ErrToolUse},
		{"a status of a text tool", "{tool: x, auth: basic, args: [x], expect: {status: 200}}", roost.ErrToolUse},
		{"a status of a json tool", "{tool: j, auth: basic, args: [x], expect: {status: 200}}", roost.ErrToolUse},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			if err := tlUsing(t, c.step); !errors.Is(err, c.want) {
				t.Errorf("Check = %v, want %v", err, c.want)
			}
		})
	}
	t.Run("a tool the roost has no tools directory for is refused", func(t *testing.T) {
		dir := made(t, map[string]string{"scenarios/s.yaml": scSteps("  - client: {tool: j, auth: basic, args: [x]}\n")})
		if err := checks(dir); !errors.Is(err, roost.ErrNoTool) {
			t.Errorf("Check = %v, want %v", err, roost.ErrNoTool)
		}
	})
	t.Run("a tool that is removed is no longer one", func(t *testing.T) {
		if err := tlUsing(t, "{tool: j, auth: basic, args: [x]}", "j"); !errors.Is(err, roost.ErrNoTool) {
			t.Errorf("Check = %v, want %v", err, roost.ErrNoTool)
		}
	})
	t.Run("the error names the scenario and quotes nothing", func(t *testing.T) {
		err := tlUsing(t, "{tool: HUNTER2, auth: basic, args: [x]}")
		if want := "roost: scenarios/s.yaml names a tool the roost does not have"; err == nil || err.Error() != want {
			t.Errorf("Check = %v, want %q", err, want)
		}
	})
}
