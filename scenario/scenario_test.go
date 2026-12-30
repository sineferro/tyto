// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/tyto/scenario"
)

const sysPath = "/redfish/v1/Systems/1"

func TestScenarioChecks(t *testing.T) {
	// Each row is one request judged by its expect: met, and with the one thing changed, not met.
	rows := []struct {
		name, path, ok, no, why string
	}{
		{"outcome read", sysPath, "outcome: ok", "outcome: refused", "outcome"},
		{"outcome notFound", "/redfish/v1/Nothing", "outcome: not-found", "outcome: ok", "outcome"},
		{"status", sysPath, "status: 200", "status: 201", "status"},
		{"equal", sysPath, "at: {/Id: \"1\"}", "at: {/Id: \"2\"}", "equals"},
		{"equal on a nested pointer", sysPath, "at: {/Status/State: Enabled}", "at: {/Status/State: Absent}", "equals"},
		{"equal on an array element", sysPath, "at: {/Boot/BootOrder/1: Hdd}", "at: {/Boot/BootOrder/1: Pxe}", "equals"},
		{"equal on an object", sysPath, "at: {/Status: {equal: {State: Enabled}}}", "at: {/Status: {equal: {State: On}}}",
			"equals"},
		{"equal of a number as written", sysPath, "at: {/N: 3}", "at: {/N: 3.0}", "equals"},
		{"not", sysPath, "at: {/Id: {not: \"2\"}}", "at: {/Id: {not: \"1\"}}", "not"},
		{"oneOf", sysPath, "at: {/Id: {oneOf: [\"2\", \"1\"]}}", "at: {/Id: {oneOf: [\"2\", \"3\"]}}", "oneOf"},
		{"has", sysPath, "at: {/Boot/BootOrder: {has: Hdd}}", "at: {/Boot/BootOrder: {has: Usb}}", "has"},
		{"has of what is no list", sysPath, "at: {/Boot/BootOrder: {has: Pxe}}", "at: {/Id: {has: \"1\"}}", "has"},
		{"excludes", "/redfish/v1/Secret", "excludes: [nowhere]", "excludes: [hunter]", "excludes"},
		{"the whole body at an empty pointer", "/redfish/v1/Systems/2", "at: {\"\": {equal: {Id: \"2\"}}}",
			"at: {\"\": {equal: {Id: \"1\"}}}", "equals"},
		{"a pointer the body lacks meets no test, not even not", sysPath, "at: {/Id: \"1\"}", "at: {/Absent: {not: x}}", "not"},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			b := newSCBMC(t)
			run := func(e string) scenario.Report {
				return scGo(t, scn(t, "", ses(get(c.path, "expect: {"+e+"}"))), b.target())
			}
			scPassed(t, run(c.ok))
			scFailed(t, run(c.no), 0, 0, 0, c.why)
		})
	}
}

func TestScenarioCheckOrder(t *testing.T) {
	b := newSCBMC(t)
	e := "expect: {outcome: ok, at: {/Id: \"1\", /N: 4}, excludes: [hunter]}"
	scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, e))), b.target()), 0, 0, 2, "equals")
	e = "expect: {outcome: ok, at: {/Id: \"1\", /N: 3}, excludes: [On]}"
	scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, e))), b.target()), 0, 0, 3, "excludes")
}

func TestScenarioCaptured(t *testing.T) {
	cap := `{"Id":"1","PowerState":"On","Status":{"State":"Enabled"},"Boot":{"BootOrder":["Pxe","Hdd"]},"N":3,` +
		`"Plant":"PLANTED-ANSWER","@odata.etag":"other"}`
	tg := func(b *scBMC, n *scNode) scenario.Target { tg := b.target(); tg.Bench = n; return tg }
	req := func(k string) string { return get(sysPath, "expect: {captured: {"+k+"}}") }
	t.Run("json equal but for the entity tag", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured[sysPath] = []byte(cap)
		b.res[sysPath] = strings.Replace(cap, `"other"`, `"mine"`, 1)
		scPassed(t, scGo(t, scn(t, "", ses(req("json: true"))), tg(b, n)))
	})
	t.Run("json unequal in a value", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured[sysPath] = []byte(strings.Replace(cap, `"On"`, `"Off"`, 1))
		scFailed(t, scGo(t, scn(t, "", ses(req("json: true"))), tg(b, n)), 0, 0, 0, "captured")
	})
	t.Run("a pointer in except, or one the binding writes, is let differ; a child of it too", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured[sysPath] = []byte(strings.Replace(strings.Replace(cap, `"On"`, `"Off"`, 1), `"Hdd"`, `"Usb"`, 1))
		s := scn(t, "", ses(req("json: true, except: [/PowerState, /Boot]")))
		scPassed(t, scGo(t, s, tg(b, n)))
		n.captured[sysPath] = []byte(strings.Replace(cap, `"On"`, `"Off"`, 1))
		n.bound[sysPath] = []string{"/PowerState"}
		scPassed(t, scGo(t, scn(t, "", ses(req("json: true"))), tg(b, n)))
		n.bound[sysPath] = []string{"/Other"}
		scFailed(t, scGo(t, scn(t, "", ses(req("json: true"))), tg(b, n)), 0, 0, 0, "captured")
		scFailed(t, scGo(t, scn(t, "", ses(req("json: true, except: [/Power]"))), tg(b, n)), 0, 0, 0, "captured")
	})
	t.Run("more differences than are looked at, all of them in except", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		for places, passes := range map[int]bool{1 << 12: true, 1<<12 + 1: false} {
			list := func(v string) string { return `{"L":[` + strings.Repeat(v+",", places-1) + v + `]}` }
			b.res[sysPath], n.captured[sysPath] = list("1"), []byte(list("2"))
			rep := scGo(t, scn(t, "", ses(req("json: true, except: [/L]"))), tg(b, n))
			if (rep.Status == scenario.Passed) != passes {
				t.Errorf("%d differences: %s", places, rep)
			}
		}
	})
	t.Run("json at another path", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured["/redfish/v1/Systems/2"] = []byte(b.res[sysPath])
		scPassed(t, scGo(t, scn(t, "", ses(req("json: /redfish/v1/Systems/2"))), tg(b, n)))
		scFailed(t, scGo(t, scn(t, "", ses(req("json: /redfish/v1/Plain"))), tg(b, n)), 0, 0, 0, "captured")
	})
	t.Run("bytes equal but for white space around", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured[sysPath] = []byte("\n " + b.res[sysPath] + " \n")
		scPassed(t, scGo(t, scn(t, "", ses(req("bytes: true"))), tg(b, n)))
		n.captured[sysPath] = []byte(strings.Replace(b.res[sysPath], `"Id":"1","PowerState"`, `"PowerState","Id":"1"`, 1))
		scFailed(t, scGo(t, scn(t, "", ses(req("bytes: true"))), tg(b, n)), 0, 0, 0, "captured")
	})
	t.Run("a path the capture lacks, and no node at all", func(t *testing.T) {
		b := newSCBMC(t)
		scFailed(t, scGo(t, scn(t, "", ses(req("json: true"))), tg(b, newSCNode())), 0, 0, 0, "captured")
		scFailed(t, scGo(t, scn(t, "", ses(req("json: true"))), b.target()), 0, 0, 0, "captured")
	})
}

