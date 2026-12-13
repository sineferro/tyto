// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// lettered are the resources the root of erring links, in order.
var lettered = []string{"/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C", "/redfish/v1/D", "/redfish/v1/E",
	"/redfish/v1/F"}

// erring is a BMC whose root links each of lettered, the rules given answering before each one's 200.
func erring(t *testing.T, rules ...stubbmc.Rule) *bmc {
	t.Helper()
	rules = append(slices.Clone(rules), at("/redfish/v1/", rootLinking(lettered...)))
	for _, p := range lettered {
		rules = append(rules, at(p, odata(p)))
	}
	return serveTree(t, rules...)
}

// errorRunOf is a run against b whose error run is n, its back-off base 5 s.
func errorRunOf(t *testing.T, b *bmc, n int) *capture.Run {
	t.Helper()
	r, _ := newRun(t, b)
	r.Limits.ErrorRun, r.Limits.BackoffBase, r.Limits.BackoffCap = n, 5*time.Second, 90*time.Second
	return r
}

// relogged is a session run on erring's BMC that crawls first, re-logs in at the 401 to its last, sends that
// again, then crawls the rest.
func relogged(first, rest []string) []stubbmc.Req {
	var want []stubbmc.Req
	for _, q := range sessionRun(first...) {
		if q == get(coll) && len(want) > 3 {
			break
		}
		want = append(want, q)
	}
	want = append(want, post(coll), remove(session1), get(first[len(first)-1]))
	for _, p := range rest {
		want = append(want, get(p))
	}
	return append(want, get(coll), remove(coll+"/2"))
}

