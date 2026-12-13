// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
)

const (
	unusedBad  = bad + "a check that no expect names"
	unknownBad = bad + "an expect that names a check the scenario does not define"
	nestedBad  = bad + "a check that names another check"
	shapeBad   = bad + "checks of none, or more than allowed, or one not named as a name"
	bytesBad   = bad + "checks over 16 KiB"
	kindsBad   = bad + "a step of no kind, or of more than one"
)

// scChecked is a scenario of the checks given, in braces, and one session whose requests are the lines given.
func scChecked(checks, reqs string) string {
	return scHead + "checks: " + checks + "\n" + strings.TrimPrefix(scReqs(reqs), scHead)
}

// scOne is a session that holds one request, written as a step of the shorthand.
func scOne(step string) string { return scSteps("  - " + step + "\n") }

// checksOf is a scenario of n checks, each used once.
func checksOf(n int) string {
	var checks, reqs strings.Builder
	for i := range n {
		fmt.Fprintf(&checks, "c%d: {outcome: ok}, ", i)
		fmt.Fprintf(&reqs, "        - {method: GET, path: /redfish/v1, expect: c%d}\n", i)
	}
	return scChecked("{"+strings.TrimSuffix(checks.String(), ", ")+"}", reqs.String())
}

func init() {
	up := "{up: {outcome: ok}}"
	get := func(e string) string { return "        - {method: GET, path: /redfish/v1, expect: " + e + "}\n" }
	long := strings.Repeat("x", 256)
	edge := func(last int) string {
		return "{big: {excludes: [" + strings.Repeat("\""+long+"\", ", 63) + "\"" + strings.Repeat("x", last) + "\"]}}"
	}
	scRefusals = append(scRefusals, []scRow{
		{"a check that nothing uses", scChecked(up, get("{outcome: ok}")), unusedBad},
		{"a check that no step has", scHead + "checks: " + up + "\nsteps:\n  - bundle: {bundle: b}\n", unusedBad},
		{"a name that no check has", scChecked(up, get("down")), unknownBad},
		{"a name of another case", scChecked(up, get("Up")+get("up")), unknownBad},
		{"a name in a client's expect that no check has",
			scChecked(up, get("up")) + "  - client: {name: redfishtool, auth: basic, args: [x], expect: down}\n", unknownBad},
		{"a name in a wait's expect that no check has", scChecked(up, get("up")) +
			"  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: down}\n", unknownBad},
		{"a name in a require's expect that no check has", scChecked(up, get("up")) +
			"require:\n  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: down}\n", unknownBad},
		{"a name with no checks at all, which the refusal does not quote",
			scReq("{method: GET, path: /redfish/v1, expect: HUNTER2}"), unknownBad},
		{"a name written out as a use", scChecked(up, get("{use: up}")), "has an unknown field"},
		{"a use of no name", scChecked(up, get("up")+get("{use: \"\", outcome: ok}")), "has an unknown field"},
		{"a check that is the name of a check", scChecked("{up: {outcome: ok}, b: up}", get("up")+get("b")), nestedBad},
		{"a name in a wait's request, its only use", scHead + "checks: {up: {outcome: ok}}\nsteps:\n" +
			"  - wait: {request: {method: GET, path: /redfish/v1, expect: up}, polls: 1, expect: {outcome: ok}}\n",
			bad + "a wait's request that is not a plain read"},
		{"a check of a member the expect lacks", scChecked("{up: {outcome: ok, nope: 1}}", get("up")),
			"has an unknown field"},
		{"checks of a byte over 16 KiB", scChecked(edge(246), get("big")), bytesBad},
		{"an expect of a number", scReq("{method: GET, path: /redfish/v1, expect: 5}"), "has a value of the wrong type"},
		{"an expect of a bool", scReq("{method: GET, path: /redfish/v1, expect: true}"), "has a value of the wrong type"},
		{"checks of none", scChecked("{}", get("{outcome: ok}")), shapeBad},
		{"checks of one over the most", checksOf(65), shapeBad},
		{"a check named by a space", scChecked("{\"a b\": {outcome: ok}}", get("{outcome: ok}")), shapeBad},
		{"a check named by a brace", scChecked("{\"{x}\": {outcome: ok}}", get("{outcome: ok}")), shapeBad},
		{"a check named by nothing", scChecked("{\"\": {outcome: ok}}", get("{outcome: ok}")), shapeBad},
		{"a check named over 64 bytes", scChecked("{a"+strings.Repeat("b", 64)+": {outcome: ok}}", get("{outcome: ok}")),
			shapeBad},
		{"a check of no checks", scChecked("{up: {}}", get("up")), bad + "an expect of no checks, or more than allowed"},
		{"a check a request cannot be given", scChecked("{up: {exit: 3}}", get("up")), exitBad},
		{"a check of a pointer that is no pointer", scChecked("{up: {at: {x: 1}}}", get("up")),
			bad + "a pointer that is no pointer"},
		{"a check of a placeholder outside the set", scChecked("{up: {excludes: [\"{nope}\"]}}", get("up")),
			bad + "a placeholder outside the closed set"},
		{"a check of a same that nothing saved", scChecked("{up: {at: {/Id: {same: id}}}}", get("up")),
			bad + "a same of a name saved by no earlier step"},
		{"a check of an item outside an each", scChecked("{up: {excludes: [\"{item}\"]}}", get("up")),
			bad + "a placeholder outside the closed set"},
		{"a request shorthand beside a session", scSteps("  - {request: {login: admin, method: GET, path: /redfish/v1}, " +
			"session: {login: admin, requests: [" + scRead + "]}}\n"), kindsBad},
		{"a request shorthand beside a client, which alone uses a check", scHead + "checks: {done: {exit: 0}}\nsteps:\n" +
			"  - {request: {login: admin, method: GET, path: /redfish/v1}, " +
			"client: {name: redfishtool, auth: basic, args: [x], expect: done}}\n", kindsBad},
		{"a request shorthand beside a wait", scSteps("  - {request: {login: admin, method: GET, path: /redfish/v1}, " +
			"wait: {operatorStatus: true, polls: 1, expect: {at: {/x: 1}}}}\n"), kindsBad},
		{"a request shorthand of no login", scOne("request: {method: GET, path: /redfish/v1}"), bad + "a session of no login"},
		{"a request shorthand of a user and no password", scOne("request: {login: {user: u}, method: GET, path: /redfish/v1}"),
			"has a value of the wrong type"},
		{"a request shorthand of a method tyto does not use", scOne("request: {login: admin, method: HEAD, path: /redfish/v1}"),
			bad + "a method tyto does not use"},
		{"a request shorthand of a path outside /redfish", scOne("request: {login: admin, method: GET, path: /x}"), pathBad},
		{"a request shorthand of a body on a read",
			scOne("request: {login: admin, method: GET, path: /redfish/v1, body: {a: 1}}"),
			bad + "a body on a request that takes none"},
		{"a request shorthand of an each over nothing saved",
			scOne("request: {login: admin, method: GET, path: /redfish/v1, each: {in: x}}"),
			bad + "an each over a list not saved earlier, or by a pointer that is no pointer"},
		{"a request shorthand of a member no request has",
			scOne("request: {login: admin, method: GET, path: /redfish/v1, requests: []}"), "has an unknown field"},
		{"a request shorthand of a list of requests",
			scOne("request: {login: admin, requests: [" + scRead + "]}"), "has an unknown field"},
		{"a request shorthand that is no mapping", scOne("request: /redfish/v1"), "has a value of the wrong type"},
		{"a request shorthand of an expect that fails as the long form does",
			scOne("request: {login: admin, method: GET, path: /redfish/v1, expect: {}}"),
			bad + "an expect of no checks, or more than allowed"},
		{"a request shorthand in a require, which is a wait",
			scHead + "require:\n  - request: {login: admin, method: GET, path: /redfish/v1}\nsteps:\n  - bundle: {bundle: b}\n",
			requireBad},
		{"a request shorthand that writes in a require",
			scHead + "require:\n  - request: {login: admin, method: POST, path: /redfish/v1}\nsteps:\n  - bundle: {bundle: b}\n",
			bad + "a check before the steps that is not a read"},
		{"a request shorthand named by a name that is none", scOne("{name: \"-x\", request: {login: admin, method: GET, " +
			"path: /redfish/v1}}"), bad + "a step name that is not a name"},
	}...)
	scAccepted = append(scAccepted, []scRow{
		{"a check used by name", scChecked(up, get("up")), ""},
		{"a check used twice, in each place an expect goes", scChecked("{up: {at: {/Id: x}}}", get("up")+get("up")) +
			"  - client: {name: redfishtool, auth: basic, args: [x], expect: up}\n" +
			"  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: up}\n", ""},
		{"a check of a client's own words, used by a client", scHead + "checks: {done: {exit: 0, contains: [x]}}\nsteps:\n" +
			"  - client: {name: redfishtool, auth: basic, args: [x], expect: done}\n", ""},
		{"a check of an operator status's own words", scHead + "checks: {st: {at: {/x: 1}}}\nsteps:\n" +
			"  - wait: {operatorStatus: true, polls: 1, expect: st}\n", ""},
		{"a check of a same that an earlier request saved", scHead + "checks: {same: {at: {/Id: {same: id}}}}\nsteps:\n" +
			"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, save: [{name: id, at: /Id}]}, " +
			"{method: GET, path: /redfish/v1, expect: same}]}\n", ""},
		{"a check of an item, used in an each", scHead + "checks: {item: {at: {/Id: \"{item}\"}}}\nsteps:\n" +
			"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, save: [{name: ids, at: /Ids}]}, " +
			"{method: GET, path: /redfish/v1, each: {in: ids}, expect: item}]}\n", ""},
		{"a check used in a require", scHead + "checks: {up: {outcome: ok}}\nrequire:\n" +
			"  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: up}\nsteps:\n  - bundle: {bundle: b}\n", ""},
		{"a check named by its edges", scChecked("{A: {outcome: ok}, \"9\": {outcome: ok}, a.b_c-d: {outcome: ok}, "+
			"a"+strings.Repeat("b", 63)+": {outcome: ok}}",
			get("A")+get("\"9\"")+get("a.b_c-d")+get("a"+strings.Repeat("b", 63))), ""},
		{"checks of the most", checksOf(64), ""},
		{"checks of exactly 16 KiB", scChecked(edge(245), get("big")), ""},
		{"an expect of a null", scReq("{method: GET, path: /redfish/v1, expect: ~}"), ""},
		{"a request shorthand", scOne("request: {login: admin, method: GET, path: /redfish/v1}"), ""},
		{"a request shorthand of a user", scOne("request: {login: {user: u, password: p}, method: PATCH, path: /redfish/v1, " +
			"body: {a: 1}, match: true, expect: {outcome: ok}}"), ""},
		{"a request shorthand that saves and one that repeats it", scOne("request: {login: admin, method: GET, "+
			"path: /redfish/v1, save: [{name: ids, at: /Ids}]}") + scOne("request: {login: admin, method: GET, " +
			"path: /redfish/v1, each: {in: ids}}")[len(scHead+"steps:\n"):], ""},
	}...)
}