func TestScenarioSource(t *testing.T) {
	n := newSCNode()
	n.status = `{"runValidity":{"source":[{"name":"post codes","value":["a","b","c"],"from":"x"},` +
		`{"name":"single","value":"b","from":"x"},{"name":"single","value":"z","from":"y"},` +
		`{"name":"none","value":[],"from":"x"}]}}`
	b := newSCBMC(t)
	b.res[sysPath] = `{"Code":"b","Other":"z","List":["a","b","c"],"Text":"a, b, c","Empty":[]}`
	tg := b.target()
	tg.Bench = n
	run := func(e string) scenario.Report {
		return scGo(t, scn(t, "", ses(get(sysPath, "expect: {at: {"+e+"}}"))), tg)
	}
	scPassed(t, run(`/Code: {oneOf: {source: "post codes"}}`))
	scFailed(t, run(`/Other: {oneOf: {source: "post codes"}}`), 0, 0, 0, "oneOf")
	scFailed(t, run(`/Code: {oneOf: {source: single}}`), 0, 0, 0, "oneOf")
	scFailed(t, run(`/Code: {oneOf: {source: "no such row"}}`), 0, 0, 0, "oneOf")
	scFailed(t, run(`/Code: {oneOf: {source: none}}`), 0, 0, 0, "oneOf")
	scPassed(t, run(`/Empty: {source: none}`))
	scPassed(t, run(`/Code: {source: single}`))
	scPassed(t, run(`/Code: {oneOf: [{source: single}, x]}`))
	scPassed(t, run(`/List: {source: "post codes"}`))
	scFailed(t, run(`/Text: {source: "post codes"}`), 0, 0, 0, "equals")
	scFailed(t, run(`/Code: {oneOf: [{source: "post codes"}]}`), 0, 0, 0, "oneOf")
	scFailed(t, run(`/Code: {oneOf: [{source: single}, x]}, /Id: x`), 0, 0, 1, "equals")
	scFailed(t, run(`/Code: {source: "no such row"}`), 0, 0, 0, "equals")
	tg.Bench = nil
	scFailed(t, run(`/Code: {source: single}`), 0, 0, 0, "equals")
	tg.Bench = n
	n.status = `{"run-validity":{"source":[{"name":"single","value":"b","from":"x"}]}}`
	scFailed(t, run(`/Code: {source: single}`), 0, 0, 0, "equals")
}

func TestScenarioSaveAndSame(t *testing.T) {
	b := newSCBMC(t)
	save := "{name: slot, at: /Members/0/@odata.id}, {name: whole, at: /Members}"
	t.Run("a value saved is substituted into a later path, text and typed", func(t *testing.T) {
		s := scn(t, "", ses(get("/redfish/v1/Systems", "save: ["+save+"]"), get("\"{$slot}\"", "expect: {at: {/Id: \"1\"}}")))
		scPassed(t, scGo(t, s, b.target()))
	})
	t.Run("a header saved", func(t *testing.T) {
		s := scn(t, "", ses("{method: POST, path: /redfish/v1/Created, body: {}, save: [{name: made, header: Location}]}",
			get("\"{$made}\"", "expect: {at: {/Id: \"2\"}}")))
		scPassed(t, scGo(t, s, b.target()))
		s = scn(t, "", ses(get(sysPath, "save: [{name: tag, header: ETag}]"),
			get(sysPath, "expect: {at: {/Id: {same: tag}}}")))
		scFailed(t, scGo(t, s, b.target()), 0, 1, 0, "same")
	})
	t.Run("a pointer or header the answer lacks fails the save", func(t *testing.T) {
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, "save: [{name: x, at: /Absent}]"))), b.target()), 0, 0, -1, "save")
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, "save: [{name: x, header: Location}]"))), b.target()), 0, 0, -1, "save")
	})
	t.Run("same of a saved value", func(t *testing.T) {
		s := scn(t, "", ses(get(sysPath, "save: [{name: id, at: /Id}, {name: st, at: /Status}]"),
			get(sysPath, "expect: {at: {/Id: {same: id}, /Status: {same: st}}}")))
		scPassed(t, scGo(t, s, b.target()))
		s = scn(t, "", ses(get(sysPath, "save: [{name: id, at: /Id}]"),
			get("/redfish/v1/Systems/2", "expect: {at: {/Id: {same: id}}}")))
		scFailed(t, scGo(t, s, b.target()), 0, 1, 0, "same")
	})
	t.Run("same of an answer saved holds the status and the body", func(t *testing.T) {
		login := "  - session:\n      login: admin\n      requests:\n        - "
		refuse := "{method: POST, path: /redfish/v1/Refuse, body: {}, expect: {outcome: refused}, " +
			"save: [{name: no, answer: true}]}"
		s := scn(t, "", login+refuse+"\n"+
			"        - {method: POST, path: /redfish/v1/Refuse, body: {}, expect: {outcome: refused, at: {\"\": {same: no}}}}\n")
		scPassed(t, scGo(t, s, b.target()))
		s = scn(t, "", login+refuse+"\n"+
			"        - {method: POST, path: /redfish/v1/Nothing, body: {}, expect: {at: {\"\": {same: no}}}}\n")
		scFailed(t, scGo(t, s, b.target()), 0, 1, 0, "same")
	})
	t.Run("same of an answer saved fails on another status with the same body", func(t *testing.T) {
		b := newSCBMC(t)
		code := 200
		b.dyn["GET /redfish/v1/Moved"] = func() (int, string) { return code, `{"Id":"1"}` }
		b.dyn["POST /redfish/v1/Turn"] = func() (int, string) { code = 203; return 204, "" }
		saved := get("/redfish/v1/Moved", "save: [{name: was, answer: true}]")
		same := get("/redfish/v1/Moved", "expect: {at: {\"\": {same: was}}}")
		scPassed(t, scGo(t, scn(t, "", ses(saved, same)), b.target()))
		scFailed(t, scGo(t, scn(t, "", ses(saved, "{method: POST, path: /redfish/v1/Turn, body: {}}", same)), b.target()),
			0, 2, 0, "same")
	})
	t.Run("a saved value does not cross to a step that did not save it, and survives to the next step", func(t *testing.T) {
		s := scn(t, "", ses(get(sysPath, "save: [{name: id, at: /Id}]"))+ses(get(sysPath, "expect: {at: {/Id: {same: id}}}")))
		scPassed(t, scGo(t, s, b.target()))
	})
}

