// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/scenario"
)

func TestScenarioHeaders(t *testing.T) {
	bmc := func() *scBMC {
		b := newSCBMC(t)
		b.headers[sysPath] = http.Header{"Retry-After": {"5"}, "X-Multi": {"a", "b"}, "X-Empty": {""}}
		return b
	}
	run := func(b *scBMC, expect string) scenario.Report {
		return scRun(t, "", ses(get(sysPath, "save: [{name: tag, header: ETag}]"))+
			ses(get(sysPath, "expect: {"+expect+"}")), b.target())
	}
	t.Run("a value that is the header's, in any case of its name", func(t *testing.T) {
		b := bmc()
		scPassed(t, run(b, "headers: {Retry-After: \"5\", etag: \"{$tag}\", x-multi: \"a, b\", X-EMPTY: \"\"}"))
	})
	t.Run("a value that is not the header's, the one of two checks that fails named by its place", func(t *testing.T) {
		b := bmc()
		scFailed(t, run(b, "headers: {Retry-After: \"6\"}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {Retry-After: \"5\", ETag: \"{$tag}x\"}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {Retry-After: \"6\", ETag: \"{$tag}\"}"), 1, 0, 1, "headers")
		// checks run by name without regard to case, whatever case it is written in
		scFailed(t, run(b, "headers: {Retry-After: \"5\", etag: x}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {retry-after: \"6\", ETag: \"{$tag}\"}"), 1, 0, 1, "headers")
		scFailed(t, run(b, "headers: {X-Multi: a}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {X-Empty: x}"), 1, 0, 0, "headers")
	})
	t.Run("a header that is absent, and one that is not where null says it must be", func(t *testing.T) {
		b := bmc()
		scPassed(t, run(b, "headers: {X-Missing: null, Location: null}"))
		scFailed(t, run(b, "headers: {Retry-After: null}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {X-Empty: null}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {X-Missing: \"\"}"), 1, 0, 0, "headers")
		scFailed(t, run(b, "headers: {X-Missing: x}"), 1, 0, 0, "headers")
	})
	t.Run("a placeholder fills a header value", func(t *testing.T) {
		b := bmc()
		s := scn(t, "with: {v: \"5\"}\n", ses(get(sysPath, "expect: {headers: {Retry-After: \"{v}\"}}")))
		scPassed(t, scGo(t, s, b.target()))
		tg := b.target()
		s = scn(t, "with: {v: \"6\"}\n", ses(get(sysPath, "expect: {headers: {Retry-After: \"{v}\"}}")))
		scFailed(t, scGo(t, s, tg), 0, 0, 0, "headers")
	})
	t.Run("a header check of a wait, and the failure says nothing of the value", func(t *testing.T) {
		b := bmc()
		w := func(v string) string {
			return "  - wait: {request: {method: GET, path: " + sysPath + "}, polls: 1, " +
				"expect: {headers: {Retry-After: " + v + "}}}\n"
		}
		scPassed(t, scRun(t, "", w("\"5\""), b.target()))
		rep := scRun(t, "", w("\"PLANTED-VALUE\""), b.target())
		scFailed(t, rep, 0, -1, 0, "wait bound")
		if strings.Contains(rep.String(), "PLANTED") || strings.Contains(rep.String(), "Retry") {
			t.Fatalf("printed %q", rep)
		}
	})
	t.Run("an answer that carries a header the expect does not name is no failure", func(t *testing.T) {
		b := bmc()
		scPassed(t, run(b, "outcome: ok, headers: {Retry-After: \"5\"}"))
	})
}

// raw is the head the capture holds at sysPath, written as the service sent it, with the framing and Date of its own
// answer.
func raw(b *scBMC) http.Header {
	return http.Header{"Date": {"Mon, 02 Jan 2006 15:04:05 GMT"}, "Content-Type": {"application/json"},
		"Etag": {`"e` + sysPath + `"`}, "Content-Length": {strconv.Itoa(len(b.res[sysPath]))}}
}

