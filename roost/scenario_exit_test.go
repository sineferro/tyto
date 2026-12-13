// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/roost"
)

const exitBad = bad + "an outcome, status or exit that is not one of its answer's"

func init() {
	for _, e := range []string{"256", "-1", "010", "00", "1.5", "0x10", "+1", "1e1", "\" 1\"", "\"1 \"", "Nonzero",
		"zero", "99999999999999999999", "-0", "\"0 \"", "'1\\n'", "true"} {
		scRefusals = append(scRefusals, scRow{"an exit of " + e, scTool("t", "{auth: basic, args: [x], expect: {exit: "+e+"}}"),
			exitBad})
	}
	for _, e := range []string{"[1]", "{a: 1}"} {
		scRefusals = append(scRefusals, scRow{"an exit of " + e, scTool("t", "{auth: basic, args: [x], expect: {exit: "+e+"}}"),
			"has a value of the wrong type"})
	}
	scRefusals = append(scRefusals, []scRow{
		{"an exit of a Redfish answer, as a number", scExpect("{exit: 3}"), exitBad},
		{"an exit of an operator status, as a number", scWait("{operatorStatus: true, polls: 1, expect: {exit: 3}}"), exitBad},
	}...)
	scAccepted = append(scAccepted, []scRow{
		{"each exit that is a number, at its edges", scTool("t", "{auth: basic, args: [x], expect: {exit: 255}}") +
			strings.TrimPrefix(scTool("t", "{auth: basic, args: [x], expect: {exit: 1}}"), scHead+"steps:\n") +
			strings.TrimPrefix(scTool("t", "{auth: basic, args: [x], expect: {exit: \"17\"}}"), scHead+"steps:\n") +
			strings.TrimPrefix(scTool("t", "{auth: basic, args: [x], expect: {exit: 0}}"), scHead+"steps:\n") +
			strings.TrimPrefix(scTool("t", "{auth: basic, args: [x], expect: {exit: nonzero}}"), scHead+"steps:\n"), ""},
		{"an exit that is a number, of a client of a name", scClient("{auth: basic, args: [root], expect: {exit: 3}}"), ""},
	}...)
}

func TestExpectExitRead(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{{"0", "0"}, {"17", "17"}, {"\"255\"", "255"}, {"nonzero", "nonzero"}} {
		s, err := roost.ReadScenario([]byte(scTool("t", "{auth: basic, args: [x], expect: {exit: "+c.yaml+"}}")))
		if err != nil || s.Steps[0].Client.Expect.Exit != c.want {
			t.Errorf("exit: %s read as %v, %v, want %s", c.yaml, s, err, c.want)
		}
	}
}

// canonicalExit is the rule the reading of an exit is held to, written apart from its code: nonzero, or a decimal number
// from 0 to 255 written as decimal writes it.
func canonicalExit(e string) bool {
	n, err := strconv.Atoi(e)
	return e == "nonzero" || err == nil && n >= 0 && n <= 255 && strconv.Itoa(n) == e
}

// FuzzExit holds the reading of an exit to canonicalExit, written as a quoted string and as a bare scalar: what it
// accepts is canonical, and what is canonical it accepts.
func FuzzExit(f *testing.F) {
	for _, e := range []string{"0", "nonzero", "255", "256", "010", "-1", "1 ", "+1", "0x1", "", "17", "1e1", "true", "~"} {
		f.Add(e)
	}
	f.Fuzz(func(t *testing.T, e string) {
		if !utf8.ValidString(e) {
			return
		}
		q, _ := json.Marshal(e)
		quoted, err := roost.ReadScenario([]byte(scTool("t", "{auth: basic, args: [x], expect: {exit: "+string(q)+"}}")))
		if canonicalExit(e) && err != nil {
			t.Fatalf("the canonical exit %q was refused: %v", e, err)
		}
		if err == nil && (!canonicalExit(e) || quoted.Steps[0].Client.Expect.Exit != e) {
			t.Fatalf("the quoted exit %q was accepted, read as %q", e, quoted.Steps[0].Client.Expect.Exit)
		}
		bare, err := roost.ReadScenario([]byte(scTool("t", "{auth: basic, args: [x], expect: {exit: "+e+"}}")))
		if canonicalExit(e) && err != nil {
			t.Fatalf("the bare canonical exit %q was refused: %v", e, err)
		}
		if got := ""; err == nil {
			if got = bare.Steps[0].Client.Expect.Exit; got != "" && !canonicalExit(got) {
				t.Fatalf("the bare exit %q was accepted, read as %q", e, got)
			}
		}
	})
}