func TestScenarioPlaceholders(t *testing.T) {
	b := newSCBMC(t)
	b.dyn["POST /redfish/v1/Echo"] = func() (int, string) { return 200, `{}` }
	body := func() string {
		for _, h := range slices.Backward(b.sent()) {
			if h.path == "/redfish/v1/Echo" {
				return h.body
			}
		}
		return ""
	}
	post := func(t *testing.T, head, bodyYAML string, tg scenario.Target) scenario.Report {
		t.Helper()
		return scGo(t, scn(t, head, ses("{method: POST, path: /redfish/v1/Echo, body: "+bodyYAML+"}")), tg)
	}
	head := "roles: [system]\nwith: {name: QuietBoot, value: \"false\", order: [Pxe, Hdd], n: 3, on: true, none: null}\n" +
		"machines: {m1: {with: {name: Other, order: [Usb]}}}\n"
	t.Run("a whole placeholder takes the value's type, one inside text its text", func(t *testing.T) {
		scPassed(t, post(t, head, `{A: "{name}", B: "{order}", C: "{n}", D: "{on}", E: "{none}", F: "x-{n}-{on}-{name}", `+
			`G: "{system}", H: "{root}"}`, b.target()))
		want := `{"A":"QuietBoot","B":["Pxe","Hdd"],"C":3,"D":true,"E":null,"F":"x-3-true-QuietBoot",` +
			`"G":"/redfish/v1/Systems/1","H":"/redfish/v1"}`
		if got := body(); !jsonSame(got, want) {
			t.Fatalf("the body sent was %s", got)
		}
	})
	t.Run("a machine's own parameters take the place of the scenario's", func(t *testing.T) {
		tg := b.target()
		tg.Machine = "m1"
		scPassed(t, post(t, head, `{A: "{name}", B: "{order}", C: "{n}"}`, tg))
		if got := body(); !jsonSame(got, `{"A":"Other","B":["Usb"],"C":3}`) {
			t.Fatalf("the body sent was %s", got)
		}
	})
	t.Run("a placeholder is not read again in what it was replaced by", func(t *testing.T) {
		s := scn(t, "", ses(get(sysPath, "save: [{name: tag, at: /Plant}]"))+
			ses("{method: POST, path: /redfish/v1/Echo, body: {A: \"{$tag}\"}}"))
		scPassed(t, scGo(t, s, b.target()))
		b.res[sysPath] = `{"Plant":"{$tag}{root}"}`
		scPassed(t, scGo(t, s, b.target()))
		if got := body(); !jsonSame(got, `{"A":"{$tag}{root}"}`) {
			t.Fatalf("the body sent was %s", got)
		}
	})
	t.Run("a role the target does not give fails, as does a saved list in a path", func(t *testing.T) {
		tg := b.target()
		tg.Roles = nil
		scFailed(t, scGo(t, scn(t, head, ses(get("\"{system}\"", ""))), tg), 0, 0, -1, "substitution")
	})
	t.Run("a non-string value in the middle of a path is its JSON text", func(t *testing.T) {
		s := scn(t, head, ses(get("/redfish/v1/Systems/{n}", "expect: {outcome: not-found}")))
		scPassed(t, scGo(t, s, b.target()))
		if r := b.reads(); r[len(r)-1] != "/redfish/v1/Systems/3" {
			t.Fatalf("read %v", r)
		}
	})
}

func jsonSame(a, b string) bool {
	norm := func(s string) string {
		var out bytes.Buffer
		_ = jsonCompact(&out, s)
		return out.String()
	}
	return norm(a) == norm(b)
}

func TestScenarioMatch(t *testing.T) {
	b := newSCBMC(t)
	t.Run("if-match carries the tag last read, of the path itself or another", func(t *testing.T) {
		s := scn(t, "", ses(get(sysPath, ""), get("/redfish/v1/Plain", ""),
			"{method: PATCH, path: "+sysPath+", body: {a: 1}, match: true}",
			"{method: PATCH, path: "+sysPath+", body: {a: 1}, match: /redfish/v1/Plain}",
			"{method: PATCH, path: "+sysPath+", body: {a: 1}}"))
		scPassed(t, scGo(t, s, b.target()))
		var got []string
		for _, h := range b.sent() {
			if h.method == "PATCH" {
				got = append(got, h.ifMatch+"|"+h.ifNone)
			}
		}
		want := []string{`"e` + sysPath + `"|`, `"e/redfish/v1/Plain"|`, "|1"}
		if !slices.Equal(got, want) {
			t.Fatalf("sent %q, want %q", got, want)
		}
	})
	t.Run("a match with no read before it fails, sending nothing", func(t *testing.T) {
		s := scn(t, "", ses("{method: PATCH, path: "+sysPath+", body: {a: 1}, match: true}"))
		scFailed(t, scGo(t, s, b.target()), 0, 0, -1, "match")
	})
}

func TestScenarioEach(t *testing.T) {
	members := func(n int, elem string) func() (int, string) {
		return func() (int, string) {
			var parts []string
			for range n {
				parts = append(parts, elem)
			}
			return 200, `{"Members":[` + strings.Join(parts, ",") + `]}`
		}
	}
	each := func(pick string) string {
		return ses(get("/redfish/v1/Many", "save: [{name: l, at: /Members}]"),
			get("\"{item}\"", "each: {in: l"+pick+"}, expect: {outcome: ok}"))
	}
	t.Run("a request is sent once for each element, as its item", func(t *testing.T) {
		b := newSCBMC(t)
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Systems", "save: [{name: l, at: /Members}]"),
			get("\"{item}\"", "each: {in: l, pick: /@odata.id}, expect: {at: {/Id: {not: x}}}"))), b.target()))
		if got := b.reads(); !slices.Equal(got, []string{"/redfish/v1/Systems", sysPath, "/redfish/v1/Systems/2"}) {
			t.Fatalf("read %v", got)
		}
	})
	t.Run("an element that is itself the item, with no pick", func(t *testing.T) {
		b := newSCBMC(t)
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Strings", "save: [{name: l, at: /Members}]"),
			get("\"{item}\"", "each: {in: l}"))), b.target()))
		if got := b.reads(); len(got) != 3 {
			t.Fatalf("read %v", got)
		}
	})
	t.Run("an item that is no string, or a pick that finds none, fails", func(t *testing.T) {
		b := newSCBMC(t)
		scFailed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Numbers", "save: [{name: l, at: /Members}]"),
			get("\"{item}\"", "each: {in: l}"))), b.target()), 0, 1, -1, "substitution")
		scFailed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Systems", "save: [{name: l, at: /Members}]"),
			get("\"{item}\"", "each: {in: l, pick: /Id}"))), b.target()), 0, 1, -1, "substitution")
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, "save: [{name: l, at: /Id}]"),
			get("\"{item}\"", "each: {in: l}"))), b.target()), 0, 1, -1, "substitution")
	})
	t.Run("a list of 256 is sent, and one of 257 fails before any is sent", func(t *testing.T) {
		b := newSCBMC(t)
		b.dyn["GET /redfish/v1/Many"] = members(256, `"/redfish/v1/Plain"`)
		scPassed(t, scGo(t, scn(t, "", each("")), b.target()))
		if got := len(b.reads()); got != 257 {
			t.Fatalf("read %d", got)
		}
		b = newSCBMC(t)
		b.dyn["GET /redfish/v1/Many"] = members(257, `"/redfish/v1/Plain"`)
		scFailed(t, scGo(t, scn(t, "", each("")), b.target()), 0, 1, -1, "bound exceeded")
		if got := len(b.reads()); got != 1 {
			t.Fatalf("read %d", got)
		}
	})
	t.Run("an element's failing check fails the request", func(t *testing.T) {
		b := newSCBMC(t)
		b.dyn["GET /redfish/v1/Many"] = members(2, `"/redfish/v1/Nothing"`)
		scFailed(t, scGo(t, scn(t, "", each("")), b.target()), 0, 1, 0, "outcome")
	})
}