func readOK(t *testing.T, body string) *roost.Scenario {
	t.Helper()
	s, err := roost.ReadScenario([]byte(body))
	if err != nil {
		t.Fatalf("ReadScenario = %v", err)
	}
	return s
}

func TestScenarioChecks(t *testing.T) {
	t.Run("T-MODEL-390", func(t *testing.T) {
		for _, c := range []struct{ name, short, long string }{
			{"a request's expect",
				scChecked("{up: {outcome: ok, at: {/Id: x}}}", "        - {method: GET, path: /redfish/v1, expect: up}\n"),
				scReq("{method: GET, path: /redfish/v1, expect: {outcome: ok, at: {/Id: x}}}")},
			{"a client's expect", scHead + "checks: {done: {exit: 0, contains: [x]}}\nsteps:\n" +
				"  - client: {name: redfishtool, auth: basic, args: [x], expect: done}\n",
				scNamed("redfishtool", "{auth: basic, args: [x], expect: {exit: 0, contains: [x]}}")},
			{"a wait's expect", scHead + "checks: {up: {outcome: ok}}\nsteps:\n" +
				"  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: up}\n",
				scWait("{request: {method: GET, path: /redfish/v1}, polls: 1, expect: {outcome: ok}}")},
			{"a status's expect", scHead + "checks: {st: {at: {/x: 1}}}\nsteps:\n" +
				"  - wait: {operatorStatus: true, polls: 1, expect: st}\n",
				scWait("{operatorStatus: true, polls: 1, expect: {at: {/x: 1}}}")},
			{"a require's expect", scHead + "checks: {up: {outcome: ok}}\nrequire:\n" +
				"  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: up}\nsteps:\n  - bundle: {bundle: b}\n",
				scHead + "require:\n  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, expect: {outcome: ok}}\n" +
					"steps:\n  - bundle: {bundle: b}\n"},
			{"a name used by two expects", scChecked("{up: {outcome: ok}}",
				"        - {method: GET, path: /redfish/v1, expect: up}\n"+
					"        - {method: GET, path: /redfish/v1, expect: up}\n"),
				scReqs("        - {method: GET, path: /redfish/v1, expect: {outcome: ok}}\n" +
					"        - {method: GET, path: /redfish/v1, expect: {outcome: ok}}\n")},
			{"a name in a body that is no expect", scHead + "checks: {up: {outcome: ok}}\nsteps:\n" +
				"  - session: {login: admin, requests: [{method: POST, path: /redfish/v1, body: {expect: up}, expect: up}]}\n",
				scReq("{method: POST, path: /redfish/v1, body: {expect: up}, expect: {outcome: ok}}")},
		} {
			t.Run(c.name, func(t *testing.T) {
				short, long := readOK(t, c.short), readOK(t, c.long)
				if !reflect.DeepEqual(short, long) {
					t.Errorf("the named form reads as %+v, the long form as %+v", short, long)
				}
			})
		}
		t.Run("a check is read apart from the use of another", func(t *testing.T) {
			s := readOK(t, scChecked("{a: {outcome: ok}, b: {status: 200}}",
				"        - {method: GET, path: /redfish/v1, expect: a}\n        - {method: GET, path: /redfish/v1, expect: b}\n"))
			r := s.Steps[0].Session.Requests
			if r[0].Expect.Outcome != "ok" || r[0].Expect.Status != nil || r[1].Expect.Outcome != "" ||
				*r[1].Expect.Status != 200 {
				t.Errorf("the expects read as %+v and %+v", r[0].Expect, r[1].Expect)
			}
		})
	})
}

