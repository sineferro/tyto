// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/scenario"
)

// FuzzCheck judges each of the checks of an expect over any body: it never panics, never fails with a word outside
// the fixed ones, names a check that exists, and judges the same body the same way twice.
func FuzzCheck(f *testing.F) {
	expects := []string{
		"{outcome: ok}",
		"{status: 200, excludes: [PLANTED]}",
		"client {exit: nonzero, status: 401, at: {/a: 1}}",
		"client {exit: \"0\", captured: {json: /redfish/v1/own}}",
		"{at: {/Id: \"1\", /N: {not: 3}, /A: {oneOf: [1, \"x\", {source: row}]}, /B: {has: {k: v}}, /D: {oneOf: {source: row}}}}",
		"{at: {\"\": {same: s}, /Boot/BootOrder/0: {has: x}, /~0x/~1y: x}}",
		"{captured: {json: /redfish/v1/own, except: [/a/b]}}",
		"{captured: {bytes: true}}",
		"client {contains: [PLANTED, \"Id\"]}",
	}
	bodies := []string{`{"Id":"1","N":3,"A":"x","B":[{"k":"v"}]}`, `{}`, `[]`, `null`, ``, `{"a":{"b":1}}`, `{"Id":"1","Id":"2"}`,
		"{\"Boot\":{\"BootOrder\":[\"x\"]},\"~x\":{\"/y\":\"x\"}}", `{"Id":` + string(make([]byte, 40)) + `}`}
	for i := range expects {
		for _, b := range bodies {
			f.Add(uint8(i), 200, 0, b)
		}
	}
	f.Add(uint8(8), 200, 0, `{"Id":"PLANTED"}`)
	f.Add(uint8(2), 401, 1, `{"a":1}`)
	words := []string{"outcome", "status", "exit", "equals", "not", "oneOf", "has", "same", "captured", "contains", "excludes"}
	var parsed []*roost.Expect
	for _, e := range expects {
		step := "  - session:\n      login: admin\n      requests:\n" +
			"        - {method: GET, path: /redfish/v1/x, save: [{name: s, at: /Id}]}\n" +
			"        - {method: GET, path: /redfish/v1/own, expect: " + e + "}\n"
		if rest, ok := strings.CutPrefix(e, "client "); ok {
			step = "  - client: {name: redfishtool, auth: basic, args: [x], expect: " + rest + "}\n"
		}
		s, err := roost.ReadScenario([]byte("apiVersion: tyto/v1\nkind: Scenario\nsteps:\n" + step))
		if err != nil {
			f.Fatalf("the seed expect does not load: %v", err)
		}
		if s.Steps[0].Session != nil {
			parsed = append(parsed, s.Steps[0].Session.Requests[1].Expect)
		} else {
			parsed = append(parsed, s.Steps[0].Client.Expect)
		}
	}
	node := newSCNode()
	node.captured["/redfish/v1/own"] = []byte(`{"Id":"1","N":3,"a":{"b":2},"@odata.etag":"e"}`)
	node.status = `{"runValidity":{"source":[{"name":"row","value":["x","y"],"from":"z"}]}}`
	f.Fuzz(func(t *testing.T, which uint8, status, exit int, body string) {
		w := int(which) % len(parsed)
		e := parsed[w]
		why, idx := scenario.Judge(e, status, exit, exit != 0, []byte(body), node)
		if why2, idx2 := scenario.Judge(e, status, exit, exit != 0, []byte(body), node); why2 != why || idx2 != idx {
			t.Fatalf("judged twice, as %q %d and %q %d", why, idx, why2, idx2)
		}
		switch w { // what a judge that always answered "met" would get wrong
		case 0:
			if (why == "") != (status/100 == 2) {
				t.Fatalf("outcome read judged %q for status %d", why, status)
			}
		case 1:
			if (why == "") != (status == 200 && !strings.Contains(body, "PLANTED")) {
				t.Fatalf("status and excludes judged %q for status %d and body %q", why, status, body)
			}
		case 8:
			if (why == "") != (strings.Contains(body, "PLANTED") && strings.Contains(body, "Id")) {
				t.Fatalf("contains judged %q for body %q", why, body)
			}
		}
		if why == "" {
			return
		}
		if !slices.Contains(words, why) || idx < 0 || idx > 8 {
			t.Fatalf("failed with %q at %d", why, idx)
		}
	})
}