func TestScenarioBounds(t *testing.T) {
	b := newSCBMC
	pad := func(n int) string { return strings.Repeat("a", n) }
	t.Run("4096 requests of a run are sent, and a 4097th is not", func(t *testing.T) {
		reads := func(n int) string {
			var steps strings.Builder
			for n > 0 {
				k := min(n, 256)
				reqs := make([]string, k)
				for i := range reqs {
					reqs[i] = get("/redfish/v1/Plain", "")
				}
				steps.WriteString(ses(reqs...))
				n -= k
			}
			return steps.String()
		}
		x := b(t)
		scPassed(t, scGo(t, scn(t, "", reads(4096)), x.target()))
		x = b(t)
		scFailed(t, scGo(t, scn(t, "", reads(4097)), x.target()), 16, 0, -1, "bound exceeded")
		if got := len(x.reads()); got != 4096 {
			t.Fatalf("sent %d", got)
		}
	})
	t.Run("a saved value of 64 KiB is kept and one byte more fails, as does a run's total past 1 MiB", func(t *testing.T) {
		x := b(t)
		x.res["/redfish/v1/Big"] = `{"V":"` + pad(65534) + `"}`
		x.res["/redfish/v1/Bigger"] = `{"V":"` + pad(65535) + `"}`
		saves := func(n int) string {
			var s []string
			for i := range n {
				s = append(s, fmt.Sprintf("{name: v%d, at: /V}", i))
			}
			return "[" + strings.Join(s, ", ") + "]"
		}
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Big", "save: "+saves(1)))), x.target()))
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Bigger", "save: "+saves(1))), x.target()), 0, 0, -1, "bound exceeded")
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Big", "save: "+saves(16)))), x.target()))
		scFailed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Big", "save: "+saves(17)))), x.target()), 0, 0, -1, "bound exceeded")
	})
	t.Run("a Redfish answer of 1 MiB is read and one byte more is refused", func(t *testing.T) {
		x := b(t)
		x.dyn["GET /redfish/v1/Over"] = func() (int, string) { return 200, strings.Repeat("a", 1<<20) }
		x.dyn["GET /redfish/v1/Over1"] = func() (int, string) { return 200, strings.Repeat("a", 1<<20+1) }
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Over", "expect: {status: 200}"))), x.target()))
		scFailed(t, scRun(t, "", ses(get("/redfish/v1/Over1", "expect: {status: 200}")), x.target()), 0, 0, -1, "bound exceeded")
	})
	t.Run("a body of 64 KiB as encoded is sent and one byte more is not", func(t *testing.T) {
		x := b(t)
		x.res["/redfish/v1/Big"] = `{"V":"` + pad(65528) + `"}`
		x.res["/redfish/v1/Bigger"] = `{"V":"` + pad(65529) + `"}`
		post := "{method: POST, path: /redfish/v1/Plain, body: {a: \"{$v}\"}}"
		scPassed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Big", "save: [{name: v, at: /V}]"), post)), x.target()))
		scFailed(t, scGo(t, scn(t, "", ses(get("/redfish/v1/Bigger", "save: [{name: v, at: /V}]"), post)), x.target()),
			0, 1, -1, "bound exceeded")
	})
	t.Run("a path of 2 KiB after substitution is sent and one byte more is not", func(t *testing.T) {
		x := b(t)
		path := func(n int) string {
			return "roles: []\nwith: {a: " + pad(1024) + ", b: " + pad(n) + "}\n"
		}
		s := func(n int) scenario.Report {
			return scGo(t, scn(t, path(n), ses(get("/redfish/v1/{a}/{b}", "expect: {outcome: not-found}"))), x.target())
		}
		// "/redfish/v1/" is 12 bytes and the separator 1, so the path is 13 + 1024 + n.
		scPassed(t, s(2048-13-1024))
		scFailed(t, s(2048-13-1024+1), 0, 0, -1, "substitution")
	})
	t.Run("a saved path out of /redfish, or with a dot, a backslash, a bad query or a host, is refused", func(t *testing.T) {
		x := b(t)
		for _, from := range []string{"/Bad", "/Query"} {
			s := scn(t, "", ses(get("/redfish/v1/Where", "save: [{name: w, at: "+from+"}]"), get("\"{$w}\"", "")))
			scFailed(t, scGo(t, s, x.target()), 0, 1, -1, "substitution")
		}
		for _, at := range []string{"/redfish/v1/Where/Other", "/redfish/v1/Where/Slant"} {
			s := scn(t, "", ses(get(at, "save: [{name: w, at: /To}]"), get("\"{$w}\"", "")))
			scFailed(t, scGo(t, s, x.target()), 0, 1, -1, "substitution")
		}
		s := scn(t, "", ses(get("/redfish/v1/Where", "save: [{name: w, at: /To}]"), get("\"{$w}\"", "")))
		scPassed(t, scGo(t, s, x.target()))
		for _, got := range x.reads() {
			if strings.ContainsAny(got, "?@\\") || strings.Contains(got, "..") {
				t.Fatalf("read %q", got)
			}
		}
	})
	t.Run("a login whose Location is no path under /redfish is not a session", func(t *testing.T) {
		x := b(t)
		x.over = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "POST" && r.URL.Path == "/redfish/v1/SessionService/Sessions" {
				w.Header().Set("X-Auth-Token", "t")
				w.Header().Set("Location", "@elsewhere/redfish/v1/x")
				w.WriteHeader(201)
				return true
			}
			return false
		}
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, ""))), x.target()), 0, -1, -1, "login")
		for _, h := range x.sent() {
			if h.method == "DELETE" {
				t.Fatalf("a logout was sent to %q", h.path)
			}
		}
	})
}

func TestScenarioFixedWords(t *testing.T) {
	const markers = "PLANTED"
	head := "with: {expected: PLANTED-EXPECTED}\n"
	steps := strings.Replace(ses(get(sysPath, "expect: {at: {/Plant: {oneOf: [\"{expected}\"]}}}")),
		"  - session:", "  - name: PLANTED-NAME\n    session:", 1)
	t.Run("a failed check prints its indexes and one fixed word, and nothing of either side", func(t *testing.T) {
		b := newSCBMC(t)
		rep, err := scenario.Run(t.Context(), scn(t, head, steps), b.target())
		if err != nil || rep.Status != scenario.Failed {
			t.Fatalf("got %v, %v", rep, err)
		}
		if got := rep.String(); strings.Contains(got, markers) || got != "fail: step 0 request 0 check 0: oneOf" {
			t.Fatalf("printed %q", got)
		}
	})
	t.Run("a refused login and a service that is gone print none of the answer or the address", func(t *testing.T) {
		b := newSCBMC(t)
		tg := b.target()
		tg.Admin.Password = "wrong"
		rep := scGo(t, scn(t, head, steps), tg)
		if got := rep.String(); strings.Contains(got, markers) || got != "fail: step 0: login" {
			t.Fatalf("printed %q", got)
		}
		tg = b.target()
		b.srv.Close()
		rep, err := scenario.Run(t.Context(), scn(t, head, steps), tg)
		host := strings.TrimPrefix(tg.Redfish, "http://")
		if err != nil || strings.Contains(rep.String(), host) || rep.String() != "fail: step 0: transport" {
			t.Fatalf("printed %q, %v", rep, err)
		}
	})
	t.Run("a run with no scenario or no service is an error, and a cancelled context ends it", func(t *testing.T) {
		b := newSCBMC(t)
		if _, err := scenario.Run(t.Context(), nil, b.target()); err == nil {
			t.Fatal("no scenario ran")
		}
		if _, err := scenario.Run(t.Context(), scn(t, "", ses(get(sysPath, ""))), scenario.Target{}); err == nil {
			t.Fatal("no service ran")
		}
		ctx, cancel := context_WithCancel(t)
		cancel()
		if _, err := scenario.Run(ctx, scn(t, "", ses(get(sysPath, ""))), b.target()); err == nil {
			t.Fatal("a cancelled context ran")
		}
	})
}