func TestScenarioOneRequest(t *testing.T) {
	t.Run("T-MODEL-391", func(t *testing.T) {
		for _, c := range []struct{ name, short, long string }{
			{"an admin's read", scOne("request: {login: admin, method: GET, path: /redfish/v1}"),
				scReq(scRead)},
			{"a user's patch", scOne("request: {login: {user: u, password: p}, method: PATCH, path: /redfish/v1, body: {a: 1}, " +
				"match: true, expect: {outcome: ok}, save: [{name: t, header: ETag}]}"),
				scSteps("  - session: {login: {user: u, password: p}, requests: [{method: PATCH, path: /redfish/v1, " +
					"body: {a: 1}, " +
					"match: true, expect: {outcome: ok}, save: [{name: t, header: ETag}]}]}\n")},
			{"a named step", scOne("{name: read the root, request: {login: admin, method: GET, path: /redfish/v1}}"),
				scSteps("  - {name: read the root, session: {login: admin, requests: [" + scRead + "]}}\n")},
			{"a step among others", scSteps("  - bundle: {bundle: b}\n" +
				"  - request: {login: admin, method: GET, path: /redfish/v1}\n" +
				"  - operator: {act: machine-button, body: {computer: h}}\n"),
				scSteps("  - bundle: {bundle: b}\n  - session: {login: admin, requests: [" + scRead + "]}\n" +
					"  - operator: {act: machine-button, body: {computer: h}}\n")},
			{"a request of a name", scHead + "checks: {up: {outcome: ok}}\nsteps:\n" +
				"  - request: {login: admin, method: GET, path: /redfish/v1, expect: up}\n",
				scReq("{method: GET, path: /redfish/v1, expect: {outcome: ok}}")},
			{"a request that repeats", scHead + "steps:\n" +
				"  - request: {login: admin, method: GET, path: /redfish/v1, save: [{name: l, at: /L}]}\n" +
				"  - request: {login: admin, method: GET, path: /redfish/v1, each: {in: l, pick: /Id}}\n",
				scHead + "steps:\n" +
					"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, save: [{name: l, at: /L}]}]}\n" +
					"  - session: {login: admin, requests: [{method: GET, path: /redfish/v1, each: {in: l, pick: /Id}}]}\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				short, long := readOK(t, c.short), readOK(t, c.long)
				if !reflect.DeepEqual(short, long) {
					t.Errorf("the shorthand reads as %+v, the long form as %+v", short, long)
				}
			})
		}
		t.Run("a step keeps its name and its place", func(t *testing.T) {
			s := readOK(t, scSteps("  - bundle: {bundle: b}\n"+
				"  - {name: look, request: {login: admin, method: GET, path: /redfish/v1}}\n"))
			if st := s.Steps[1]; st.Name != "look" || st.Session == nil || len(st.Session.Requests) != 1 {
				t.Errorf("the second step read as %+v", st)
			}
		})
	})
}

// TestScenarioShortForm reads the test roost's pair of scenarios, one written with the checks and the shorthand and one
// written out, which the scenario run runs on every machine: they read as one.
func TestScenarioShortForm(t *testing.T) {
	t.Run("the pair of the test roost", func(t *testing.T) {
		const dir = "../testing/roost/scenarios/"
		short, err := os.ReadFile(dir + "checks-short.yaml")
		if err != nil {
			t.Fatal(err)
		}
		long, err := os.ReadFile(dir + "checks-long.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(short), "checks:") || !strings.Contains(string(short), "request: {login") ||
			strings.Contains(string(long), "checks:") || strings.Contains(string(long), "request: {login") {
			t.Fatal("the pair is not one with both forms and one with neither")
		}
		if a, b := readOK(t, string(short)), readOK(t, string(long)); !reflect.DeepEqual(a, b) {
			t.Errorf("the short form reads as %+v, the long form as %+v", a, b)
		}
	})
}
