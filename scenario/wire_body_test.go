// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/scenariofile"
)

// A body a request sends, a client is given as data and a test compares an answer with is the bytes scenariofile.EncodeBody
// gives for the value written and the values of the scenario: there is one encoder.
func TestOneBodyEncoder(t *testing.T) {
	const doc = `{A: "{n}", B: "{l}", C: "x{s}y", D: "{t}", E: "{system}", F: [null, "{root}", 1.50]}`
	const head = "roles: [system]\nwith: {n: 5, l: [a, b], s: \"<&>\", t: true}\n"
	s := scn(t, head, "  - client: {name: c, auth: basic, args: [x], data: "+doc+"}\n")
	value := s.Steps[0].Client.Data.V
	want, settled, err := scenariofile.EncodeBody(value, s.Values(s.With, map[string]string{"system": "/redfish/v1/Systems/1"}))
	if !settled || err != nil || !strings.Contains(string(want), `"B":["a","b"]`) || !strings.Contains(string(want), `"A":5`) {
		t.Fatalf("EncodeBody = %q, %v, %v", want, settled, err)
	}
	t.Run("a request's body", func(t *testing.T) {
		b := newSCBMC(t)
		step := ses("{method: POST, path: /redfish/v1/Created, body: " + doc + ", expect: {status: 201}}")
		scPassed(t, scRun(t, head, step, b.target()))
		var posted []string
		for _, h := range b.sent() {
			if h.path == "/redfish/v1/Created" {
				posted = append(posted, h.body)
			}
		}
		if len(posted) != 1 || posted[0] != string(want) {
			t.Errorf("the request sent %q, want %q", posted, want)
		}
	})
	t.Run("a client's data", func(t *testing.T) {
		c, tg := oneClient(t)
		scPassed(t, scRun(t, head, cStep("auth: basic, args: [x], data: "+doc), tg))
		if got := c.calls[len(c.calls)-1].Data; got != string(want) {
			t.Errorf("the client was given the data %q, want %q", got, want)
		}
	})
	t.Run("a test's operand: an answer of the same JSON equals it, and one of other JSON does not", func(t *testing.T) {
		b := newSCBMC(t)
		b.res["/redfish/v1/Body"] = `{"X":` + string(want) + `}`
		step := ses(get("/redfish/v1/Body", "expect: {at: {/X: {equal: "+doc+"}}}"))
		scPassed(t, scRun(t, head, step, b.target()))
		b.res["/redfish/v1/Body"] = `{"X":` + strings.Replace(string(want), `"A":5`, `"A":"5"`, 1) + `}`
		scFailed(t, scRun(t, head, step, b.target()), 0, 0, 0, "equals")
	})
	t.Run("a client's data or a test's operand past its bound as encoded fails as one, and is not handed on", func(t *testing.T) {
		past := "{l: [" + strings.Repeat("\"{a}\", ", 70) + "]}"
		under := "{l: [" + strings.Repeat("\"{a}\", ", 60) + "]}"
		kib := "with: {a: " + strings.Repeat("a", 1<<10) + "}\n"
		c, tg := oneClient(t)
		scPassed(t, scRun(t, kib, cStep("auth: basic, args: [x], data: "+under), tg))
		scFailed(t, scRun(t, kib, cStep("auth: basic, args: [x], data: "+past), tg), 0, -1, -1, "bound exceeded")
		if len(c.calls) != 1 {
			t.Errorf("the client ran %d times, want once: the body past its bound was handed on", len(c.calls))
		}
		b := newSCBMC(t)
		b.res["/redfish/v1/Body"] = `{"X":{"l":[]}}`
		unlike := func(v string) string { return ses(get("/redfish/v1/Body", "expect: {at: {/X: {not: "+v+"}}}")) }
		scPassed(t, scRun(t, kib, unlike(under), b.target()))
		scFailed(t, scRun(t, kib, unlike(past), b.target()), 0, 0, 0, "bound exceeded")
	})
}

// A request whose body is written as null sends a JSON null; one with no body sends none.
func TestNullBodySent(t *testing.T) {
	b := newSCBMC(t)
	step := ses("{method: POST, path: /redfish/v1/Created, body: null, expect: {status: 201}}",
		"{method: POST, path: /redfish/v1/Created, expect: {status: 201}}")
	scPassed(t, scRun(t, "", step, b.target()))
	var posted []string
	for _, h := range b.sent() {
		if h.path == "/redfish/v1/Created" {
			posted = append(posted, h.body)
		}
	}
	if !slices.Equal(posted, []string{"null", ""}) {
		t.Errorf("the requests sent %q, want null and nothing", posted)
	}
}