func TestScenarioLogout(t *testing.T) {
	logged := func(t *testing.T, b *scBMC, want int) {
		t.Helper()
		if got := b.loggedOut(); got != want {
			t.Fatalf("%d logouts, want %d", got, want)
		}
	}
	t.Run("on a pass, on a failed check, on a failed request", func(t *testing.T) {
		b := newSCBMC(t)
		scPassed(t, scGo(t, scn(t, "", ses(get(sysPath, ""))), b.target()))
		logged(t, b, 1)
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, "expect: {status: 500}"))), b.target()), 0, 0, 0, "status")
		logged(t, b, 2)
		scFailed(t, scRun(t, "", ses("{method: PATCH, path: "+sysPath+", body: {}, match: true}"), b.target()), 0, 0, -1, "match")
		logged(t, b, 3)
	})
	t.Run("on a panic in the middle of the session", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		n.captured[sysPath] = []byte(b.res[sysPath])
		n.onCapt = func() { panic("boom") }
		tg := b.target()
		tg.Bench = n
		s := scn(t, "", ses(get(sysPath, "expect: {captured: {json: true}}")))
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("the panic did not reach the caller")
				}
			}()
			_, _ = scenario.Run(t.Context(), s, tg)
		}()
		logged(t, b, 1)
	})
	t.Run("a session of a login the service refuses sends no request and no logout", func(t *testing.T) {
		b := newSCBMC(t)
		tg := b.target()
		tg.Admin.Password = "wrong"
		scFailed(t, scGo(t, scn(t, "", ses(get(sysPath, ""))), tg), 0, -1, -1, "login")
		logged(t, b, 0)
		if len(b.reads()) != 0 {
			t.Fatalf("read %v", b.reads())
		}
	})
	t.Run("a login of its own is substituted", func(t *testing.T) {
		b := newSCBMC(t)
		s := scn(t, "with: {pw: "+scPW+"}\n", "  - session:\n      login: {user: u, password: \"{pw}\"}\n"+
			"      requests:\n        - "+get(sysPath, "expect: {status: 200}")+"\n")
		scPassed(t, scGo(t, s, b.target()))
		if got := b.sent()[1].body; got != `{"Password":"pw","UserName":"u"}` {
			t.Fatalf("logged in with %s", got)
		}
	})
}

func TestScenarioWait(t *testing.T) {
	// The host is on until the driven clock passes 30s, then off: the wait is met on the poll that reads it off.
	off := func(b *scBMC, n *scNode) {
		b.dyn["GET "+sysPath] = func() (int, string) {
			if n.clk.Now().Sub(time.Unix(1000, 0)) >= 30*time.Second {
				return 200, `{"PowerState":"Off"}`
			}
			return 200, `{"PowerState":"On"}`
		}
	}
	wait := func(polls int, every string) string {
		return fmt.Sprintf("  - wait: {request: {method: GET, path: %s}, expect: {at: {/PowerState: \"Off\"}}, "+
			"polls: %d, every: %s}\n", sysPath, polls, every)
	}
	t.Run("met on poll 4, with an advance after each poll before it and none after", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		off(b, n)
		tg := b.target()
		tg.Bench = n
		scPassed(t, scGo(t, scn(t, "", wait(10, "10s")), tg))
		if got := n.advanced(); !slices.Equal(got, []time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second}) {
			t.Fatalf("advanced %v", got)
		}
		advance := scenario.WaitAdvance + ` {"by":"10s"}`
		if want := []string{advance, advance, advance}; !slices.Equal(n.clockOps, want) {
			t.Fatalf("the clock was advanced with %q, want %q", n.clockOps, want)
		}
		if got := len(b.reads()); got != 4 {
			t.Fatalf("polled %d", got)
		}
		if b.loggedOut() != 4 {
			t.Fatalf("%d logouts for 4 polls", b.loggedOut())
		}
	})
	t.Run("a wait whose polls end before it is met fails, with one advance fewer than polls", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		off(b, n)
		tg := b.target()
		tg.Bench = n
		scFailed(t, scGo(t, scn(t, "", wait(3, "10s")), tg), 0, -1, 0, "wait bound")
		if got := n.advanced(); len(got) != 2 {
			t.Fatalf("advanced %v", got)
		}
		if b.loggedOut() != 3 {
			t.Fatalf("%d logouts for 3 polls", b.loggedOut())
		}
	})
	t.Run("one poll, which is met, advances nothing, and unmet advances nothing", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		b.res[sysPath] = `{"PowerState":"Off"}`
		tg := b.target()
		tg.Bench = n
		scPassed(t, scGo(t, scn(t, "", wait(1, "0s")), tg))
		b.res[sysPath] = `{"PowerState":"On"}`
		scFailed(t, scGo(t, scn(t, "", wait(1, "0s")), tg), 0, -1, 0, "wait bound")
		if len(n.advanced()) != 0 {
			t.Fatalf("advanced %v", n.advanced())
		}
	})
	t.Run("a node with no clock, or one that refuses to advance, fails the wait", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		tg := b.target()
		scFailed(t, scGo(t, scn(t, "", wait(2, "10s")), tg), 0, -1, -1, "unavailable")
		tg.Bench = n
		n.opErr = fmt.Errorf("no clock")
		scFailed(t, scGo(t, scn(t, "", wait(2, "10s")), tg), 0, -1, -1, "unavailable")
		n.opErr, n.refuse = nil, http.StatusBadRequest
		scFailed(t, scGo(t, scn(t, "", wait(2, "10s")), tg), 0, -1, -1, "unavailable")
	})
	t.Run("a wait on the status reads the operator's status, with no session", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		tg := b.target()
		tg.Bench = n
		w := "  - wait: {operatorStatus: true, expect: {at: {/runValidity/source: {equal: []}}}, polls: 1}\n"
		scPassed(t, scGo(t, scn(t, "", w), tg))
		w = "  - wait: {operatorStatus: true, expect: {at: {/runValidity/source: {equal: [1]}}}, polls: 1}\n"
		scFailed(t, scGo(t, scn(t, "", w), tg), 0, -1, 0, "wait bound")
		if len(b.sent()) != 0 {
			t.Fatalf("sent %v", b.sent())
		}
		tg.Bench = nil
		scFailed(t, scGo(t, scn(t, "", w), tg), 0, -1, -1, "unavailable")
	})
	t.Run("a poll counts against the run's requests", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		polls := 0
		b.dyn["GET "+sysPath] = func() (int, string) {
			if polls++; polls%1024 == 0 {
				return 200, `{"PowerState":"Off"}`
			}
			return 200, `{"PowerState":"On"}`
		}
		tg := b.target()
		tg.Bench = n
		scFailed(t, scGo(t, scn(t, "", wait(1024, "1s")+wait(1024, "1s")+wait(1024, "1s")+wait(1024, "1s")+wait(1, "1s")), tg),
			4, -1, -1, "bound exceeded")
	})
}

// A controller that drops the first takes of a reset: the system reads On only once the reset has been posted takes
// times, and each post after the first answers status.
func dropping(b *scBMC, takes, status int) *int {
	posted := 0
	b.dyn["POST "+sysPath+"/Actions/ComputerSystem.Reset"] = func() (int, string) {
		if posted++; posted > 1 {
			return status, `{}`
		}
		return 204, ``
	}
	b.dyn["GET "+sysPath] = func() (int, string) {
		if posted >= takes {
			return 200, `{"PowerState":"On"}`
		}
		return 200, `{"PowerState":"Off"}`
	}
	return &posted
}

func TestScenarioRetry(t *testing.T) {
	on := ses(`{method: POST, path: "` + sysPath + `/Actions/ComputerSystem.Reset", body: {ResetType: "On"}, ` +
		`expect: {status: 204}}`)
	retried := func(retry int) string {
		return on + fmt.Sprintf("  - wait: {request: {method: GET, path: %s}, expect: {at: {/PowerState: \"On\"}}, "+
			"polls: 2, every: 1s, retry: %d}\n", sysPath, retry)
	}
	t.Run("the step before is made again once the polls run out, until the wait is met", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		posted := dropping(b, 3, 204)
		tg := b.target()
		tg.Bench = n
		scPassed(t, scGo(t, scn(t, "", retried(2)), tg))
		if *posted != 3 || len(b.reads()) != 5 {
			t.Fatalf("posted %d times and polled %d, want 3 and 5", *posted, len(b.reads()))
		}
		if got := n.advanced(); len(got) != 2 {
			t.Fatalf("advanced %v, want once in each round that ran out, and none after a round's last poll", got)
		}
	})
	t.Run("a wait that retries fewer times than the controller drops fails, its step made again each time", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		posted := dropping(b, 3, 204)
		tg := b.target()
		tg.Bench = n
		scFailed(t, scGo(t, scn(t, "", retried(1)), tg), 1, -1, 0, "wait bound")
		if *posted != 2 || len(b.reads()) != 4 {
			t.Fatalf("posted %d times and polled %d, want 2 and 4", *posted, len(b.reads()))
		}
	})
	t.Run("a step made again is judged as it was the first time, and its failure is its own", func(t *testing.T) {
		b, n := newSCBMC(t), newSCNode()
		dropping(b, 3, http.StatusConflict)
		tg := b.target()
		tg.Bench = n
		scFailed(t, scGo(t, scn(t, "", retried(2)), tg), 0, 0, 0, "status")
	})
	t.Run("a wait that retries with no step before it fails as one that does not retry", func(t *testing.T) {
		b := newSCBMC(t)
		dropping(b, 3, 204)
		tg := b.target()
		tg.Bench = newSCNode()
		s := scn(t, "", retried(2))
		s.Steps = s.Steps[1:] // which the roost refuses of a file
		scFailed(t, scGo(t, s, tg), 0, -1, 0, "wait bound")
	})
}