func TestErrorRun(t *testing.T) {
	const base = 5 * time.Second
	a, bb, cc, dd, ee, ff := lettered[0], lettered[1], lettered[2], lettered[3], lettered[4], lettered[5]
	empty := []wire.Header{{Name: "Content-Length", Value: "0"}}

	t.Run("T-CAP-202", func(t *testing.T) {
		var fives []stubbmc.Rule
		for _, p := range lettered[:5] {
			fives = append(fives, busyWith(p, 0, 500))
		}
		t.Run("the third error answer in a row sets off one wait and one check, and the run starts over",
			inBubble(func(t *testing.T) {
				b := erring(t, fives...)
				r := errorRunOf(t, b, 3)
				clean(t, driven(t, r, b))
				onlyRequests(t, b, sessionRun(a, bb, cc, "/redfish/v1/", dd, ee, ff)...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), base)
				d := readOut(t, r.Out)
				for _, p := range lettered[:5] {
					if body, _ := d.Body(statusesAre(t, d, p, 500)[0]); string(body) != busyBody {
						t.Errorf("%s's line holds %q, want the 500's body", p, body)
					}
				}
				guardsAre(t, d, capdir.Guards{Backoff: 1, Errors: 1})
			}))
	})

	t.Run("T-CAP-203", func(t *testing.T) {
		cutAt := func(r stubbmc.Rule) stubbmc.Rule {
			r.Fault = stubbmc.FaultResetMidBody
			return r
		}
		cut := cutAt(jsonAnswer("GET", bb, 0, `{"@odata.id":"/redfish/v1/B","Oem":"half of this body is never sent"}`))
		streaming := func(status int) stubbmc.Rule {
			r := answer("GET", bb, 0, status, []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}}, "data: {}\n\n")
			r.Respond.Repeat = time.Second
			return r
		}
		over := `"` + strings.Repeat("x", 1<<20) + `"`
		overBody := func(status int) stubbmc.Rule {
			return answer("GET", bb, 0, status, []wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Length", Value: strconv.Itoa(len(over))}}, over)
		}
		half := `{"error":"half of this body is never sent"}`
		cutRedirect := cutAt(answer("GET", bb, 0, 302, []wire.Header{{Name: "Location", Value: "/redfish/v1/Elsewhere"},
			{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Length", Value: strconv.Itoa(len(half))}}, half))
		// An interim answer whose body stands where the final status line should be: no status line is read.
		noStatus := answer("GET", bb, 0, 100, nil, "not a status line\r\n\r\n")
		fired := capdir.Guards{Backoff: 1, Errors: 1}
		for _, tc := range []struct {
			name   string
			rules  []stubbmc.Rule
			want   []stubbmc.Req
			waits  []time.Duration
			guards capdir.Guards
		}{
			{"(a) a 502, a body reset half way and a malformed answer make a run",
				[]stubbmc.Rule{busyWith(a, 0, 502), cut, raw("GET", cc, 0, 200, "X-Odd : 1")},
				sessionRun(a, bb, cc, "/redfish/v1/", dd, ee, ff), []time.Duration{base}, fired},
			{"(e) a 503 neither counts nor starts the run over, and the wait after the run is doubled",
				[]stubbmc.Rule{busyWith(a, 0, 500), busyWith(bb, 0, 500), busy(cc, 1), busyWith(cc, 2, 504)},
				sessionRun(a, bb, cc, "/redfish/v1/", cc, "/redfish/v1/", dd, ee, ff), []time.Duration{base, 2 * base},
				capdir.Guards{Backoff: 2, Errors: 1}},
			{"(f) a timeout neither counts nor starts the run over",
				[]stubbmc.Rule{busyWith(a, 0, 500), busyWith(bb, 0, 500), fault("GET", cc, 1, stubbmc.FaultHang),
					busyWith(cc, 2, 500)},
				sessionRun(a, bb, cc, "/redfish/v1/", cc, "/redfish/v1/", dd, ee, ff), []time.Duration{timeout + base, 2 * base},
				capdir.Guards{Backoff: 2, Errors: 1}},
			{"(g) a 401 that re-logs in neither counts nor starts the run over",
				[]stubbmc.Rule{busyWith(a, 0, 500), busyWith(bb, 0, 500), answer("GET", cc, 1, 401, empty, ""),
					busyWith(cc, 2, 500)},
				relogged([]string{a, bb, cc}, []string{"/redfish/v1/", dd, ee, ff}), []time.Duration{base}, fired},
			{"(k) a 302 cut short counts, and is not followed",
				[]stubbmc.Rule{busyWith(a, 0, 500), cutRedirect, busyWith(cc, 0, 500)},
				sessionRun(a, bb, cc, "/redfish/v1/", dd, ee, ff), []time.Duration{base}, fired},
			{"a malformed answer whose status line was never read counts",
				[]stubbmc.Rule{busyWith(a, 0, 500), noStatus, busyWith(cc, 0, 500)},
				sessionRun(a, bb, cc, "/redfish/v1/", dd, ee, ff), []time.Duration{base}, fired},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := erring(t, tc.rules...)
				r := errorRunOf(t, b, 3)
				clean(t, driven(t, r, b))
				onlyRequests(t, b, tc.want...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), tc.waits...)
				guardsAre(t, readOut(t, r.Out), tc.guards)
			}))
		}
		// With an error run of 2, a 5xx between two 500s that neither counts nor resets lets the second fire.
		for _, tc := range []struct {
			name  string
			rule  stubbmc.Rule
			fires bool
		}{
			{"(c) a 500 event stream neither counts nor starts the run over", streaming(500), true},
			{"(d) a 500 over --max-body neither counts nor starts the run over", overBody(500), true},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := erring(t, busyWith(a, 0, 500), tc.rule, busyWith(cc, 0, 500))
				r := errorRunOf(t, b, 2)
				clean(t, driven(t, r, b))
				want, waits, guards := sessionRun(lettered...), []time.Duration(nil), capdir.Guards{}
				if tc.fires {
					want, waits, guards = sessionRun(a, bb, cc, "/redfish/v1/", dd, ee, ff), []time.Duration{base}, fired
				}
				onlyRequests(t, b, want...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), waits...)
				guardsAre(t, readOut(t, r.Out), guards)
			}))
		}
	})

	t.Run("T-CAP-204", inBubble(func(t *testing.T) {
		b := erring(t, busy(a, 1), busyWith(a, 2, 500), busyWith(bb, 0, 500), busy(cc, 1), busy(dd, 1))
		r := errorRunOf(t, b, 2)
		r.Limits.BackoffCap = 10 * base
		clean(t, driven(t, r, b))
		onlyRequests(t, b, sessionRun(a, "/redfish/v1/", a, bb, "/redfish/v1/", cc, "/redfish/v1/", cc, dd, "/redfish/v1/",
			dd, ee, ff)...)
		// A 500 does not start the count over, a passing check does not either, and C's 200 does.
		gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base, 4*base, base)
		guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 4, Errors: 1})
	}))

	t.Run("T-CAP-205", func(t *testing.T) {
		fails := []stubbmc.Rule{busyWith(a, 0, 500), busyWith(bb, 0, 500)}
		whole := sessionRun(lettered...)
		lastGaps := func(b *bmc, n int) []time.Duration {
			log := b.Log()
			return gaps(log[len(log)-n-1:])
		}
		t.Run("(a) checks that fail stop the run, and the logout waits the next back-off", inBubble(func(t *testing.T) {
			b := erring(t, append(fails, nth(at("/redfish/v1/", rootLinking(lettered...)), 1), busy("/redfish/v1/", 0))...)
			r := errorRunOf(t, b, 2)
			r.Limits.HealthFails, r.Limits.BackoffCap = 2, 4*base
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			onlyRequests(t, b, cutAfter(whole, bb, rootAgain, rootAgain, remove(session1))...)
			gapsAre(t, "the waits after B", lastGaps(b, 3), base, 2*base, 4*base)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 3, Errors: 1})
		}))
		t.Run("(d) with no slot left for the check, the wait is taken and the run stops", inBubble(func(t *testing.T) {
			b := erring(t, fails...)
			r := errorRunOf(t, b, 2)
			r.Limits.MaxRequests = slices.Index(whole, get(bb)) + 1
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			onlyRequests(t, b, cutAfter(whole, bb, remove(session1))...)
			gapsAre(t, "the wait before the logout", lastGaps(b, 1), base)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Errors: 1})
		}))
		// The first firing's span of b is spent; the next wait, 2b, would fit the budget of 2.5b alone.
		for _, tc := range []struct {
			name   string
			more   []stubbmc.Rule
			last   string
			errors int
		}{
			{"(e) unhealthy time sums over a second firing", []stubbmc.Rule{busyWith(cc, 0, 500), busyWith(dd, 0, 500)}, dd, 2},
			{"(f) and over a failure after a firing", []stubbmc.Rule{busy(cc, 0)}, cc, 1},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := erring(t, slices.Concat(fails, tc.more)...)
				r := errorRunOf(t, b, 2)
				r.Limits.MaxUnhealthy = 5 * base / 2
				ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy-time")
				onlyRequests(t, b, cutAfter(sessionRun(a, bb, "/redfish/v1/", cc, dd, ee, ff), tc.last, remove(session1))...)
				gapsAre(t, "the logout's wait", lastGaps(b, 1), 2*base)
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 2, Errors: tc.errors})
			}))
		}
		t.Run("(g) a body that cannot be written is no error answer", inBubble(func(t *testing.T) {
			b := erring(t, delayed(busyWith(a, 0, 500), time.Second))
			r := errorRunOf(t, b, 1)
			res := bodiesUnwritable(t, r, b)
			ended(t, res, r.Out.Path, 10, "write-error")
			onlyRequests(t, b, cutAfter(whole, a, remove(session1))...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{})
		}))
	})

	t.Run("T-CAP-206", func(t *testing.T) {
		const metadata = "/redfish/v1/$metadata"
		before, after := smallRun()
		t.Run("(a) the host reads count like any GET", inBubble(func(t *testing.T) {
			b := smallTree(t, busyWith(hosts, 1, 500), busyWith("/redfish", 0, 500))
			r := errorRunOf(t, b, 2)
			clean(t, driven(t, r, b))
			want := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get(hosts), get("/redfish"), rootAgain}
			for _, p := range append(slices.Clone(seedPaths[1:]), hosts, enclosures, host1) {
				want = append(want, get(p))
			}
			onlyRequests(t, b, append(want, get(coll), remove(session1))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Errors: 1})
		}))
		t.Run("(f) the start snapshot counts like any GET", inBubble(func(t *testing.T) {
			b := smallTree(t, busyWith(coll, 1, 500), busyWith(hosts, 1, 500))
			r := errorRunOf(t, b, 2)
			clean(t, driven(t, r, b))
			want := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get(hosts), rootAgain}
			for _, p := range append(slices.Clone(seedPaths), hosts, enclosures, host1) {
				want = append(want, get(p))
			}
			onlyRequests(t, b, append(want, get(coll), remove(session1))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Errors: 1})
		}))
		checkFails := []stubbmc.Rule{busyWith("/redfish", 0, 500), busy(metadata, 1), busyWith(metadata, 2, 500),
			busyWith("/redfish/v1/", 2, 500), at(odataPath, "{}")}
		for _, tc := range []struct {
			name   string
			run    int
			more   []stubbmc.Req
			waits  []time.Duration
			guards capdir.Guards
		}{
			{"(b) a failed check neither counts nor starts the run over", 3, nil, []time.Duration{base, 2 * base},
				capdir.Guards{Backoff: 2}},
			{"(c) so the answer after it completes a run of two", 2, []stubbmc.Req{rootAgain},
				[]time.Duration{base, 2 * base, 4 * base}, capdir.Guards{Backoff: 3, Errors: 1}},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := smallTree(t, checkFails...)
				r := errorRunOf(t, b, tc.run)
				clean(t, driven(t, r, b))
				want := insertAfter(slices.Concat(before, after), metadata, slices.Concat([]stubbmc.Req{rootAgain, rootAgain,
					get(metadata)}, tc.more)...)
				onlyRequests(t, b, want...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), tc.waits...)
				guardsAre(t, readOut(t, r.Out), tc.guards)
			}))
		}

		probed := []stubbmc.Req{get("/redfish/v1/Systems?$select=Id"), get("/redfish/v1/Systems?$top=1&$skip=1"),
			get(procs10 + "?only"), get(absent), get(chassis + "/TytoProbeAbsent"), get("/redfish/v1/Systems"),
			get("/redfish/v1/Systems"), get("/redfish/v1/"), get("/redfish/v1/"), get(c1Sensors + expand1),
			get(linkPorts + expand2), get(gpu1 + expand3)}
		crawled := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), get(sys10), get(sys1)}
		for _, p := range append(slices.Clone(seedPaths), gpuCrawl...) {
			crawled = append(crawled, get(p))
		}
		endOfRun := []stubbmc.Req{get(sys10), get(sys1), get(coll), remove(session1)}
		for _, tc := range []struct {
			name   string
			status int
			more   []stubbmc.Req
			guards capdir.Guards
		}{
			{"(d) a probe counts like any GET, and its firing reads the own session before the next", 500,
				[]stubbmc.Req{rootAgain, get(session1)}, capdir.Guards{Backoff: 1, Errors: 1}},
			{"(e) a probe's 404 starts the run over", 404, nil, capdir.Guards{}},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				selectID := answer("GET", "/redfish/v1/Systems", 0, tc.status, empty, "")
				selectID.Match.Query = "$select=Id"
				b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0", busyWith(gpu2+"/Ports", 0, 500), selectID)
				r := errorRunOf(t, b, 2)
				r.Probes = true
				clean(t, driven(t, r, b))
				onlyRequests(t, b, slices.Concat(crawled, probed[:1], tc.more, probed[1:], endOfRun)...)
				d := readOut(t, r.Out)
				if tc.more != nil {
					if l := linesOf(d, "GET", session1); len(l) != 1 || l[0].Phase != "session" {
						t.Errorf("the own session's lines %+v, want one in phase session", l)
					}
				}
				guardsAre(t, d, tc.guards)
			}))
		}
		t.Run("(g) the own-session read counts like any GET", inBubble(func(t *testing.T) {
			selectID := busy("/redfish/v1/Systems", 0)
			selectID.Match.Query = "$select=Id"
			topSkip := busyWith("/redfish/v1/Systems", 0, 500)
			topSkip.Match.Query = "$top=1&$skip=1"
			b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0", selectID, topSkip, busyWith(session1, 1, 500))
			r := errorRunOf(t, b, 2)
			r.Probes = true
			clean(t, driven(t, r, b))
			own := []stubbmc.Req{rootAgain, get(session1)}
			onlyRequests(t, b, slices.Concat(crawled, probed[:1], own, probed[1:2], own, probed[2:], endOfRun)...)
			d := readOut(t, r.Out)
			statusesAre(t, d, session1, 500, 200)
			guardsAre(t, d, capdir.Guards{Backoff: 2, Errors: 1})
		}))
		t.Run("(m) a firing on the own-session read is followed by the next probe directly", inBubble(func(t *testing.T) {
			selectID := busy("/redfish/v1/Systems", 0)
			selectID.Match.Query = "$select=Id"
			b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0", selectID, busyWith(session1, 1, 500))
			r := errorRunOf(t, b, 1)
			r.Probes = true
			clean(t, driven(t, r, b))
			onlyRequests(t, b, slices.Concat(crawled, probed[:1], []stubbmc.Req{rootAgain, get(session1), rootAgain},
				probed[1:], endOfRun)...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 2, Errors: 1})
		}))

		t.Run("(l) a probe's 401 neither counts nor starts the run over", inBubble(func(t *testing.T) {
			b := smallTree(t, busyWith(enclosures+"/TytoProbeAbsent", 0, 500), busyWith("/redfish/v1/", 2, 500))
			r := errorRunOf(t, b, 2)
			r.Probes = true
			clean(t, driven(t, r, b))
			before, after := smallRun()
			onlyRequests(t, b, slices.Concat(before, smallSent[:6], []stubbmc.Req{rootAgain, get(session1)}, smallSent[6:],
				after)...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Errors: 1})
		}))

		// Every check fails and one stops the run, which no answer the stop came with may outlast.
		snapshot := `{"@odata.id":"` + coll + `","Members":[],"Oem":"half of this body is never sent"}`
		systems := `{"@odata.id":"` + hosts + `","Members":[],"Oem":"half of this body is never sent"}`
		cutAt := func(r stubbmc.Rule) stubbmc.Rule {
			r.Fault = stubbmc.FaultResetMidBody
			return r
		}
		slowBody := jsonAnswer("GET", coll, 1, snapshot)
		slowBody.Respond.Trickle = &stubbmc.Trickle{Bytes: 1, Every: time.Hour}
		upTo := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll)}
		for _, tc := range []struct {
			name string
			rule stubbmc.Rule
			want []stubbmc.Req
		}{
			{"(h) a stop on the start snapshot's cut 200 ends the run", cutAt(jsonAnswer("GET", coll, 1, snapshot)),
				slices.Concat(upTo, []stubbmc.Req{rootAgain, remove(session1)})},
			{"(i) a stop on the Systems read's cut 200 ends the run", cutAt(jsonAnswer("GET", hosts, 1, systems)),
				slices.Concat(upTo, []stubbmc.Req{get(hosts), rootAgain, remove(session1)})},
			{"(j) a stop on the end snapshot's cut 200 ends the run", cutAt(jsonAnswer("GET", coll, 2, snapshot)),
				slices.Concat(before, after[:2], []stubbmc.Req{rootAgain, remove(session1)})},
			{"(k) a stop on the start snapshot's 200 whose body times out ends the run", slowBody,
				slices.Concat(upTo, []stubbmc.Req{rootAgain, remove(session1)})},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := smallTree(t, tc.rule, busy("/redfish/v1/", 2))
				r := errorRunOf(t, b, 1)
				r.Limits.HealthFails, r.Limits.Retries = 1, 0
				ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
				onlyRequests(t, b, tc.want...)
			}))
		}
	})
}
