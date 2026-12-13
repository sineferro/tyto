// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture/capturetest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// unsendable is what the stub refuses to put in a header.
func unsendable(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f })
}

// What a scripted answer is: a target's attempt or a check of the root.
const (
	answerOK = iota
	answer503
	answer503After
	answer429After
	answerReset
	answerTimeout
	answer404
	answerSlow
	attemptKinds
)

const (
	checkOK = iota
	check204
	check500After
	check503After
	checkSlow
	check401
	checkKinds
)

// loadRun is the run data describes: its thresholds, up to four crawl targets each with its first four
// attempts scripted, and the first eight checks of the root.
type loadRun struct {
	interval, base, ceiling, maxUnhealthy, maxRuntime time.Duration
	retries, healthFails                              int
	attempts                                          map[string][]int
	targets                                           []string
	checks                                            []int
}

func decodeLoad(data []byte) loadRun {
	next := func() int {
		if len(data) == 0 {
			return 0
		}
		b := data[0]
		data = data[1:]
		return int(b)
	}
	pick := func(ds ...time.Duration) time.Duration { return ds[next()%len(ds)] }
	var l loadRun
	l.interval = pick(0, time.Second, 3*time.Second)
	l.base = pick(time.Second, 2*time.Second, 5*time.Second)
	l.ceiling = max(l.base, pick(time.Second, 10*time.Second, 45*time.Second))
	l.retries, l.healthFails = next()%4, 1+next()%3
	l.maxUnhealthy = pick(10*time.Second, 40*time.Second, 5*time.Minute)
	l.maxRuntime = pick(30*time.Second, 3*time.Minute, time.Hour)
	l.attempts = map[string][]int{}
	for i := range 1 + next()%4 {
		target := fmt.Sprintf("/redfish/v1/T%d", i)
		l.targets = append(l.targets, target)
		for range 4 {
			l.attempts[target] = append(l.attempts[target], next()%attemptKinds)
		}
	}
	for range 8 {
		l.checks = append(l.checks, next()%checkKinds)
	}
	return l
}