func TestScenarioOperator(t *testing.T) {
	act := func(o string) string { return "  - operator: " + o + "\n" }
	setup := func(t *testing.T) (scenario.Target, *scNode) {
		n := newSCNode()
		tg := newSCBMC(t).target()
		tg.Bench = n
		return tg, n
	}
	t.Run("an act is handed over with its body substituted, its lone placeholders typed, and is carried out", func(t *testing.T) {
		tg, n := setup(t)
		s := scn(t, "with: {v: image-two, n: 5}\n",
			act("{act: machine-firmware, body: {component: bmc, version: \"{v}\", n: \"{n}\", text: \"a{n}\"}}"))
		scPassed(t, scGo(t, s, tg))
		want := []scOp{{"machine-firmware", `{"component":"bmc","version":"image-two","n":5,"text":"a5"}`}}
		if !slices.Equal(n.ops, want) {
			t.Fatalf("ops %+v, want %+v", n.ops, want)
		}
	})
	t.Run("T-MODEL-250", func(t *testing.T) {
		t.Run("an act with no expect must answer 2xx, and one that expects a status must answer it", func(t *testing.T) {
			tg, n := setup(t)
			step := func(expect string) string { return act("{act: machine-button, body: {computer: c}" + expect + "}") }
			scPassed(t, scGo(t, scn(t, "", step("")), tg))
			scPassed(t, scGo(t, scn(t, "", step(", expect: {status: 204}")), tg))
			scFailed(t, scGo(t, scn(t, "", step(", expect: {status: 409}")), tg), 0, -1, -1, "outcome 204")
			n.refuse = 200
			scPassed(t, scGo(t, scn(t, "", step("")), tg))
			scFailed(t, scGo(t, scn(t, "", step(", expect: {status: 204}")), tg), 0, -1, -1, "outcome 200")
			n.refuse, n.because = 400, "no-computer"
			scFailed(t, scGo(t, scn(t, "", step("")), tg), 0, -1, -1, "outcome 400 no-computer")
			scPassed(t, scGo(t, scn(t, "", step(", expect: {status: 400}")), tg))
			scFailed(t, scGo(t, scn(t, "", step(", expect: {status: 409}")), tg), 0, -1, -1, "outcome 400 no-computer")
			n.refuse, n.because = 404, ""
			scFailed(t, scGo(t, scn(t, "", step("")), tg), 0, -1, -1, "outcome 404")
			n.refuse = 301
			scFailed(t, scGo(t, scn(t, "", step("")), tg), 0, -1, -1, "outcome 301")
		})
	})
	t.Run("a call that itself fails, and a run with no node", func(t *testing.T) {
		tg, n := setup(t)
		n.opErr = fmt.Errorf("down")
		scFailed(t, scGo(t, scn(t, "", act("{act: machine-ac-cycle, body: {computer: c}}")), tg), 0, -1, -1, "act")
		tg.Bench = nil
		scFailed(t, scGo(t, scn(t, "", act("{act: machine-ac-cycle, body: {computer: c}}")), tg), 0, -1, -1, "unavailable")
	})
	t.Run("a body with a name the run does not know, or past its bound, is not sent", func(t *testing.T) {
		tg, n := setup(t)
		saved := ses("{method: POST, path: /redfish/v1/Created, body: {}, save: [{name: made, header: Location}]}")
		scPassed(t, scRun(t, "", saved+act("{act: machine-button, body: {computer: \"{$made}\"}}"), tg))
		if len(n.ops) != 1 || n.ops[0].body != `{"computer":"/redfish/v1/Systems/2"}` {
			t.Fatalf("ops %+v, want the saved value in the body", n.ops)
		}
		whole := ses(get("/redfish/v1/Plain", "save: [{name: ans, answer: true}]"))
		scFailed(t, scRun(t, "", whole+act("{act: machine-button, body: {computer: \"{$ans}\"}}"), tg), 1, -1, -1,
			"substitution")
		long := "with: {a: " + strings.Repeat("a", 1<<10) + "}\n"
		big := act("{act: machine-button, body: {l: [" + strings.Repeat("\"{a}\", ", 70) + "]}}")
		scFailed(t, scRun(t, long, big, tg), 0, -1, -1, "bound exceeded")
	})
	t.Run("the clock's advance is an act like the others, and not the wait's own", func(t *testing.T) {
		tg, n := setup(t)
		scPassed(t, scGo(t, scn(t, "", act("{act: clock-advance, body: {by: 31s}}")), tg))
		if want := []string{scenariofile.ActClockAdvance + ` {"by":"31s"}`}; !slices.Equal(n.clockOps, want) || len(n.ops) != 0 {
			t.Fatalf("advanced by %q, ops %v; want %q", n.clockOps, n.ops, want)
		}
		n.refuse = http.StatusBadRequest
		scFailed(t, scGo(t, scn(t, "", act("{act: clock-advance, body: {by: 31s}}")), tg), 0, -1, -1, "outcome 400")
		scPassed(t, scGo(t, scn(t, "", act("{act: clock-advance, body: {by: 31s}, expect: {status: 400}}")), tg))
		n.opErr = fmt.Errorf("down")
		again := scn(t, "", act("{act: clock-advance, body: {by: 31s}, expect: {status: 400}}"))
		scFailed(t, scGo(t, again, tg), 0, -1, -1, "act")
		n.opErr, n.refuse, n.clockOps = nil, 0, nil
		scFailed(t, scGo(t, scn(t, "", act("{act: wait-advance, body: {by: 31s}}")), tg), 0, -1, -1, "act")
		if len(n.clockOps) != 0 {
			t.Errorf("a step that names the wait's own advance advanced the clock by %q", n.clockOps)
		}
	})
}