func TestScenarioCapturedHead(t *testing.T) {
	setup := func() (*scBMC, *scNode, scenario.Target) {
		b, n := newSCBMC(t), newSCNode()
		b.headers[sysPath] = http.Header{"Content-Type": {"application/json"}}
		tg := b.target()
		tg.Bench = n
		n.captured[sysPath] = []byte(b.res[sysPath])
		n.heads[sysPath] = scCap{status: 200, head: raw(b)}
		return b, n, tg
	}
	both := ses(get(sysPath, "expect: {captured: {json: true, head: true}}"))
	alone := ses(get(sysPath, "expect: {captured: {head: true}}"))
	t.Run("the status and head as captured, but for the Date, with the body or alone", func(t *testing.T) {
		_, _, tg := setup()
		scPassed(t, scRun(t, "", both, tg))
		scPassed(t, scRun(t, "", alone, tg))
	})
	t.Run("a name written in another case is the same header", func(t *testing.T) {
		_, n, tg := setup()
		h := n.heads[sysPath]
		for k, v := range h.head {
			delete(h.head, k)
			h.head[strings.ToLower(k)] = v
		}
		scPassed(t, scRun(t, "", alone, tg))
	})
	t.Run("a status, a value, a header more or one fewer fails, with the body as captured", func(t *testing.T) {
		_, n, tg := setup()
		good := n.heads[sysPath]
		edit := func(f func(h scCap)) {
			h := scCap{status: good.status, head: good.head.Clone()}
			f(h)
			n.heads[sysPath] = scCap{status: h.status, head: h.head}
		}
		for _, change := range map[string]func(h scCap){
			"a value":       func(h scCap) { h.head.Set("ETag", `"other"`) },
			"a header more": func(h scCap) { h.head.Set("X-Extra", "1") },
			"a header less": func(h scCap) { h.head.Del("ETag") },
			"a line more":   func(h scCap) { h.head.Add("ETag", `"again"`) },
		} {
			edit(change)
			scFailed(t, scRun(t, "", both, tg), 0, 0, 0, "captured")
			scFailed(t, scRun(t, "", alone, tg), 0, 0, 0, "captured")
			// the same capture, body only, is not held to its head
			scPassed(t, scRun(t, "", ses(get(sysPath, "expect: {captured: {json: true}}")), tg))
		}
		n.heads[sysPath] = scCap{status: 404, head: good.head}
		scFailed(t, scRun(t, "", alone, tg), 0, 0, 0, "captured")
	})
	t.Run("a head of a body that differs fails, and a capture with no head, or no node, fails", func(t *testing.T) {
		b, n, tg := setup()
		n.captured[sysPath] = []byte(`{"Id":"other"}`)
		scFailed(t, scRun(t, "", both, tg), 0, 0, 0, "captured")
		scPassed(t, scRun(t, "", alone, tg))
		delete(n.heads, sysPath)
		scFailed(t, scRun(t, "", alone, tg), 0, 0, 0, "captured")
		scFailed(t, scRun(t, "", alone, b.target()), 0, 0, 0, "captured")
	})
	t.Run("a head of the path named, and of a query", func(t *testing.T) {
		b, n, tg := setup()
		n.heads[qPath] = scCap{status: 200, head: raw(b)}
		n.heads[sysPath] = scCap{status: 200, head: http.Header{"X-Other": {"1"}}}
		q := ses(get(qPath, "expect: {captured: {head: true}}"))
		scPassed(t, scRun(t, "", q, tg))
		scFailed(t, scRun(t, "", ses(get(qPath, "expect: {captured: {bytes: \""+sysPath+"\", head: true}}")), tg), 0, 0, 0,
			"captured")
	})
	t.Run("the framing of the capture's answer, which the node writes afresh, is no difference", func(t *testing.T) {
		b, n, tg := setup()
		for _, framing := range []http.Header{{"Connection": {"close"}}, {"Connection": {"Close"}},
			{"Transfer-Encoding": {"chunked"}}} {
			h := raw(b)
			h.Del("Content-Length")
			maps.Copy(h, framing)
			n.heads[sysPath] = scCap{status: 200, head: h}
			scPassed(t, scRun(t, "", both, tg))
			scPassed(t, scRun(t, "", alone, tg))
		}
		for _, other := range []http.Header{{"Connection": {"close"}, "Content-Type": {"text/plain"}},
			{"Connection": {"keep-alive"}}} {
			h := raw(b)
			h.Del("Content-Length")
			maps.Copy(h, other)
			n.heads[sysPath] = scCap{status: 200, head: h}
			scFailed(t, scRun(t, "", alone, tg), 0, 0, 0, "captured")
		}
	})
	t.Run("an ETag differs or is gone where the body was rewritten, and no other header may", func(t *testing.T) {
		b, n, tg := setup()
		n.captured[sysPath] = []byte(strings.Replace(b.res[sysPath], `"On"`, `"Off"`, 1))
		n.bound[sysPath] = []string{"/PowerState"}
		h := raw(b)
		h.Set("ETag", `"captured"`)
		n.heads[sysPath] = scCap{status: 200, head: h}
		scPassed(t, scRun(t, "", both, tg))
		scPassed(t, scRun(t, "", alone, tg))
		h.Del("ETag")
		scPassed(t, scRun(t, "", both, tg))
		h.Set("Content-Type", "text/plain")
		scFailed(t, scRun(t, "", both, tg), 0, 0, 0, "captured")
		scFailed(t, scRun(t, "", alone, tg), 0, 0, 0, "captured")
	})
	t.Run("names that differ only in case join in one order, whatever the map's", func(t *testing.T) {
		b, n, tg := setup()
		b.headers[sysPath]["X-Multi"] = []string{"a", "b"}
		for _, c := range []struct {
			upper, lower string
			pass         bool
		}{{"a", "b", true}, {"b", "a", false}} {
			h := raw(b)
			h["X-Multi"], h["x-multi"] = []string{c.upper}, []string{c.lower}
			n.heads[sysPath] = scCap{status: 200, head: h}
			for range 32 {
				if rep := scRun(t, "", alone, tg); c.pass {
					scPassed(t, rep)
				} else {
					scFailed(t, rep, 0, 0, 0, "captured")
				}
			}
		}
	})
}