func FuzzLoadContract(f *testing.F) {
	ok, failing := []byte{0, 0, 0, 0}, []byte{1, 1, 1, 0}
	for _, seed := range [][]byte{
		slices.Concat([]byte{0, 0, 0, 3, 2, 2, 2, 0}, ok),
		slices.Concat([]byte{0, 0, 1, 3, 2, 2, 2, 1}, failing, ok),
		slices.Concat([]byte{1, 1, 2, 2, 2, 2, 2, 2}, []byte{2, 3, 2, 0, 5, 7, 0, 0, 4, 4, 6, 0}),
		slices.Concat([]byte{2, 0, 2, 3, 1, 2, 2, 0}, []byte{1, 1, 1, 1}, []byte{2, 3, 5, 0}),
		slices.Concat([]byte{0, 1, 1, 0, 0, 0, 2, 0}, []byte{5, 5, 5, 5}),
		slices.Concat([]byte{0, 2, 2, 1, 2, 2, 0, 3}, []byte{7, 7, 7, 7, 7, 7, 7, 7, 1, 0, 0, 0, 0, 7, 7, 7}),
	} {
		f.Add(seed, "120")
		f.Add(seed, epoch.Add(90*time.Second).Format(http.TimeFormat))
	}
	f.Fuzz(func(t *testing.T, data []byte, retryAfter string) {
		inBubble(func(t *testing.T) {
			if unsendable(retryAfter) {
				t.Skip("a header the stub cannot send")
			}
			const limit = 47 * time.Second
			l := decodeLoad(data)
			empty := []wire.Header{{Name: "Content-Length", Value: "0"}}
			rootBody := rootLinking(l.targets...)
			rules := []stubbmc.Rule{nth(at("/redfish/v1/", rootBody), 1)}
			for _, target := range l.targets {
				for i, kind := range l.attempts[target] {
					rules = append(rules, []stubbmc.Rule{
						answerOK:       nth(at(target, odata(target)), i+1),
						answer503:      busy(target, i+1),
						answer503After: busy(target, i+1, retryAfter),
						answer429After: busyWith(target, i+1, 429, retryAfter),
						answerReset:    fault("GET", target, i+1, stubbmc.FaultReset),
						answerTimeout:  nth(delayed(at(target, odata(target)), 2*limit), i+1),
						answer404:      answer("GET", target, i+1, 404, empty, ""),
						answerSlow:     nth(delayed(at(target, odata(target)), 3*time.Second), i+1),
					}[kind])
				}
			}
			for i, kind := range l.checks {
				rules = append(rules, []stubbmc.Rule{
					checkOK:       nth(at("/redfish/v1/", rootBody), i+2),
					check204:      answer("GET", "/redfish/v1/", i+2, 204, empty, ""),
					check500After: busyWith("/redfish/v1/", i+2, 500, retryAfter),
					check503After: busy("/redfish/v1/", i+2, retryAfter),
					checkSlow:     nth(delayed(at("/redfish/v1/", rootBody), 2*time.Second), i+2),
					check401:      answer("GET", "/redfish/v1/", i+2, 401, empty, ""),
				}[kind])
			}
			rules = append(rules, at("/redfish/v1/", rootBody))
			for _, target := range l.targets {
				rules = append(rules, at(target, odata(target)))
			}
			b := serveTree(t, rules...)
			r, _ := newRun(t, b)
			r.Limits.Timeout, r.Limits.Interval, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, l.interval, l.base, l.ceiling
			r.Limits.Retries, r.Limits.HealthFails, r.Limits.MaxUnhealthy = l.retries, l.healthFails, l.maxUnhealthy
			r.Limits.MaxRuntime = l.maxRuntime
			res := driven(t, r, b)
			d := readOut(t, r.Out)
			log := b.Log()

			wantExit := map[capdir.Stop]int{"complete": 0, "unhealthy": 10, "unhealthy-time": 10, "max-runtime": 10}
			if code, known := wantExit[res.sum.Stop]; res.err != nil || !known || res.sum.Exit != code {
				t.Fatalf("run = %v; want complete, or a stop of the load contract with exit 10", res)
			}
			if n := count(log, "POST", coll); n != 1 {
				t.Fatalf("the login was sent %d times", n)
			}
			last := log[len(log)-1]
			if count(log, "DELETE", session1) != 1 || last.Method != "DELETE" || last.Target != session1 {
				t.Fatalf("the run did not end with one logout: %s %s last", last.Method, last.Target)
			}

			// Each request's kind and how long the stub took over it, as scripted.
			kinds := make([]int, len(log))
			took := make([]time.Duration, len(log))
			seen := map[string]int{}
			for i, e := range log {
				kinds[i] = -1
				if e.Method != "GET" {
					continue
				}
				seen[e.Target]++
				n := seen[e.Target]
				switch {
				case e.Target == "/redfish/v1/" && n >= 2 && n-2 < len(l.checks):
					kinds[i] = l.checks[n-2]
					if kinds[i] == checkSlow {
						took[i] = 2 * time.Second
					}
				case l.attempts[e.Target] != nil && n <= len(l.attempts[e.Target]):
					kinds[i] = l.attempts[e.Target][n-1]
					took[i] = map[int]time.Duration{answerTimeout: limit, answerSlow: 3 * time.Second}[kinds[i]]
				}
			}
			failedCheck := func(i int) bool {
				return i > 0 && log[i].Target == "/redfish/v1/" &&
					slices.Contains([]int{check500After, check503After, check401}, kinds[i])
			}

			asked := capturetest.AskedWait(retryAfter, "")
			capAt, checks := epoch.Add(l.maxRuntime), 0
			for i, e := range log {
				if e.Method != "DELETE" && !e.Arrived.Before(capAt) {
					t.Fatalf("%s %s sent at %v, at or past the runtime cap", e.Method, e.Target, e.Arrived.Sub(epoch))
				}
				if i == 0 {
					continue
				}
				resend := e.Method == log[i-1].Method && e.Target == log[i-1].Target && e.ConnID != log[i-1].ConnID
				if e.Method == "DELETE" && slices.Contains([]capdir.Stop{"unhealthy", "unhealthy-time"}, d.Capture.Stop) {
					// After an unhealthy stop the logout waits the back-off alone, the interval no part of it.
					if wait := e.Arrived.Sub(log[i-1].Arrived.Add(took[i-1])); wait < l.base || wait > max(l.ceiling, asked) {
						t.Fatalf("the logout came %v after the exchange before it ended; want from %v to %v", wait, l.base,
							max(l.ceiling, asked))
					}
					continue
				}
				if gap := e.Arrived.Sub(log[i-1].Arrived); !resend && gap < l.interval {
					t.Fatalf("%s %s sent %v after the request before, under the interval %v", e.Method, e.Target, gap, l.interval)
				}
				if e.Method != "GET" || e.Target != "/redfish/v1/" {
					continue
				}
				checks++
				wait := e.Arrived.Sub(log[i-1].Arrived.Add(took[i-1]))
				if longest := max(l.ceiling, asked, l.interval); wait < l.base || wait > longest {
					t.Fatalf("check %d of the root came %v after the exchange before it ended; want from %v to %v", checks, wait,
						l.base, longest)
				}
			}
			if g := d.Capture.Guards.Backoff; g < checks || g > checks+1 {
				t.Fatalf("guards.backoff %d for %d checks of the root; every check follows a wait, and one more may be cut", g,
					checks)
			}
			for _, target := range l.targets {
				if n := len(linesOf(d, "GET", target)); n > l.retries+1 {
					t.Fatalf("%s sent %d times, more than %d retries allow", target, n, l.retries)
				} else if n == 0 && res.sum.Stop == "complete" {
					t.Fatalf("a complete run never requested %s", target)
				}
			}
			switch res.sum.Stop {
			case "max-runtime":
				if logout := log[len(log)-1].Arrived; logout.Before(capAt) {
					t.Fatalf("stopped at the runtime cap, but logged out at %v, before it", logout.Sub(epoch))
				}
			case "unhealthy":
				last := len(log) - 1
				for i := last - l.healthFails; i < last; i++ {
					if !failedCheck(i) {
						t.Fatalf("stopped unhealthy, but request %d of the last %d before the logout is no failed check", i+1,
							l.healthFails)
					}
				}
				if failedCheck(last - l.healthFails - 1) {
					t.Fatalf("stopped unhealthy after %d failed checks in a row, want %d", l.healthFails+1, l.healthFails)
				}
			}
		})(t)
	})
}