func TestScenarioBundle(t *testing.T) {
	step := "  - bundle: {bundle: b2}\n"
	t.Run("the target serves the steps after at the new level, saved values kept", func(t *testing.T) {
		a := newSCBMC(t)
		n := newSCNode()
		var got []string
		n.level = func(bundle string) error {
			got = append(got, bundle)
			a.mu.Lock()
			defer a.mu.Unlock()
			a.res[sysPath] = `{"Id":"1","PowerState":"Off"}`
			return nil
		}
		tg := a.target()
		tg.Bench = n
		s := scn(t, "", ses(get(sysPath, "save: [{name: id, at: /Id}]"))+step+
			ses(get(sysPath, "expect: {at: {/PowerState: \"Off\", /Id: {same: id}}}")))
		scPassed(t, scGo(t, s, tg))
		if !slices.Equal(got, []string{"b2"}) {
			t.Fatalf("level asked for %v", got)
		}
		if len(a.reads()) != 2 || a.loggedOut() != 2 {
			t.Fatalf("reads %v, logged out %d", a.reads(), a.loggedOut())
		}
	})
	t.Run("a refused level fails the step and leaves the target", func(t *testing.T) {
		a := newSCBMC(t)
		n := newSCNode()
		tg := a.target()
		tg.Bench = n
		scFailed(t, scGo(t, scn(t, "", step+ses(get(sysPath, ""))), tg), 0, -1, -1, "bundle refused")
		if len(a.sent()) != 0 {
			t.Fatalf("sent %v", a.sent())
		}
	})
	t.Run("a bundle named by a parameter is substituted, and a run with no node fails", func(t *testing.T) {
		a := newSCBMC(t)
		n := newSCNode()
		var got string
		n.level = func(bundle string) error {
			got = bundle
			return nil
		}
		tg := a.target()
		tg.Bench = n
		scPassed(t, scGo(t, scn(t, "with: {to: b9}\n", "  - bundle: {bundle: \"{to}\"}\n"), tg))
		if got != "b9" {
			t.Fatalf("level asked for %q", got)
		}
		tg.Bench = nil
		scFailed(t, scGo(t, scn(t, "", step), tg), 0, -1, -1, "unavailable")
	})
}

func TestScenarioRequire(t *testing.T) {
	head := "require:\n  - wait: {request: {method: GET, path: " + sysPath + "}, expect: {at: {/Id: \"1\"}}, polls: 1}\n"
	steps := ses(get(sysPath, "expect: {at: {/Id: \"1\"}}"))
	nodeOf := func(body string) scenario.Target {
		n := newSCNode()
		if body != "" {
			n.captured[sysPath] = []byte(body)
		}
		return scenario.Target{Bench: n}
	}
	t.Run("a check met passes, and one not met makes the machine n/a, never a pass or a failure", func(t *testing.T) {
		rep, err := scenario.Require(t.Context(), scn(t, head, steps), nodeOf(`{"Id":"1"}`))
		if err != nil || rep.Status != scenario.Passed {
			t.Fatalf("got %v, %v", rep, err)
		}
		rep, err = scenario.Require(t.Context(), scn(t, head, steps), nodeOf(`{"Id":"2"}`))
		if err != nil || rep.Status != scenario.NotApplicable || rep.Failure.Why != "equals" {
			t.Fatalf("got %v, %v", rep, err)
		}
		if rep.String() != "n/a: step 0 check 0: equals" {
			t.Fatalf("printed %q", rep)
		}
	})
	t.Run("a path the capture does not hold is read as not found, and the machine is n/a", func(t *testing.T) {
		rep, err := scenario.Require(t.Context(), scn(t, head, steps), nodeOf(""))
		if err != nil || rep.Status != scenario.NotApplicable {
			t.Fatalf("got %v, %v", rep, err)
		}
		only := "require:\n  - wait: {request: {method: GET, path: " + sysPath + "}, expect: {outcome: ok}, polls: 1}\n"
		if rep, _ := scenario.Require(t.Context(), scn(t, only, steps), nodeOf("")); rep.Status != scenario.NotApplicable ||
			rep.Failure.Why != "outcome" {
			t.Fatalf("got %v", rep)
		}
	})
	t.Run("no node to ask is no run", func(t *testing.T) {
		if _, err := scenario.Require(t.Context(), scn(t, head, steps), scenario.Target{}); err == nil {
			t.Fatal("a require with no node ran")
		}
	})
	t.Run("a require sends nothing to the service", func(t *testing.T) {
		b := newSCBMC(t)
		tg := b.target()
		tg.Bench = nodeOf(`{"Id":"1"}`).Bench
		rep, err := scenario.Require(t.Context(), scn(t, head, steps), tg)
		if err != nil || rep.Status != scenario.Passed || len(b.sent()) != 0 {
			t.Fatalf("got %v, %v, %d requests", rep, err, len(b.sent()))
		}
	})
	t.Run("run does not run the checks", func(t *testing.T) {
		b := newSCBMC(t)
		b.res[sysPath] = `{"Id":"2"}`
		scPassed(t, scGo(t, scn(t, head, ses(get(sysPath, "expect: {at: {/Id: \"2\"}}"))), b.target()))
	})
}

func TestScenarioApplies(t *testing.T) {
	s := scn(t, "needs: [reset]\nroles: [system]\n", ses(get("\"{system}\"", "")))
	roles := map[string]string{"system": sysPath}
	for _, c := range []struct {
		name  string
		has   []string
		roles map[string]string
		want  bool
	}{
		{"a machine with the need and the role", []string{"reset", "x"}, roles, true},
		{"a machine without the need", []string{"x"}, roles, false},
		{"a machine without the role", []string{"reset"}, map[string]string{"manager": "/redfish/v1/Managers/1"}, false},
		{"a machine with neither", nil, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := s.Applies(c.has, c.roles); got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestScenarioStatusStrings(t *testing.T) {
	words := map[scenario.Status]string{scenario.Passed: "pass", scenario.Failed: "fail", scenario.NotApplicable: "n/a"}
	for st, want := range words {
		if st.String() != want {
			t.Fatalf("%d prints %q", st, st.String())
		}
	}
	if (scenario.Report{}).Status == scenario.Passed || scenario.Status(0).String() != "none" {
		t.Fatal("a report that holds nothing passed")
	}
}

func TestScenarioFailureWords(t *testing.T) {
	// The words of the report are the fixed vocabulary, whatever fails.
	f := scenario.Failure{Step: 2, Request: 1, Check: 0, Why: "has"}
	if got := f.String(); got != "step 2 request 1 check 0: has" {
		t.Fatalf("printed %q", got)
	}
	if got := (scenario.Failure{Step: 2, Request: -1, Check: -1, Why: "login"}).String(); got != "step 2: login" {
		t.Fatalf("printed %q", got)
	}
}

func TestScenarioMethodHeaders(t *testing.T) {
	b := newSCBMC(t)
	scPassed(t, scGo(t, scn(t, "", ses(get(sysPath, ""), "{method: DELETE, path: /redfish/v1/Plain}")), b.target()))
	var got []string
	for _, h := range b.sent() {
		if h.path == sysPath || h.path == "/redfish/v1/Plain" {
			got = append(got, h.method+":"+h.token+":"+h.ifNone)
		}
	}
	if want := []string{"GET:tok1:1", "DELETE:tok1:"}; !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
	// the root is read before the login, with no token
	if h := b.sent()[0]; h.path != "/redfish/v1/" || h.token != "" {
		t.Fatalf("first request %+v", h)
	}
}

func TestScenarioNotNeedsComparable(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Deep"] = `{"A":` + strings.Repeat("[", 70) + "1" + strings.Repeat("]", 70) + `}`
	b.res["/redfish/v1/Big"] = `{"V":"` + strings.Repeat("a", 40000) + `"}`
	run := func(e string) scenario.Report {
		return scRun(t, "", ses(get("/redfish/v1/Big", "save: [{name: big, at: /V}]"),
			get("/redfish/v1/Deep", "expect: {at: {"+e+"}}")), b.target())
	}
	t.Run("a value that cannot be walked is neither equal to another nor known to differ", func(t *testing.T) {
		scFailed(t, run("/A: {not: [1]}"), 0, 1, 0, "not")
		scFailed(t, run("/A: {equal: [1]}"), 0, 1, 0, "equals")
		scFailed(t, run("/A: {not: x}"), 0, 1, 0, "not")
		many := []byte(`{"A":[1` + strings.Repeat(",1", 1<<18) + `]}`)
		for op, why := range map[string]string{"not": "not", "equal": "equals"} {
			if got, _ := scenario.Judge(expectOf(t, "/A: {"+op+": [1]}"), 200, 0, many, nil); got != why {
				t.Errorf("%s of a value of too many parts is judged %q, want %q", op, got, why)
			}
		}
	})
}

func TestScenarioNotOfBigOperands(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Big"] = `{"V":"` + strings.Repeat("a", 40000) + `"}`
	pair := func(op string) scenario.Report {
		return scRun(t, "", ses(get("/redfish/v1/Big", "save: [{name: big, at: /V}]"),
			get(sysPath, "expect: {at: {/Status: {not: "+op+"}}}")), b.target())
	}
	t.Run("an operand of 64 KiB or less is compared, one past it is not", func(t *testing.T) {
		scPassed(t, pair(`{State: Other}`))
		scPassed(t, pair(`{State: Other, X: 1}`)) // two differences are still a difference
		scPassed(t, pair(`{State: Enabled, X: "{$big}"}`))
		scFailed(t, pair(`{State: Enabled}`), 0, 1, 0, "not")
		scFailed(t, pair(`{A: "{$big}", B: "{$big}"}`), 0, 1, 0, "bound exceeded")
	})
}

func TestScenarioNullAt(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Nulls"] = `{"Gone":null,"Here":"x"}`
	run := func(at string) scenario.Report {
		return scGo(t, scn(t, "", ses(get("/redfish/v1/Nulls", "expect: {at: {"+at+"}}"))), b.target())
	}
	t.Run("null is the JSON null, and the other pointers beside it are judged", func(t *testing.T) {
		scPassed(t, run("/Gone: null, /Here: x"))
		scFailed(t, run("/Gone: null, /Here: Nonsense"), 0, 0, 1, "equals")
	})
	t.Run("null is not met by another value, nor by a pointer the body lacks", func(t *testing.T) {
		scFailed(t, run("/Here: null"), 0, 0, 0, "equals")
		scFailed(t, run("/Absent: null, /Here: x"), 0, 0, 0, "equals")
	})
}

func TestScenarioScalarsAsRead(t *testing.T) {
	b := newSCBMC(t)
	b.res["/redfish/v1/Dated"] = `{"D":"2024-01-15"}`
	b.dyn["POST /redfish/v1/Echo"] = func() (int, string) { return 200, `{}` }
	s := scn(t, "", ses(get("/redfish/v1/Dated", "expect: {at: {/D: 2024-01-15}}"),
		"{method: POST, path: /redfish/v1/Echo, body: {when: 2024-01-15, at: [2024-01-15]}}"))
	scPassed(t, scGo(t, s, b.target()))
	var got string
	for _, h := range b.sent() {
		if h.path == "/redfish/v1/Echo" {
			got = h.body
		}
	}
	if got != `{"when":"2024-01-15","at":["2024-01-15"]}` {
		t.Fatalf("the body sent was %s", got)
	}
	scFailed(t, scRun(t, "", ses(get("/redfish/v1/Dated", "expect: {at: {/D: 2024-01-16}}")), b.target()), 0, 0, 0, "equals")
}

func TestScenarioCancelledSession(t *testing.T) {
	b, n := newSCBMC(t), newSCNode()
	n.captured[sysPath] = []byte(b.res[sysPath])
	ctx, cancel := context.WithCancel(t.Context())
	n.onCapt = cancel
	tg := b.target()
	tg.Bench = n
	s := scn(t, "", ses(get(sysPath, "expect: {captured: {json: true}}"), get(sysPath, "")))
	if _, err := scenario.Run(ctx, s, tg); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if b.loggedOut() != 1 {
		t.Fatalf("%d logouts after a cancelled context", b.loggedOut())
	}
}

func TestScenarioStatusCap(t *testing.T) {
	b, n := newSCBMC(t), newSCNode()
	tg := b.target()
	tg.Bench = n
	w := "  - wait: {operatorStatus: true, expect: {at: {/x: 1}}, polls: 1}\n"
	body := func(size int) string {
		head := `{"x":1,"p":"`
		return head + strings.Repeat("a", size-len(head)-2) + `"}`
	}
	n.status = body(1 << 20)
	scPassed(t, scRun(t, "", w, tg))
	n.status = body(1<<20 + 1)
	scFailed(t, scRun(t, "", w, tg), 0, -1, -1, "unavailable")
}

func TestScenarioSubstitutedPathsAndActs(t *testing.T) {
	b, n := newSCBMC(t), newSCNode()
	n.captured["/redfish/v1/Systems/2"] = []byte(b.res["/redfish/v1/Systems/2"])
	tg := b.target()
	tg.Bench = n
	head := "with: {other: /redfish/v1/Systems/2, bad: /redfish/v1/../Secret}\n"
	t.Run("a match path and a captured path are substituted, and checked after", func(t *testing.T) {
		read := get("/redfish/v1/Systems/2", "")
		patch := func(match string) string {
			return "{method: PATCH, path: /redfish/v1/Systems/2, body: {a: 1}, match: \"" + match + "\"}"
		}
		scPassed(t, scRun(t, head, ses(read, patch("{other}"), get("/redfish/v1/Systems/2",
			"expect: {captured: {json: \"{other}\"}}")), tg))
		scFailed(t, scRun(t, head, ses(read, patch("{bad}")), tg), 0, 1, -1, "substitution")
		byBytes := get("/redfish/v1/Systems/2", "expect: {captured: {bytes: \"{bad}\"}}")
		scFailed(t, scRun(t, head, ses(byBytes), tg), 0, 0, 0, "captured")
	})
	t.Run("a path of one trailing slash is sent as written, and one that substitution doubles is not", func(t *testing.T) {
		b := newSCBMC(t)
		b.res["/redfish/v1/Systems/1/"] = `{"Id":"slashed"}`
		tg := b.target()
		tg.Bench = newSCNode()
		scPassed(t, scRun(t, "", ses(get("/redfish/v1/Systems/1/", "expect: {at: {/Id: slashed}}")), tg))
		if got := b.reads(); len(got) != 1 || got[0] != "/redfish/v1/Systems/1/" {
			t.Fatalf("sent %q, want the slashed path", got)
		}
		doubled := "with: {other: /redfish/v1/Systems/2/}\n"
		scFailed(t, scRun(t, doubled, ses(get("{other}/", "")), tg), 0, 0, -1, "substitution")
		if got := b.reads(); len(got) != 1 {
			t.Fatalf("the doubled path was sent: %q", got)
		}
	})
	t.Run("an os act hands over its response and its delay", func(t *testing.T) {
		scPassed(t, scRun(t, "", "  - operator: {act: machine-os, body: {computer: c, response: delays, delay: 5s}}\n", tg))
		scPassed(t, scRun(t, "", "  - operator: {act: machine-os, body: {computer: c, response: ignores}}\n", tg))
		want := []scOp{{"machine-os", `{"computer":"c","response":"delays","delay":"5s"}`},
			{"machine-os", `{"computer":"c","response":"ignores"}`}}
		if !slices.Equal(n.ops, want) {
			t.Fatalf("ops %+v", n.ops)
		}
	})
}

func TestScenarioUnreadAnswer(t *testing.T) {
	b := newSCBMC(t)
	b.over = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/redfish/v1/Short" {
			return false
		}
		w.Header().Set("Content-Length", "64")
		_, _ = w.Write([]byte(`{}`))
		return true
	}
	scPassed(t, scRun(t, "", ses(get(sysPath, "")), b.target()))
	scFailed(t, scRun(t, "", ses(get("/redfish/v1/Short", "")), b.target()), 0, 0, -1, "transport")
}
