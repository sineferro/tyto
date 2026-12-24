// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/logx"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	odataPath   = "/redfish/v1/odata"
	schemasPath = "/redfish/v1/JsonSchemas"
	registries  = "/redfish/v1/Registries"
	systemsPath = "/redfish/v1/Systems"
	busyBody    = `{"error":{"code":"Base.1.20.ServiceTemporarilyUnavailable"}}`
)

var rootAgain = get("/redfish/v1/")

type watched struct {
	b     *bmc
	done  chan result
	ended chan struct{}
}

// launchWatched starts r in the bubble. A test that fails while the run waits waits in turn for it to
// end, as a bubble whose test is over has a clock that no longer moves.
func launchWatched(t *testing.T, ctx context.Context, r *capture.Run, b *bmc) *watched {
	t.Helper()
	if !bubbled(t) {
		t.Fatal("a watched run needs a bubble")
	}
	w := &watched{b: b, done: make(chan result, 1), ended: make(chan struct{})}
	go func() {
		defer close(w.ended)
		sum, err := r.Do(ctx)
		w.done <- result{sum, err}
	}()
	t.Cleanup(func() { <-w.ended })
	return w
}

func (w *watched) finish(t *testing.T) result {
	t.Helper()
	return <-w.done
}

// reach lets the run go on until the stub's log meets stop, and then until the run waits, with the
// clock where it stood when the log met it. The log's own wait passes only once the run has ended
// without meeting stop, and nothing is left to move the clock.
func (w *watched) reach(t *testing.T, stop func([]stubbmc.Entry) bool) {
	t.Helper()
	err := w.b.WaitLog(stop, time.Duration(math.MaxInt64))
	synctest.Wait()
	select {
	case res := <-w.done:
		t.Fatalf("the run ended first: %v", res)
	default:
	}
	if err != nil {
		t.Fatal(err)
	}
}

// endsAtOnce is how the run ended with the clock where it stands.
func (w *watched) endsAtOnce(t *testing.T) result {
	t.Helper()
	synctest.Wait()
	select {
	case res := <-w.done:
		return res
	default:
		t.Fatal("the run waits on the clock")
	}
	return result{}
}

func anyTime([]stubbmc.Entry) bool { return true }

func sentCount(n int) func([]stubbmc.Entry) bool {
	return func(log []stubbmc.Entry) bool { return len(log) == n }
}

// driven runs r to its end in the bubble, the clock moving as the run and the stub wait on it.
func driven(t *testing.T, r *capture.Run, b *bmc) result {
	t.Helper()
	if !bubbled(t) || b.clk != nil {
		t.Fatal("a driven run needs a bubble on its own clock")
	}
	sum, err := r.Do(t.Context())
	return result{sum, err}
}

// backingOff is a run against a BMC answering the rules given, backing off from base to ceiling.
func backingOff(t *testing.T, base, ceiling time.Duration, rules ...stubbmc.Rule) (*bmc, *capture.Run) {
	t.Helper()
	b := serve(t, addRules(rules...))
	r, _ := newRun(t, b)
	r.Limits.BackoffBase, r.Limits.BackoffCap = base, ceiling
	return b, r
}

func guardsAre(t *testing.T, d *capdir.Dir, want capdir.Guards) {
	t.Helper()
	if d.Capture.Guards != want {
		t.Errorf("capture.json guards %+v, want %+v", d.Capture.Guards, want)
	}
}

func nth(r stubbmc.Rule, ordinal int) stubbmc.Rule {
	r.Match.Ordinal = ordinal
	return r
}

func busy(path string, ordinal int, retryAfter ...string) stubbmc.Rule {
	return busyWith(path, ordinal, 503, retryAfter...)
}

func busyWith(path string, ordinal, status int, retryAfter ...string) stubbmc.Rule {
	headers := make([]wire.Header, len(retryAfter))
	for i, v := range retryAfter {
		headers[i] = wire.Header{Name: "Retry-After", Value: v}
	}
	return busyHeaders(path, ordinal, status, headers...)
}

func busyHeaders(path string, ordinal, status int, headers ...wire.Header) stubbmc.Rule {
	headers = slices.Concat([]wire.Header{{Name: "Content-Type", Value: "application/json"}}, headers,
		[]wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(busyBody))}})
	return answer("GET", path, ordinal, status, headers, busyBody)
}

func insertAfter(want []stubbmc.Req, path string, more ...stubbmc.Req) []stubbmc.Req {
	i := slices.Index(want, get(path))
	return slices.Concat(want[:i+1], more, want[i+1:])
}

func insertAfterLast(want []stubbmc.Req, path string, more ...stubbmc.Req) []stubbmc.Req {
	i := len(want) - 1
	for want[i] != get(path) {
		i--
	}
	return slices.Concat(want[:i+1], more, want[i+1:])
}

func cutAfter(want []stubbmc.Req, path string, more ...stubbmc.Req) []stubbmc.Req {
	return slices.Concat(want[:slices.Index(want, get(path))+1], more)
}

func sessionRunWith(path string, more ...stubbmc.Req) []stubbmc.Req {
	return insertAfter(reqs(wholeRun(session1)), path, more...)
}

func linesOf(d *capdir.Dir, method, url string) []capdir.Request {
	var out []capdir.Request
	for _, r := range d.Requests {
		if r.Method == method && r.URL == url {
			out = append(out, r)
		}
	}
	return out
}

func statusesAre(t *testing.T, d *capdir.Dir, url string, want ...int) []capdir.Request {
	t.Helper()
	lines := linesOf(d, "GET", url)
	var got []int
	for _, l := range lines {
		got = append(got, l.Status)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s has lines with statuses %v, want %v", url, got, want)
	}
	return lines
}

func rootChecks(t *testing.T, b *bmc, d *capdir.Dir) int {
	t.Helper()
	n := 0
	for i, e := range b.Log() {
		if i == 0 || e.Method != "GET" || e.Target != "/redfish/v1/" {
			continue
		}
		n++
		for _, name := range []string{"X-Auth-Token", "Authorization"} {
			if _, ok := header(e, name); ok {
				t.Errorf("request %d, a check of the root, carries %s", i+1, name)
			}
		}
	}
	lines := linesOf(d, "GET", "/redfish/v1/")
	if len(lines) != n+1 {
		t.Fatalf("requests.jsonl has %d lines for the root, want %d", len(lines), n+1)
	}
	for _, l := range lines[1:] {
		if l.Phase != "health" || l.From != "" {
			t.Errorf("line %d, a check of the root, has phase %q and from %q; want health and empty", l.Seq, l.Phase, l.From)
		}
	}
	return n
}

// arrival is when the stub saw the nth GET of target.
func arrival(t *testing.T, log []stubbmc.Entry, n int, target string) time.Time {
	t.Helper()
	return nthArrival(t, log, n, "GET", target)
}

func gaps(log []stubbmc.Entry) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(log); i++ {
		out = append(out, log[i].Arrived.Sub(log[i-1].Arrived))
	}
	return out
}

// With every failing exchange instant, each gap is the wait before the check.
func rootGaps(log []stubbmc.Entry) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(log); i++ {
		if log[i].Method == "GET" && log[i].Target == "/redfish/v1/" {
			out = append(out, log[i].Arrived.Sub(log[i-1].Arrived))
		}
	}
	return out
}

func gapsAre(t *testing.T, what string, got []time.Duration, want ...time.Duration) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func repeated[T any](v T, n int) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestOneRequestAtATime(t *testing.T) {
	t.Run("T-CAP-010", inBubble(func(t *testing.T) {
		const hold = 2 * time.Second
		b := serveMockup(t, func(sc *stubbmc.Script) { sc.TreeDelay = []stubbmc.DelayFrom{{From: 0, Delay: hold}} })
		r, _ := newRun(t, b)
		clean(t, driven(t, r, b))
		if err := stubbmc.MaxConcurrent(b.Events(), 1); err != nil {
			t.Error(err)
		}
		log, lines := b.Log(), readOut(t, r.Out).Requests
		if len(lines) != len(log) {
			t.Fatalf("requests.jsonl has %d lines for the stub's %d requests", len(lines), len(log))
		}
		held := 0
		for i := 1; i < len(log); i++ {
			took := time.Duration(lines[i-1].Timing.Total) * time.Millisecond
			if took == hold {
				held++
			}
			if log[i].Arrived.Before(log[i-1].Arrived.Add(took)) {
				t.Errorf("request %d, %s %s, arrived while request %d was open", i+1, log[i].Method, log[i].Target, i)
			}
		}
		if held == 0 {
			t.Fatal("the stub held no answer back")
		}
	}))
}

func TestPacing(t *testing.T) {
	t.Run("T-CAP-011", func(t *testing.T) {
		const interval = 7 * time.Second
		empty := []wire.Header{{Name: "Content-Length", Value: "0"}}

		t.Run("each request waits the interval after the last, the re-login, the check and the logout too",
			inBubble(func(t *testing.T) {
				b := serve(t, addRules(answer("GET", systemsPath, 1, 401, empty, ""), busy(odataPath, 1)))
				r, _ := newRun(t, b)
				// A base under the interval leaves the interval to hold the check back.
				r.Limits.Interval, r.Limits.BackoffBase, r.Limits.BackoffCap = interval, 3*time.Second, 90*time.Second
				clean(t, driven(t, r, b))
				want := reqs(wholeRun(coll + "/2"))
				want = insertAfter(want, systemsPath, post(coll), remove(session1), get(systemsPath))
				want = insertAfter(want, odataPath, rootAgain, get(odataPath))
				onlyRequests(t, b, want...)
				gapsAre(t, "gaps between requests", gaps(b.Log()), repeated(interval, len(want)-1)...)
			}))

		t.Run("each wait is on the run's clock", inStepped(func(t *testing.T) {
			// The run's clock moves only when stepped, so a wait on any other clock would end with no gap.
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval = interval
			w := launchWatched(t, t.Context(), r, b)
			for range 2 * len(wholeRun(session1)) {
				synctest.Wait()
				select {
				case res := <-w.done:
					clean(t, res)
					onlyRequests(t, b, reqs(wholeRun(session1))...)
					gapsAre(t, "gaps between requests", gaps(b.Log()), repeated(interval, len(b.Log())-1)...)
					return
				default:
				}
				b.clk.Advance(interval)
			}
			t.Fatal("the run did not end as its clock was stepped")
		}))

		t.Run("a signal ends the wait", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval = 50 * time.Minute
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			w.reach(t, anyTime)
			cancel()
			ended(t, w.finish(t), r.Out.Path, 10, "signal")
			onlyRequests(t, b, get("/redfish/v1/"))
			if end := captured(t, r.Out.Path).End; !end.Equal(epoch) {
				t.Errorf("capture.json end %v, want %v: the clock never moved", end, epoch)
			}
		}))

		// The stop comes in the wait before the Systems collection, due at 30 s: the logout keeps it.
		loggedOutAt := func(t *testing.T, b *bmc, out string) {
			t.Helper()
			onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), remove(session1))
			if at := arrival(t, b.Log(), 1, "/redfish/v1/").Add(30 * time.Second); !b.Log()[3].Arrived.Equal(at) {
				t.Errorf("the logout arrived at %v, want %v", b.Log()[3].Arrived, at)
			}
			loggedOut(t, b, out)
		}
		t.Run("the logout's wait outlasts a signal", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval = 10 * time.Second
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			w.reach(t, sentCount(3))
			cancel()
			ended(t, w.finish(t), r.Out.Path, 10, "signal")
			loggedOutAt(t, b, r.Out.Path)
		}))
		t.Run("a second signal ends the logout's wait, and the logout with it", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval = 10 * time.Second
			abandon := make(chan struct{})
			r.Abandon = abandon
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			w.reach(t, sentCount(3))
			cancel()
			close(abandon)
			// The clock stays put, so nothing but the abandon can end the logout's wait.
			res := w.endsAtOnce(t)
			ended(t, res, r.Out.Path, 10, "signal")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll))
			if c := captured(t, r.Out.Path); c.Logout != "failed" || res.sum.Logout == nil {
				t.Errorf("capture.json logout %q, Do's logout error %v; want failed, and an error", c.Logout, res.sum.Logout)
			}
		}))
		t.Run("the logout's wait outlasts the runtime cap", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.MaxRuntime = 10*time.Second, 25*time.Second
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			loggedOutAt(t, b, r.Out.Path)
		}))
	})
}

func TestTimeout(t *testing.T) {
	t.Run("T-CAP-012", func(t *testing.T) {
		const limit, base = 47 * time.Second, 5 * time.Second

		t.Run("a stalled request is abandoned at the timeout, recorded, and backed off", inBubble(func(t *testing.T) {
			b := serve(t, addRules(fault("GET", odataPath, 1, stubbmc.FaultHang)))
			r, _ := newRun(t, b)
			r.Limits.Timeout, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, base, 90*time.Second
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, get(odataPath))...)
			d := readOut(t, r.Out)
			stalled := statusesAre(t, d, odataPath, 0, 200)[0]
			if stalled.Error != "timeout" || stalled.Timing.Total != int(limit.Milliseconds()) {
				t.Errorf("the stalled line has error %q after %d ms, want timeout after %d", stalled.Error,
					stalled.Timing.Total, limit.Milliseconds())
			}
			if at, want := arrival(t, b.Log(), 2, "/redfish/v1/"), epoch.Add(limit+base); !at.Equal(want) {
				t.Errorf("the check of the root arrived at %v, want %v", at, want)
			}
			guardsAre(t, d, capdir.Guards{Backoff: 1})
		}))

		t.Run("a body stalled past the timeout is a failure too", inBubble(func(t *testing.T) {
			trickled := jsonAnswer("GET", odataPath, 1, "{}")
			trickled.Respond.Trickle = &stubbmc.Trickle{Bytes: 1, Every: 2 * limit}
			b := serve(t, addRules(trickled))
			r, _ := newRun(t, b)
			r.Limits.Timeout, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, base, 90*time.Second
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, get(odataPath))...)
			d := readOut(t, r.Out)
			if cut := statusesAre(t, d, odataPath, 200, 200)[0]; cut.Error != "timeout" {
				t.Errorf("the stalled body's line has error %q, want timeout", cut.Error)
			}
			if at, want := arrival(t, b.Log(), 2, "/redfish/v1/"), epoch.Add(limit+base); !at.Equal(want) {
				t.Errorf("the check of the root arrived at %v, want %v", at, want)
			}
			guardsAre(t, d, capdir.Guards{Backoff: 1})
		}))

		t.Run("an answer just inside the timeout is no failure", inBubble(func(t *testing.T) {
			b := serve(t, addRules(delayed(jsonAnswer("GET", odataPath, 1, "{}"), limit-time.Millisecond)))
			r, _ := newRun(t, b)
			r.Limits.Timeout, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, base, 90*time.Second
			clean(t, driven(t, r, b))
			onlyRequests(t, b, reqs(wholeRun(session1))...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{})
		}))
	})

	t.Run("T-CAP-207", func(t *testing.T) {
		const a, bb, limit = "/redfish/v1/A", "/redfish/v1/B", 47 * time.Second
		const stall, unavailable, ok, slowBody = "stall", "503", "200", "slow body"
		for _, tc := range []struct {
			name           string
			retries, sends int
			answers        []string // A's, by ordinal; the last stands for every later one
		}{
			{"(a) a second timeout ends the retries", 3, 2, []string{stall}},
			{"(b) a timeout after two 503s is retried once more", 3, 4, []string{unavailable, unavailable, stall, ok}},
			{"(c) a timeout after a timeout ends them, though retries are left", 3, 3, []string{unavailable, stall, stall, ok}},
			{"(d) a 503 between leaves one timeout", 3, 3, []string{stall, unavailable, ok}},
			{"(e) the timeouts need not be in a row", 3, 3, []string{stall, unavailable, stall, ok}},
			{"(f) --retries 1 is two sends", 1, 2, []string{stall}},
			{"(g) --retries 0 is one send", 0, 1, []string{stall}},
			{"(h) a body stalled past the timeout times out", 3, 2, []string{slowBody}},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				answerTo := func(i int) string { return tc.answers[min(i, len(tc.answers)-1)] }
				rules := []stubbmc.Rule{at("/redfish/v1/", rootLinking(a, bb))}
				for i := range tc.answers {
					ordinal := i + 1
					if i == len(tc.answers)-1 {
						ordinal = 0
					}
					slow := jsonAnswer("GET", a, ordinal, `"xx"`)
					slow.Respond.Trickle = &stubbmc.Trickle{Bytes: 1, Every: 2 * limit}
					rules = append(rules, map[string]stubbmc.Rule{stall: fault("GET", a, ordinal, stubbmc.FaultHang),
						unavailable: busy(a, ordinal), ok: nth(at(a, "{}"), ordinal), slowBody: slow}[answerTo(i)])
				}
				b := serveTree(t, append(rules, at(bb, "{}"))...)
				r, _ := newRun(t, b)
				r.Limits.Timeout, r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, tc.retries, 5*time.Second,
					90*time.Second
				clean(t, driven(t, r, b))
				// Every attempt but a 200 fails, and is followed by its wait and check.
				var crawled []string
				failed := 0
				for i := range tc.sends {
					if crawled = append(crawled, a); answerTo(i) != ok {
						crawled, failed = append(crawled, "/redfish/v1/"), failed+1
					}
				}
				onlyRequests(t, b, sessionRun(append(crawled, bb)...)...)
				d := readOut(t, r.Out)
				lines := linesOf(d, "GET", a)
				if len(lines) != tc.sends {
					t.Fatalf("A has %d lines, want one for each of its %d sends", len(lines), tc.sends)
				}
				for i, l := range lines {
					if kind := answerTo(i); (kind == stall || kind == slowBody) != (l.Error == "timeout") {
						t.Errorf("A's line %d, answered %s, has error %q", i+1, kind, l.Error)
					}
				}
				if answerTo(tc.sends-1) == ok {
					hasLinks(t, d, linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""))
				}
				guardsAre(t, d, capdir.Guards{Backoff: failed})
			}))
		}

		limited := func(r *capture.Run) {
			r.Limits.Timeout, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, 5*time.Second, 90*time.Second
		}
		t.Run("(i) timeouts count per request", inBubble(func(t *testing.T) {
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)), fault("GET", a, 1, stubbmc.FaultHang),
				fault("GET", bb, 1, stubbmc.FaultHang), at(a, "{}"), at(bb, "{}"))
			r, _ := newRun(t, b)
			limited(r)
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRun(a, "/redfish/v1/", a, bb, "/redfish/v1/", bb)...)
			hasLinks(t, readOut(t, r.Out), linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""),
				linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "fetched", ""))
		}))

		t.Run("a handshake that runs out of time is a connection error, not a timeout", inBubble(func(t *testing.T) {
			// The last seed closes the connection, so A dials the second, which never finishes its handshake.
			b := serveBare(t, func(sc *stubbmc.Script) {
				sc.Connections = []stubbmc.ConnRule{{Ordinal: 2, Fault: stubbmc.ConnSilent}}
				sc.Rules = append(sc.Rules, closing(schemasPath), at("/redfish/v1/", rootLinking(a, bb)),
					fault("GET", a, 1, stubbmc.FaultHang), at(a, "{}"), at(bb, "{}"))
			})
			r, _ := newRun(t, b)
			limited(r)
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRun("/redfish/v1/", a, "/redfish/v1/", a, bb)...)
			if lines := statusesAre(t, readOut(t, r.Out), a, 0, 0, 200); lines[1].Error != "timeout" {
				t.Errorf("the stalled line has error %q, want timeout", lines[1].Error)
			}
		}))

		t.Run("(j) a resend's handshake that runs out of time is a connection error, not a timeout",
			inBubble(func(t *testing.T) {
				// The kept connection is reset once A is written, and the one its resend dials never finishes its
				// handshake.
				b := serveBare(t, func(sc *stubbmc.Script) {
					sc.Connections = []stubbmc.ConnRule{{Ordinal: 2, Fault: stubbmc.ConnSilent}}
					sc.Rules = append(sc.Rules, at("/redfish/v1/", rootLinking(a, bb)), fault("GET", a, 1, stubbmc.FaultReset),
						fault("GET", a, 2, stubbmc.FaultHang), at(a, "{}"), at(bb, "{}"))
				})
				r, _ := newRun(t, b)
				limited(r)
				clean(t, driven(t, r, b))
				onlyRequests(t, b, sessionRun(a, "/redfish/v1/", a, "/redfish/v1/", a, bb)...)
				d := readOut(t, r.Out)
				statusesAre(t, d, a, 0, 0, 200)
				hasLinks(t, d, linkFrom("/redfish/v1/", "/L0/@odata.id", a, "fetched", ""))
			}))
	})
}

func TestBackingOff(t *testing.T) {
	t.Run("T-CAP-013", func(t *testing.T) {
		const base, ceiling = 3 * time.Second, 10 * time.Second

		t.Run("waits double to the cap with a check of the root before each retry, and start over after an answer",
			inBubble(func(t *testing.T) {
				b := serve(t, addRules(busy(odataPath, 1), busy(odataPath, 2), busy(odataPath, 3), busy(schemasPath, 1),
					busy(system, 2), jsonAnswer("GET", "/redfish/v1/", 1, `{"@odata.id":"/redfish/v1/"}`),
					jsonAnswer("GET", "/redfish/v1/", 0, rootLinking("/redfish/v1/Extra"))))
				r, _ := newRun(t, b)
				r.Limits.BackoffBase, r.Limits.BackoffCap = base, ceiling
				clean(t, driven(t, r, b))
				want := sessionRunWith(odataPath, rootAgain, get(odataPath), rootAgain, get(odataPath), rootAgain, get(odataPath))
				want = insertAfter(want, schemasPath, rootAgain, get(schemasPath))
				onlyRequests(t, b, insertAfterLast(want, system, rootAgain, get(system))...)
				// The 404 that answers the schemas' retry is an answer: the system's failure starts over.
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base, ceiling, base, base)
				d := readOut(t, r.Out)
				if n := rootChecks(t, b, d); n != 5 {
					t.Errorf("%d checks of the root, want 5", n)
				}
				for _, l := range statusesAre(t, d, odataPath, 503, 503, 503, 200)[:3] {
					if body, _ := d.Body(l); string(body) != busyBody {
						t.Errorf("line %d holds %q, want the 503's body", l.Seq, body)
					}
				}
				statusesAre(t, d, schemasPath, 503, 404)
				if slices.ContainsFunc(d.Links, func(l capdir.Link) bool { return l.Raw == "/redfish/v1/Extra" }) {
					t.Error("links.jsonl holds a link read from a check of the root")
				}
				guardsAre(t, d, capdir.Guards{Backoff: 5})
			}))

		for _, tc := range []struct {
			name, path string
			phase      capdir.Phase
			from       string
			basic      bool
		}{
			{"the session collection", coll, "session", "", false},
			{"a system", system, "host", systemsPath, false},
			{"a seed under Basic auth", odataPath, "crawl", "", true},
		} {
			t.Run(tc.name+" is backed off and retried as it was", inBubble(func(t *testing.T) {
				b := serve(t, addRules(busy(tc.path, 1)))
				r, _ := newRun(t, b)
				r.Auth.Basic = tc.basic
				r.Limits.BackoffBase, r.Limits.BackoffCap = base, ceiling
				clean(t, driven(t, r, b))
				whole := reqs(wholeRun(session1))
				if tc.basic {
					whole = reqs(basicRun())
				}
				onlyRequests(t, b, insertAfter(whole, tc.path, rootAgain, get(tc.path))...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), base)
				statuses := []int{503}
				for _, q := range whole {
					if q == get(tc.path) {
						statuses = append(statuses, 200)
					}
				}
				for _, l := range statusesAre(t, readOut(t, r.Out), tc.path, statuses...) {
					if l.Phase != tc.phase || l.From != tc.from {
						t.Errorf("line %d has phase %q and from %q, want %q and %q", l.Seq, l.Phase, l.From, tc.phase, tc.from)
					}
				}
			}))
		}

		t.Run("a re-login inside a run of failures leaves the count, and its resend is backed off", inBubble(func(t *testing.T) {
			b := serve(t, addRules(busy(registries, 1), answer("GET", registries, 2, 401,
				[]wire.Header{{Name: "Content-Length", Value: "0"}}, ""), busy(registries, 3)))
			r, _ := newRun(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, base, ceiling
			clean(t, driven(t, r, b))
			onlyRequests(t, b, insertAfter(reqs(wholeRun(coll+"/2")), registries, rootAgain, get(registries), post(coll),
				remove(session1), get(registries), rootAgain, get(registries))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 2})
		}))

		cut := jsonAnswer("GET", odataPath, 2, `{"Oem":"half of this body is never sent"}`)
		cut.Fault = stubbmc.FaultResetMidBody
		for name, answered := range map[string]stubbmc.Rule{
			"a malformed answer": raw("GET", odataPath, 2, 200, "X-Odd : 1"),
			"a body cut short":   cut,
		} {
			t.Run(name+" leaves the count", inBubble(func(t *testing.T) {
				// The Registries collection follows odata, so no other answer comes between.
				b, r := backingOff(t, base, ceiling, busy(odataPath, 1), answered, busy(registries, 1))
				clean(t, driven(t, r, b))
				want := sessionRunWith(odataPath, rootAgain, get(odataPath))
				onlyRequests(t, b, insertAfter(want, registries, rootAgain, get(registries))...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base)
			}))
		}

		t.Run("a request refused unsent leaves the count", inBubble(func(t *testing.T) {
			// The Systems collection the root names cannot be sent, so it comes between two failures alone.
			b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/", 1, `{"@odata.id":"/redfish/v1/","Systems":`+
				odata("/redfish/v1/Sys tems")+`}`), busy(coll, 1), busy(coll, 2), busy("/redfish", 1)))
			r, _ := newRun(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 1, base, 90*time.Second
			clean(t, driven(t, r, b))
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base, 4*base)
			if l := linesOf(readOut(t, r.Out), "GET", "/redfish/v1/Sys tems"); len(l) != 1 || l[0].Status != 0 {
				t.Errorf("the Systems collection's lines %+v; want one, unanswered", l)
			}
		}))

		t.Run("a write error on a failure ends the run without the wait", inBubble(func(t *testing.T) {
			b, r := backingOff(t, 10*time.Minute, 10*time.Minute, delayed(busy(odataPath, 1), time.Second))
			w := launchWatched(t, t.Context(), r, b)
			held(t, b, w.done, time.Second)
			restore := unwritable(t, r.Out.Path)
			res := w.finish(t)
			restore()
			ended(t, res, r.Out.Path, 10, "write-error")
			onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, remove(session1))...)
			if log := b.Log(); !log[len(log)-1].Arrived.Equal(epoch.Add(time.Second)) {
				t.Errorf("the logout arrived at %v, want %v", log[len(log)-1].Arrived, epoch.Add(time.Second))
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{})
		}))

		t.Run("a signal ends the wait, which still counts", inBubble(func(t *testing.T) {
			b, r := backingOff(t, 10*time.Minute, 10*time.Minute, busy(odataPath, 0))
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			w.reach(t, sent("GET", odataPath))
			cancel()
			ended(t, w.finish(t), r.Out.Path, 10, "signal")
			onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, remove(session1))...)
			loggedOut(t, b, r.Out.Path)
			d := readOut(t, r.Out)
			if !d.Capture.End.Equal(epoch) {
				t.Errorf("capture.json end %v, want %v: the clock never moved", d.Capture.End, epoch)
			}
			guardsAre(t, d, capdir.Guards{Backoff: 1})
		}))
	})
}

// brokenHead answers with status and headers, then two Content-Lengths that disagree, which leaves
// the head unreadable after every field before them.
func brokenHead(path string, ordinal, status int, headers ...wire.Header) stubbmc.Rule {
	return answer("GET", path, ordinal, status, append(headers, wire.Header{Name: "Content-Length", Value: "2"},
		wire.Header{Name: "Content-Length", Value: "3"}), "{}")
}

func cutShort(r stubbmc.Rule) stubbmc.Rule {
	r.Fault = stubbmc.FaultCloseInHead
	return r
}

func raField(v string) wire.Header { return wire.Header{Name: "Retry-After", Value: v} }

func TestRetryAfter(t *testing.T) {
	t.Run("T-CAP-014", func(t *testing.T) {
		const base, ceiling = 5 * time.Second, 5 * time.Minute
		for _, tc := range []struct {
			name    string
			status  int
			headers []wire.Header
			want    time.Duration
		}{
			{"seconds", 503, []wire.Header{raField("120")}, 2 * time.Minute},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b, r := backingOff(t, base, ceiling, busyHeaders(odataPath, 1, tc.status, tc.headers...))
				clean(t, driven(t, r, b))
				onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, get(odataPath))...)
				gapsAre(t, "the wait before the check", rootGaps(b.Log()), tc.want)
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1})
			}))
		}

		t.Run("a broken check that reads 503 fails, its own setting the next wait", inBubble(func(t *testing.T) {
			b, r := backingOff(t, base, ceiling, busy(odataPath, 1), brokenHead("/redfish/v1/", 2, 503, raField("40")))
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, rootAgain, get(odataPath))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 40*time.Second)
		}))

		t.Run("a failed check's own sets the next wait, a 500's does not", inBubble(func(t *testing.T) {
			b, r := backingOff(t, base, ceiling, busy(odataPath, 1), busy("/redfish/v1/", 2, "40"),
				busyWith("/redfish/v1/", 3, 500, "90"))
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, rootAgain, rootAgain, get(odataPath))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 40*time.Second, 4*base)
		}))
	})

	const base, ceiling = 5 * time.Second, 5 * time.Minute
	imf := func(at time.Time) string { return at.Format(http.TimeFormat) }
	dated := func(v string) wire.Header { return wire.Header{Name: "Date", Value: v} }
	// The run's clock reads epoch; the answers' own clocks are years off it.
	past := epoch.AddDate(-3, 0, 0)
	later := func(at time.Time) time.Time { return at.Add(90 * time.Second) }

	t.Run("T-CAP-208", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			headers []wire.Header
			want    time.Duration
		}{
			{"(a) a date measured against the answer's Date, not the run's clock", 503,
				[]wire.Header{dated(imf(past)), raField(imf(later(past)))}, 90 * time.Second},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				// The root's answers carry a Date of their own, which no other answer's date is measured against.
				rootBody := `{"@odata.id":"/redfish/v1/"}`
				datedRoot := answer("GET", "/redfish/v1/", 0, 200, []wire.Header{
					{Name: "Content-Type", Value: "application/json"}, dated(imf(epoch)),
					{Name: "Content-Length", Value: strconv.Itoa(len(rootBody))}}, rootBody)
				b := serve(t, addRules(busyHeaders(odataPath, 1, tc.status, tc.headers...), datedRoot))
				r, _ := newRun(t, b)
				r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxUnhealthy = base, ceiling, 10*time.Minute
				clean(t, driven(t, r, b))
				onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, get(odataPath))...)
				gapsAre(t, "the wait before the check", rootGaps(b.Log()), tc.want)
			}))
		}
	})

	whole := reqs(wholeRun(session1))
	lastGap := func(b *bmc) time.Duration {
		log := b.Log()
		return log[len(log)-1].Arrived.Sub(log[len(log)-2].Arrived)
	}
	t.Run("T-CAP-209", func(t *testing.T) {
		long := func(r *capture.Run) { r.Limits.MaxUnhealthy = 20 * time.Minute }
		asking := func(v string) []stubbmc.Rule { return []stubbmc.Rule{busy(odataPath, 1, v)} }
		stopped := cutAfter(whole, odataPath, remove(session1))
		for _, tc := range []struct {
			name    string
			rules   []stubbmc.Rule
			edit    func(*capture.Run)
			stop    capdir.Stop
			want    []stubbmc.Req
			waits   []time.Duration // before each check of a complete run, or before the logout of a stopped one
			backoff int
		}{
			{"(b) not taken past the unhealthy budget; the logout's wait capped", asking("900"),
				func(r *capture.Run) { r.Limits.MaxUnhealthy = 10 * time.Minute }, "unhealthy-time", stopped,
				[]time.Duration{ceiling}, 1},
			{"(e) taken in full with no slot left for the check", asking("900"), func(r *capture.Run) {
				long(r)
				r.Limits.MaxRequests = slices.Index(whole, get(odataPath)) + 1
			}, "max-requests", stopped, []time.Duration{15 * time.Minute}, 1},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b, r := backingOff(t, base, ceiling, tc.rules...)
				tc.edit(r)
				res := driven(t, r, b)
				if tc.stop == "complete" {
					clean(t, res)
				} else {
					ended(t, res, r.Out.Path, 10, tc.stop)
				}
				onlyRequests(t, b, tc.want...)
				if tc.stop == "complete" {
					gapsAre(t, "the waits before the checks", rootGaps(b.Log()), tc.waits...)
				} else if got := lastGap(b); got != tc.waits[0] {
					t.Errorf("the logout came %v after A, want %v", got, tc.waits[0])
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: tc.backoff})
			}))
		}
	})

	t.Run("T-CAP-210", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			headers []wire.Header
			want    time.Duration
		}{
			{"(a) the logout's wait stays capped", []wire.Header{raField("900")}, ceiling},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := serve(t, addRules(busy(odataPath, 1), busyHeaders("/redfish/v1/", 2, 503, tc.headers...)))
				r, _ := newRun(t, b)
				r.Limits.HealthFails, r.Limits.BackoffBase, r.Limits.BackoffCap = 1, base, ceiling
				r.Limits.MaxUnhealthy = ceiling + 16*time.Minute
				ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
				onlyRequests(t, b, cutAfter(whole, odataPath, rootAgain, remove(session1))...)
				if got := lastGap(b); got != tc.want {
					t.Errorf("the logout came %v after the check, want %v", got, tc.want)
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 2})
			}))
		}
	})
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// misbehaving listens for connections, handing each to serve, until the test ends. Its dial reaches
// it from any address.
func misbehaving(t *testing.T, serve func(net.Conn)) dialFunc {
	t.Helper()
	var p stubbmc.Pipes
	ln, err := p.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				serve(c)
			})
		}
	})
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return p.Dial(ctx, network, ln.Addr().String())
	}
}

// pipeBroken fails every write as one to a peer that has gone does.
type pipeBroken struct{ net.Conn }

func (pipeBroken) Write([]byte) (int, error) {
	return 0, &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}
}

func TestWhatFails(t *testing.T) {
	t.Run("T-CAP-015", func(t *testing.T) {
		const base = 5 * time.Second
		cutHead := jsonAnswer("GET", odataPath, 1, "{}")
		cutHead.Fault = stubbmc.FaultCloseInHead

		for _, tc := range []struct {
			name  string
			rules []stubbmc.Rule
			// The second connection, after the closing answer, is refused.
			refuse bool
			error  string
			want   []stubbmc.Req
		}{
			{"a 429", []stubbmc.Rule{busyWith(odataPath, 1, 429)}, false, "",
				sessionRunWith(odataPath, rootAgain, get(odataPath))},
			{"a reset", []stubbmc.Rule{closing("/redfish/v1/$metadata"), fault("GET", odataPath, 1, stubbmc.FaultReset)},
				false, "reset", sessionRunWith(odataPath, rootAgain, get(odataPath))},
			{"a head cut by a close", []stubbmc.Rule{closing("/redfish/v1/$metadata"), cutHead},
				false, "EOF", sessionRunWith(odataPath, rootAgain, get(odataPath))},
			{"a refused connection", []stubbmc.Rule{closing("/redfish/v1/$metadata")}, true, "refused",
				sessionRunWith("/redfish/v1/$metadata", rootAgain)},
		} {
			t.Run(tc.name+" backs off and checks the root", inBubble(func(t *testing.T) {
				b, r := backingOff(t, base, 90*time.Second, tc.rules...)
				if tc.refuse {
					dial, dials := r.Dial, 0
					r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						if dials++; dials == 2 {
							return new(stubbmc.Pipes).Dial(ctx, network, addr) // where nothing listens
						}
						return dial(ctx, network, addr)
					}
				}
				clean(t, driven(t, r, b))
				onlyRequests(t, b, tc.want...)
				gapsAre(t, "the wait before the check", rootGaps(b.Log()), base)
				d := readOut(t, r.Out)
				lines := linesOf(d, "GET", odataPath)
				if len(lines) != 2 || lines[0].Error != tc.error || lines[1].Status != 200 {
					t.Fatalf("odata's lines %+v; want the failure with error %q, then 200", lines, tc.error)
				}
				if n := rootChecks(t, b, d); n != 1 {
					t.Errorf("%d checks of the root, want 1", n)
				}
				guardsAre(t, d, capdir.Guards{Backoff: 1})
			}))
		}

		t.Run("any other failure to get a head backs off, checks the root, and stops the run once it lasts", func(t *testing.T) {
			to := func(serve func(net.Conn)) func(*testing.T, dialFunc) dialFunc {
				return func(t *testing.T, _ dialFunc) dialFunc { return misbehaving(t, serve) }
			}
			alerting := to(func(c net.Conn) {
				refuse := func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, errors.New("no config") }
				_ = tls.Server(c, &tls.Config{GetConfigForClient: refuse}).Handshake()
			})
			// On TCP, reading the hello first keeps the close from turning into a reset; on pipes no close does.
			hangingUp := to(func(c net.Conn) { _, _ = c.Read(make([]byte, 4096)) })
			for _, tc := range []struct {
				name, error string
				// Every connection from the second on, the failing request's, is dialled by what dial makes of
				// the stub's own dial.
				dial  func(t *testing.T, stub dialFunc) dialFunc
				conns []stubbmc.ConnRule
			}{
				{"a TLS alert in the handshake", "tls handshake failed", alerting, nil},
				{"a close in the handshake", "tls handshake failed", hangingUp, nil},
				{"an answer to the handshake that is not TLS", "tls handshake failed", nil, []stubbmc.ConnRule{
					{Ordinal: 2, Fault: stubbmc.ConnTLSFail}, {Ordinal: 3, Fault: stubbmc.ConnTLSFail},
					{Ordinal: 4, Fault: stubbmc.ConnTLSFail}, {Ordinal: 5, Fault: stubbmc.ConnTLSFail}}},
				{"a write that fails in the handshake", "tls handshake failed", func(_ *testing.T, stub dialFunc) dialFunc {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						c, err := stub(ctx, network, addr)
						if err != nil {
							return nil, err
						}
						return pipeBroken{c}, nil
					}
				}, nil},
				{"an unreachable host", "connection failed", func(*testing.T, dialFunc) dialFunc {
					return func(_ context.Context, network, _ string) (net.Conn, error) {
						err := os.NewSyscallError("connect", syscall.EHOSTUNREACH)
						return nil, &net.OpError{Op: "dial", Net: network, Err: err}
					}
				}, nil},
			} {
				t.Run(tc.name, inBubble(func(t *testing.T) {
					b := serve(t, func(sc *stubbmc.Script) {
						sc.Connections = tc.conns
						sc.Rules = append(sc.Rules, closing("/redfish/v1/$metadata"))
					})
					r, _ := newRun(t, b)
					r.Limits.HealthFails, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, base, 90*time.Second
					var dialled []time.Time
					dial, failing := r.Dial, dialFunc(nil)
					if tc.dial != nil {
						failing = tc.dial(t, b.dial)
					}
					r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						if dialled = append(dialled, r.Clock.Now()); len(dialled) > 1 && failing != nil {
							return failing(ctx, network, addr)
						}
						return dial(ctx, network, addr)
					}
					ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
					onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), "/redfish/v1/$metadata")...)
					// The failing request, two checks after waits of base and twice that, then the logout after the
					// next back-off, four times base.
					want := []time.Time{epoch, epoch, epoch.Add(base), epoch.Add(3 * base), epoch.Add(7 * base)}
					if !slices.EqualFunc(dialled, want, time.Time.Equal) {
						t.Errorf("connections dialled at %v, want %v", dialled, want)
					}
					d := readOut(t, r.Out)
					var errs []string
					for _, l := range slices.Concat(linesOf(d, "GET", odataPath), linesOf(d, "GET", "/redfish/v1/")[1:],
						linesOf(d, "DELETE", session1)) {
						errs = append(errs, l.Error)
					}
					if !slices.Equal(errs, repeated(tc.error, 4)) {
						t.Errorf("odata's, the checks' and the logout's lines have errors %q, want four of %q", errs, tc.error)
					}
					guardsAre(t, d, capdir.Guards{Backoff: 3})
				}))
			}
		})

		t.Run("a broken head is a failure when it reads 503 or 429, its Retry-After read whole honoured", func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				rule  stubbmc.Rule
				waits []time.Duration
			}{
				{"a 503", brokenHead(odataPath, 1, 503), []time.Duration{base}},
				{"a 429", brokenHead(odataPath, 1, 429), []time.Duration{base}},
				{"a 503 with a Retry-After before the break", brokenHead(odataPath, 1, 503, raField("40")),
					[]time.Duration{40 * time.Second}},
				{"a 503 broken at its Retry-After", raw("GET", odataPath, 1, 503, "Retry-After : 40"), []time.Duration{base}},
				{"but not a 503 cut short by a close, whose Retry-After goes unread",
					cutShort(busyWith(odataPath, 1, 503, "40")), []time.Duration{base}},
				{"a 200", brokenHead(odataPath, 1, 200), nil},
				{"a 500", brokenHead(odataPath, 1, 500, raField("40")), nil},
			} {
				t.Run(tc.name, inBubble(func(t *testing.T) {
					b, r := backingOff(t, base, 90*time.Second, tc.rule)
					clean(t, driven(t, r, b))
					want, statuses := reqs(wholeRun(session1)), []int{0}
					if tc.waits != nil {
						want, statuses = sessionRunWith(odataPath, rootAgain, get(odataPath)), []int{0, 200}
					}
					onlyRequests(t, b, want...)
					gapsAre(t, "waits before the checks", rootGaps(b.Log()), tc.waits...)
					d := readOut(t, r.Out)
					statusesAre(t, d, odataPath, statuses...)
					guardsAre(t, d, capdir.Guards{Backoff: len(tc.waits)})
				}))
			}
		})

		t.Run("another status, a body cut short or over --max-body, an event stream and a malformed answer do not",
			inBubble(func(t *testing.T) {
				events := answer("GET", registries, 0, 200,
					[]wire.Header{{Name: "Content-Type", Value: "text/event-stream"}}, "data: {}\n\n")
				events.Respond.Repeat = time.Second
				cut := jsonAnswer("GET", "/redfish/v1/$metadata", 0, `{"@odata.id":"/redfish/v1/$metadata"}`)
				cut.Fault = stubbmc.FaultCloseAfterHeaders
				b := serve(t, addRules(busyWith("/redfish", 0, 500), busyWith(coll, 1, 502), busyWith(system, 1, 504),
					busyWith(system, 2, 408), cut, jsonAnswer("GET", odataPath, 0, `"`+strings.Repeat("x", 1<<20)+`"`), events,
					raw("GET", schemasPath, 0, 200, "X-Odd : 1")))
				r, _ := newRun(t, b)
				r.Limits.BackoffBase, r.Limits.BackoffCap = base, 90*time.Second
				clean(t, driven(t, r, b))
				onlyRequests(t, b, reqs(wholeRun(session1))...)
				guardsAre(t, readOut(t, r.Out), capdir.Guards{})
			}))

		empty := []wire.Header{{Name: "Content-Length", Value: "0"}}
		t.Run("a failure before the login ends the run", inBubble(func(t *testing.T) {
			b, r := backingOff(t, base, 90*time.Second, fault("GET", "/redfish/v1/", 1, stubbmc.FaultReset))
			ended(t, driven(t, r, b), r.Out.Path, 3, "unreachable")
			onlyRequests(t, b, get("/redfish/v1/"))
		}))
		for _, tc := range []struct {
			name  string
			rules []stubbmc.Rule
			code  int
			stop  capdir.Stop
			want  []stubbmc.Req
		}{
			{"the login is not retried", []stubbmc.Rule{answer("POST", coll, 1, 503, empty, "")}, 3, "unreachable",
				[]stubbmc.Req{get("/redfish/v1/"), post(coll)}},
			{"nor is a re-login", []stubbmc.Rule{answer("GET", systemsPath, 1, 401, empty, ""),
				answer("POST", coll, 2, 503, empty, "")}, 3, "unreachable",
				[]stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get(systemsPath), post(coll), remove(session1)}},
			{"the logout is not retried", []stubbmc.Rule{answer("DELETE", session1, 0, 503, empty, "")}, 12, "complete",
				reqs(wholeRun(session1))},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b, r := backingOff(t, base, 90*time.Second, tc.rules...)
				ended(t, driven(t, r, b), r.Out.Path, tc.code, tc.stop)
				onlyRequests(t, b, tc.want...)
			}))
		}
		t.Run("the old session's DELETE on a re-login is not retried", inBubble(func(t *testing.T) {
			b, r := backingOff(t, base, 90*time.Second, answer("GET", systemsPath, 1, 401, empty, ""),
				answer("DELETE", session1, 0, 503, empty, ""))
			clean(t, driven(t, r, b))
			if n := count(b.Log(), "DELETE", session1); n != 1 {
				t.Errorf("the old session's DELETE sent %d times, want once", n)
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{})
		}))
	})
}

func TestSiblings(t *testing.T) {
	t.Run("T-CAP-016", inBubble(func(t *testing.T) {
		const a, bb, cc = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb, cc)), at(a, odata(a)), busy(bb, 1), at(bb, odata(bb)),
			at(cc, odata(cc)))
		r, _ := newRun(t, b)
		r.Limits.BackoffBase, r.Limits.BackoffCap = 5*time.Second, 90*time.Second
		clean(t, driven(t, r, b))
		onlyRequests(t, b, sessionRun(a, bb, "/redfish/v1/", bb, cc)...)
		d := readOut(t, r.Out)
		lines := statusesAre(t, d, bb, 503, 200)
		for i, want := range []string{busyBody, odata(bb)} {
			if body, _ := d.Body(lines[i]); string(body) != want {
				t.Errorf("B's line %d holds %q, want %q", i+1, body, want)
			}
		}
		statusesAre(t, d, a, 200)
		statusesAre(t, d, cc, 200)
		hasLinks(t, d, linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "fetched", ""))
	}))
}

func TestRetryLimit(t *testing.T) {
	t.Run("T-CAP-017", inBubble(func(t *testing.T) {
		const a, bb, cc = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"
		const base = 2 * time.Second
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb, cc)), at(a, odata(a)), busy(bb, 0), busy(cc, 1),
			at(cc, odata(cc)))
		r, _ := newRun(t, b)
		r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, base, 90*time.Second
		clean(t, driven(t, r, b))
		onlyRequests(t, b, sessionRun(a, bb, "/redfish/v1/", bb, "/redfish/v1/", bb, "/redfish/v1/", cc, "/redfish/v1/", cc)...)
		// No GET was answered between B given up and C's failure, so the count runs on.
		gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base, 4*base, 8*base)
		d := readOut(t, r.Out)
		statusesAre(t, d, bb, 503, 503, 503)
		statusesAre(t, d, cc, 503, 200)
		hasLinks(t, d, linkFrom("/redfish/v1/", "/L1/@odata.id", bb, "fetched", ""))
		guardsAre(t, d, capdir.Guards{Backoff: 4})
	}))
}

// nthArrival is when the stub saw the nth request of method to target.
func nthArrival(t *testing.T, log []stubbmc.Entry, n int, method, target string) time.Time {
	t.Helper()
	for _, e := range log {
		if e.Method == method && e.Target == target {
			if n--; n == 0 {
				return e.Arrived
			}
		}
	}
	t.Fatalf("the stub saw fewer %s requests of %s than asked for", method, target)
	return time.Time{}
}

func TestLatencyPacing(t *testing.T) {
	const a, bb, cc, dd, ee, ff = "/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C", "/redfish/v1/D", "/redfish/v1/E",
		"/redfish/v1/F"

	t.Run("T-CAP-018", func(t *testing.T) {
		const interval = time.Second
		// A's status line comes 2.5 s after its send and C's 0.3 s after; E's head comes at once, its body over 2.5 s.
		pacedRun := func(t *testing.T, factor int) (*bmc, *capture.Run) {
			t.Helper()
			trickled := jsonAnswer("GET", ee, 0, `"x"`)
			trickled.Respond.Trickle = &stubbmc.Trickle{Bytes: 1, Every: 1250 * time.Millisecond}
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb, cc, dd, ee, ff)), delayed(at(a, "{}"), 2500*time.Millisecond),
				at(bb, "{}"), delayed(at(cc, "{}"), 300*time.Millisecond), at(dd, "{}"), trickled, at(ff, "{}"))
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.LatencyFactor = interval, factor
			return b, r
		}
		whole := sessionRun(a, bb, cc, dd, ee, ff)

		for _, tc := range []struct {
			factor         int
			afterA, afterE time.Duration
			held           int
		}{
			{1, 5 * time.Second, 5 * time.Second, 2},
		} {
			t.Run(fmt.Sprintf("factor %d", tc.factor), inBubble(func(t *testing.T) {
				b, r := pacedRun(t, tc.factor)
				clean(t, driven(t, r, b))
				onlyRequests(t, b, whole...)
				log := b.Log()
				for _, g := range []struct {
					from, to string
					want     time.Duration
				}{{a, bb, tc.afterA}, {cc, dd, interval}, {ee, ff, tc.afterE}} {
					if got := arrival(t, log, 1, g.to).Sub(arrival(t, log, 1, g.from)); got != g.want {
						t.Errorf("%s sent %v after %s, want %v", g.to, got, g.from, g.want)
					}
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: tc.held})
			}))
		}

		// Every request before A is answered at once, a second after the one before it.
		aSent := time.Duration(slices.Index(whole, get(a))) * interval
		t.Run("a signal ends the wait after A, which counts", inBubble(func(t *testing.T) {
			b, r := pacedRun(t, 1)
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			w.reach(t, sent("GET", a))
			// A's answer ends 2.5 s after its send, and the wait after it runs to 5 s.
			time.Sleep(4 * time.Second)
			synctest.Wait()
			if sent("GET", bb)(b.Log()) {
				t.Fatalf("B was sent %v after A, within the wait", arrival(t, b.Log(), 1, bb).Sub(arrival(t, b.Log(), 1, a)))
			}
			cancel()
			ended(t, w.endsAtOnce(t), r.Out.Path, 10, "signal")
			onlyRequests(t, b, cutAfter(whole, a, remove(session1))...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: 1})
		}))

		t.Run("the runtime cap ends the wait after A, which counts", inBubble(func(t *testing.T) {
			b, r := pacedRun(t, 1)
			r.Limits.MaxRuntime = aSent + 4*time.Second
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, cutAfter(whole, a, remove(session1))...)
			if log := b.Log(); !log[len(log)-1].Arrived.Equal(epoch.Add(r.Limits.MaxRuntime)) {
				t.Errorf("the logout arrived at %v, want %v", log[len(log)-1].Arrived.Sub(epoch), r.Limits.MaxRuntime)
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: 1})
		}))
	})

	t.Run("T-CAP-211", func(t *testing.T) {
		const interval = 100 * time.Millisecond
		empty := []wire.Header{{Name: "Content-Length", Value: "0"}}
		selectID := delayed(atQuery("/redfish/v1/Systems", "$select=Id", listing("/redfish/v1/Systems")), 30*time.Second)
		sessions := []stubbmc.Rule{selectID, answer("GET", chassis, 1, 401, empty, ""),
			nth(delayed(loggedIn(coll, session1), 2*time.Second), 1),
			nth(delayed(loggedIn(coll, coll+"/2"), 2*time.Second), 2),
			delayed(answer("DELETE", session1, 0, 204, nil, ""), 3*time.Second), answer("DELETE", coll+"/2", 0, 204, nil, ""),
			nth(at(coll, listing(coll, session1)), 1), nth(delayed(at(coll, listing(coll, coll+"/2")), 5*time.Second), 2)}
		rules := gpuRules("Baseboard RELAY_0", "Baseboard 0", sessions...)
		for i, rule := range rules {
			if rule.Match.Method == "GET" && rule.Match.Path == "/redfish/v1/" && rule.Match.Ordinal == 1 {
				rules[i] = delayed(rule, 2*time.Second)
			}
		}
		for _, tc := range []struct {
			factor                                   int
			login, snapshot, topSkip, resend, logout time.Duration
		}{
			{1, 4 * time.Second, 4 * time.Second, 60 * time.Second, 6 * time.Second, 5 * time.Second},
		} {
			t.Run(fmt.Sprintf("factor %d", tc.factor), inBubble(func(t *testing.T) {
				b := serveBare(t, func(sc *stubbmc.Script) {
					sc.Auth, sc.Sessions = nil, nil
					sc.Rules = append(sc.Rules, rules...)
				})
				r, _ := newRun(t, b)
				r.Probes, r.Limits.Interval, r.Limits.LatencyFactor = true, interval, tc.factor
				clean(t, driven(t, r, b))
				log := b.Log()
				for _, g := range []struct {
					what     string
					from, to time.Time
					want     time.Duration
				}{
					{"the login after the root", nthArrival(t, log, 1, "GET", "/redfish/v1/"),
						nthArrival(t, log, 1, "POST", coll), tc.login},
					{"the start snapshot after the login", nthArrival(t, log, 1, "POST", coll),
						nthArrival(t, log, 1, "GET", coll), tc.snapshot},
					{"top-skip after select-id", nthArrival(t, log, 1, "GET", "/redfish/v1/Systems?$select=Id"),
						nthArrival(t, log, 1, "GET", "/redfish/v1/Systems?$top=1&$skip=1"), tc.topSkip},
					{"the old session's DELETE after the re-login", nthArrival(t, log, 2, "POST", coll),
						nthArrival(t, log, 1, "DELETE", session1), 2 * time.Second},
					{"the resend after the old session's DELETE", nthArrival(t, log, 1, "DELETE", session1),
						nthArrival(t, log, 2, "GET", chassis), tc.resend},
					{"the logout after the end snapshot", nthArrival(t, log, 2, "GET", coll),
						nthArrival(t, log, 1, "DELETE", coll+"/2"), tc.logout},
				} {
					if got := g.to.Sub(g.from); got != g.want {
						t.Errorf("%s: %v, want %v", g.what, got, g.want)
					}
				}
			}))
		}
	})

	t.Run("T-CAP-212", func(t *testing.T) {
		const interval, base, limit = 100 * time.Millisecond, 5 * time.Second, 10 * time.Second
		stalled := fault("GET", a, 0, stubbmc.FaultHang)
		run := func(t *testing.T, edit func(*capture.Run), rules ...stubbmc.Rule) (*bmc, *capture.Run, result) {
			t.Helper()
			b := serveTree(t, slices.Concat([]stubbmc.Rule{at("/redfish/v1/", rootLinking(a, bb))}, rules,
				[]stubbmc.Rule{at(a, "{}"), at(bb, "{}")})...)
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.LatencyFactor, r.Limits.BackoffBase, r.Limits.BackoffCap = interval, 1, base,
				5*time.Minute
			r.Limits.Timeout, r.Limits.Retries = limit, 0
			if edit != nil {
				edit(r)
			}
			return b, r, driven(t, r, b)
		}
		budget := func(u time.Duration) func(*capture.Run) {
			return func(r *capture.Run) { r.Limits.MaxUnhealthy = u }
		}
		checkedAfter := func(t *testing.T, b *bmc) time.Duration {
			t.Helper()
			return arrival(t, b.Log(), 2, "/redfish/v1/").Sub(arrival(t, b.Log(), 1, a))
		}

		t.Run("a check waits for the longer of its pacing and the back-off, not their sum", inBubble(func(t *testing.T) {
			b, r, res := run(t, nil, stalled)
			clean(t, res)
			onlyRequests(t, b, sessionRun(a, "/redfish/v1/", bb)...)
			if got := checkedAfter(t, b); got != 2*limit {
				t.Errorf("the check was sent %v after A, want %v: twice A's time", got, 2*limit)
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Latency: 1})
		}))
		t.Run("the pacing before a check is judged against the unhealthy budget; the logout waits the back-off alone",
			inBubble(func(t *testing.T) {
				b, r, res := run(t, budget(8*time.Second), stalled)
				ended(t, res, r.Out.Path, 10, "unhealthy-time")
				onlyRequests(t, b, cutAfter(sessionRun(a, bb), a, remove(session1))...)
				if log := b.Log(); log[len(log)-1].Arrived.Sub(log[len(log)-2].Arrived) != limit+base {
					t.Errorf("the logout was sent %v after A, want %v: the back-off after its timeout",
						log[len(log)-1].Arrived.Sub(log[len(log)-2].Arrived), limit+base)
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1})
			}))
		t.Run("pacing outside an unhealthy span is not unhealthy time", inBubble(func(t *testing.T) {
			const slow = 30 * time.Second
			b, _, res := run(t, func(r *capture.Run) { r.Limits.MaxUnhealthy, r.Limits.Timeout = 8*time.Second, time.Minute },
				delayed(at(a, "{}"), slow), busy(bb, 0))
			clean(t, res)
			onlyRequests(t, b, sessionRun(a, bb, "/redfish/v1/")...)
			if got := arrival(t, b.Log(), 1, bb).Sub(arrival(t, b.Log(), 1, a)); got != 2*slow {
				t.Errorf("B was sent %v after A, want %v: A's time after its end", got, 2*slow)
			}
		}))
	})

	t.Run("T-CAP-216", inBubble(func(t *testing.T) {
		const base = 5 * time.Second
		root := rootLinking(a, bb)
		cutA := jsonAnswer("GET", a, 2, `{"Oem":"half of this body is never sent"}`)
		cutA.Fault = stubbmc.FaultResetMidBody
		b := serveTree(t, nth(delayed(at("/redfish/v1/", root), 3*time.Second), 2), at("/redfish/v1/", root),
			delayed(busy(a, 1), 4*time.Second), delayed(cutA, time.Second), at(bb, "{}"))
		r, _ := newRun(t, b)
		r.Limits.Interval, r.Limits.LatencyFactor, r.Limits.BackoffBase, r.Limits.BackoffCap = 100*time.Millisecond, 2, base,
			time.Minute
		r.Limits.Retries = 1
		clean(t, driven(t, r, b))
		onlyRequests(t, b, sessionRun(a, "/redfish/v1/", a, bb)...)
		log := b.Log()
		sentA, check, resent := arrival(t, log, 1, a), arrival(t, log, 2, "/redfish/v1/"), arrival(t, log, 2, a)
		for _, g := range []struct {
			what string
			got  time.Duration
			want time.Duration
		}{
			{"the check after the 503's end", check.Sub(sentA.Add(4 * time.Second)), 8 * time.Second},
			{"the resend after the check's end", resent.Sub(check.Add(3 * time.Second)), 6 * time.Second},
			{"B after the cut body's end", arrival(t, log, 1, bb).Sub(resent.Add(time.Second)), 2 * time.Second},
		} {
			if g.got != g.want {
				t.Errorf("%s: %v, want %v", g.what, g.got, g.want)
			}
		}
		guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1, Latency: 3})
	}))

	t.Run("T-CAP-217", func(t *testing.T) {
		t.Run("(c) a product too large to hold is the longest wait", inBubble(func(t *testing.T) {
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)), delayed(at(a, "{}"), time.Second), at(bb, "{}"))
			r, _ := newRun(t, b)
			r.Limits.LatencyFactor, r.Limits.MaxRuntime = math.MaxInt, time.Hour
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, cutAfter(sessionRun(a, bb), a, remove(session1))...)
			if log := b.Log(); !log[len(log)-1].Arrived.Equal(epoch.Add(time.Hour)) {
				t.Errorf("the logout arrived at %v, want the runtime cap, 1h", log[len(log)-1].Arrived.Sub(epoch))
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: 1})
		}))
	})
}

func TestUnhealthy(t *testing.T) {
	t.Run("T-CAP-019", func(t *testing.T) {
		const base = 2 * time.Second
		empty := []wire.Header{{Name: "Content-Length", Value: "0"}}

		t.Run("failed checks in a row stop the run, one with no answer and one redirected among them",
			inBubble(func(t *testing.T) {
				// The first check is on the connection the 503 left open, so its reset is sent again once.
				b := serve(t, addRules(busy(odataPath, 0), fault("GET", "/redfish/v1/", 2, stubbmc.FaultReset),
					fault("GET", "/redfish/v1/", 3, stubbmc.FaultReset),
					answer("GET", "/redfish/v1/", 4, 301, []wire.Header{{Name: "Location", Value: "/redfish/v1/x"},
						{Name: "Content-Length", Value: "0"}}, "")))
				r, _ := newRun(t, b)
				r.Limits.HealthFails, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, base, 90*time.Second
				ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
				onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, rootAgain, rootAgain, rootAgain,
					remove(session1))...)
				gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 0, 2*base)
				log := b.Log()
				gapsAre(t, "the logout's wait", gaps(log[len(log)-2:]), 4*base)
				loggedOut(t, b, r.Out.Path)
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 3})
			}))

		// The failure at odata waits base, the failed check 2*base would follow: the logout waits that.
		recovering := func(t *testing.T, edit func(*capture.Run)) (*bmc, *capture.Run) {
			t.Helper()
			b := serve(t, addRules(busy(odataPath, 0), busyWith("/redfish/v1/", 2, 500)))
			r, _ := newRun(t, b)
			r.Limits.HealthFails, r.Limits.BackoffBase, r.Limits.BackoffCap = 1, base, 90*time.Second
			r.Limits.Interval = time.Second
			if edit != nil {
				edit(r)
			}
			return b, r
		}
		checked := func(log []stubbmc.Entry) bool { return count(log, "GET", "/redfish/v1/") == 2 }

		t.Run("after an unhealthy stop the logout waits the next back-off, the runtime cap aside", inBubble(func(t *testing.T) {
			// Paced a second apart, odata goes at its index in seconds; its check base later; the cap falls between
			// the check and the end of the logout's wait.
			at := time.Duration(slices.Index(reqs(wholeRun(session1)), get(odataPath))) * time.Second
			b, r := recovering(t, func(r *capture.Run) { r.Limits.MaxRuntime = at + base + time.Second })
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			log := b.Log()
			onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, rootAgain, remove(session1))...)
			gapsAre(t, "the waits", gaps(log[len(log)-3:]), base, 2*base)
			loggedOut(t, b, r.Out.Path)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 2})
		}))

		t.Run("a first signal leaves the logout's wait; a second abandons the logout", inBubble(func(t *testing.T) {
			for _, second := range []bool{false, true} {
				b, r := recovering(t, nil)
				abandon := make(chan struct{})
				r.Abandon = abandon
				ctx, cancel := context.WithCancel(t.Context())
				w := launchWatched(t, ctx, r, b)
				w.reach(t, checked)
				cancel()
				res := result{}
				if second {
					// Once the wait is armed, a step past the pacing interval and short of the wait's end leaves the
					// abandon alone to end it.
					time.Sleep(base)
					close(abandon)
					res = w.endsAtOnce(t)
				} else {
					res = w.finish(t)
				}
				ended(t, res, r.Out.Path, 10, "unhealthy")
				log := b.Log()
				if second {
					onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, rootAgain)...)
					if c := captured(t, r.Out.Path); c.Logout != "failed" {
						t.Errorf("capture.json logout %q, want failed", c.Logout)
					}
					if l := linesOf(readOut(t, r.Out), "DELETE", session1); len(l) != 0 {
						t.Errorf("requests.jsonl holds the abandoned logout: %+v", l)
					}
					continue
				}
				gapsAre(t, "the logout's wait", gaps(log[len(log)-2:]), 2*base)
				loggedOut(t, b, r.Out.Path)
			}
		}))

		t.Run("the wait before the logout is logged as it begins, and only then", inBubble(func(t *testing.T) {
			for _, failing := range []bool{true, false} {
				var lines bytes.Buffer
				b, r := recovering(t, nil)
				if !failing {
					b = serve(t, nil)
					r, _ = newRun(t, b)
				}
				r.Log = logx.New(&lines, r.Clock, "capture", "local", "capture", nil)
				driven(t, r, b)
				var waits []string
				for _, l := range logLines(t, lines.String()) {
					if l["msg"] == "waiting before logging out" {
						waits = append(waits, fmt.Sprint(l["wait_ms"]))
					}
				}
				if want := map[bool][]string{true: {"4000"}}[failing]; !slices.Equal(waits, want) {
					t.Errorf("failing %v: logged waits %q, want %q", failing, waits, want)
				}
			}
		}))

		t.Run("under Basic auth no logout, so no wait for one", inBubble(func(t *testing.T) {
			b, r := recovering(t, func(r *capture.Run) { r.Auth.Basic = true })
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			d := readOut(t, r.Out)
			if end := b.Log()[len(b.Log())-1].Arrived; !d.Capture.End.Equal(end) {
				t.Errorf("capture.json end %v, want the last check's %v", d.Capture.End.Sub(epoch), end.Sub(epoch))
			}
			guardsAre(t, d, capdir.Guards{Backoff: 1})
		}))

		t.Run("a 2xx check whose body then times out fails", inBubble(func(t *testing.T) {
			trickled := jsonAnswer("GET", "/redfish/v1/", 2, odata("/redfish/v1/"))
			trickled.Respond.Trickle = &stubbmc.Trickle{Bytes: 1, Every: 2 * timeout}
			b, r := backingOff(t, base, 90*time.Second, busy(odataPath, 1), trickled)
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, rootAgain, get(odataPath))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, timeout+2*base)
			if check := statusesAre(t, readOut(t, r.Out), "/redfish/v1/", 200, 200, 200)[1]; check.Error != "timeout" {
				t.Errorf("the first check's line has error %q, want timeout", check.Error)
			}
		}))

		t.Run("any 2xx passes a check and starts the count over", inBubble(func(t *testing.T) {
			b := serve(t, addRules(busy(odataPath, 1), busy(odataPath, 2), answer("GET", "/redfish/v1/", 2, 500, empty, ""),
				answer("GET", "/redfish/v1/", 3, 204, empty, ""), answer("GET", "/redfish/v1/", 4, 401, empty, "")))
			r, _ := newRun(t, b)
			r.Limits.HealthFails, r.Limits.BackoffBase, r.Limits.BackoffCap = 2, base, 90*time.Second
			clean(t, driven(t, r, b))
			onlyRequests(t, b, sessionRunWith(odataPath, rootAgain, rootAgain, get(odataPath), rootAgain, rootAgain,
				get(odataPath))...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log()), base, 2*base, 4*base, 8*base)
		}))
	})
}

func TestUnhealthyTime(t *testing.T) {
	t.Run("T-CAP-020", func(t *testing.T) {
		const limit, base = 47 * time.Second, 10 * time.Second
		root := func(ordinal int) stubbmc.Rule {
			return jsonAnswer("GET", "/redfish/v1/", ordinal, odata("/redfish/v1/"))
		}
		// Three failures. /redfish times out (its 47 s not counted), its check takes 3 s, its slow
		// retry 5 s (not counted): 13 s. odata waits 10 s, fails a 2 s check, waits 20 s: 45 s in all.
		// JsonSchemas waits 10 s and fails a 2 s check, so its next wait of 20 s would reach 77 s.
		failing := addRules(delayed(jsonAnswer("GET", "/redfish", 1, "{}"), 2*limit),
			delayed(jsonAnswer("GET", "/redfish", 2, "{}"), 5*time.Second), busy(odataPath, 1), busy(schemasPath, 1),
			delayed(root(2), 3*time.Second), delayed(busyWith("/redfish/v1/", 3, 500), 2*time.Second),
			delayed(busyWith("/redfish/v1/", 5, 500), 2*time.Second))
		// An interval under every wait adds unhealthy time nowhere; it only paces each retry after its check.
		unhealthy := func(r *capture.Run, max time.Duration) {
			r.Limits.Timeout, r.Limits.MaxUnhealthy, r.Limits.BackoffBase, r.Limits.BackoffCap = limit, max, base, 90*time.Second
			r.Limits.Interval = time.Second
		}
		want := sessionRunWith("/redfish", rootAgain, get("/redfish"))
		want = insertAfter(want, odataPath, rootAgain, rootAgain, get(odataPath))

		t.Run("a wait that would reach the limit is not taken", inBubble(func(t *testing.T) {
			b := serve(t, failing)
			r, _ := newRun(t, b)
			unhealthy(r, 77*time.Second)
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy-time")
			onlyRequests(t, b, cutAfter(want, schemasPath, rootAgain, remove(session1))...)
			log := b.Log()
			gapsAre(t, "the logout's wait, the one not taken", gaps(log[len(log)-2:]), 2*base+2*time.Second)
			loggedOut(t, b, r.Out.Path)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 5})
		}))

		t.Run("one that stays under it is taken", inBubble(func(t *testing.T) {
			b := serve(t, failing)
			r, _ := newRun(t, b)
			unhealthy(r, 77*time.Second+time.Millisecond)
			clean(t, driven(t, r, b))
			onlyRequests(t, b, insertAfter(want, schemasPath, rootAgain, rootAgain, get(schemasPath))...)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 5})
		}))
	})
}

func TestCaps(t *testing.T) {
	t.Run("T-CAP-021", func(t *testing.T) {
		unfetched := func(t *testing.T, d *capdir.Dir) {
			t.Helper()
			if !slices.ContainsFunc(d.Links, func(l capdir.Link) bool { return l.Action == "unfetched" }) {
				t.Error("links.jsonl marks no link unfetched")
			}
		}

		t.Run("a request cap below the tree's size leaves links unfetched", func(t *testing.T) {
			b := serveMockup(t, nil)
			r, _ := newRun(t, b)
			r.Limits.MaxRequests = 20
			ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
			unfetched(t, readOut(t, r.Out))
		})

		t.Run("the runtime cap ends a wait for the interval", inBubble(func(t *testing.T) {
			const runtime = 20 * time.Minute
			b := serveMockup(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.MaxRuntime = 50*time.Minute, runtime
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, get("/redfish/v1/"))
			d := readOut(t, r.Out)
			if !d.Capture.End.Equal(epoch.Add(runtime)) {
				t.Errorf("capture.json end %v, want %v", d.Capture.End, epoch.Add(runtime))
			}
			unfetched(t, d)
		}))

		t.Run("a wait for the interval that ends at the runtime cap sends nothing after it", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.MaxRuntime = 10*time.Second, 20*time.Second
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
			if at := b.Log()[2].Arrived; !at.Equal(epoch.Add(20 * time.Second)) {
				t.Errorf("the logout arrived at %v, want %v", at, epoch.Add(20*time.Second))
			}
		}))

		t.Run("a request cap reached stops the run before the wait for the interval", inBubble(func(t *testing.T) {
			// The wait would run into the runtime cap, so taking it would stop the run there instead.
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.Interval, r.Limits.MaxRuntime, r.Limits.MaxRequests = 10*time.Second, 15*time.Second, 2
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
		}))

		t.Run("a failure at the runtime cap is followed by no wait, and none is counted", inBubble(func(t *testing.T) {
			const runtime = 47 * time.Second
			b := serve(t, addRules(delayed(busy(odataPath, 0), runtime)))
			r, _ := newRun(t, b)
			r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxRuntime = 5*time.Second, 90*time.Second, runtime
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, remove(session1))...)
			if log := b.Log(); !log[len(log)-1].Arrived.Equal(epoch.Add(runtime)) {
				t.Errorf("the logout arrived at %v, want %v", log[len(log)-1].Arrived, epoch.Add(runtime))
			}
			guardsAre(t, readOut(t, r.Out), capdir.Guards{})
		}))

		t.Run("the runtime cap ends a back-off wait, which still counts", inBubble(func(t *testing.T) {
			const runtime = 5 * time.Minute
			b := serve(t, addRules(busy(odataPath, 0)))
			r, _ := newRun(t, b)
			r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxRuntime = 10*time.Minute, 10*time.Minute, runtime
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-runtime")
			onlyRequests(t, b, cutAfter(reqs(wholeRun(session1)), odataPath, remove(session1))...)
			if log := b.Log(); !log[len(log)-1].Arrived.Equal(epoch.Add(runtime)) {
				t.Errorf("the logout arrived at %v, want %v", log[len(log)-1].Arrived, epoch.Add(runtime))
			}
			loggedOut(t, b, r.Out.Path)
			guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1})
		}))

		whole := reqs(wholeRun(session1))
		failing := slices.Index(whole, get(odataPath)) + 1
		for _, tc := range []struct {
			name  string
			limit int
			want  []stubbmc.Req
		}{
			{"a check of the root is held to the request cap", failing, cutAfter(whole, odataPath, remove(session1))},
			{"a check of the root counts toward the request cap", failing + 1,
				cutAfter(whole, odataPath, rootAgain, remove(session1))},
		} {
			t.Run(tc.name, inBubble(func(t *testing.T) {
				b := serve(t, addRules(busy(odataPath, 0)))
				r, _ := newRun(t, b)
				r.Limits.MaxRequests, r.Limits.BackoffBase, r.Limits.BackoffCap = tc.limit, 5*time.Second, 90*time.Second
				ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
				onlyRequests(t, b, tc.want...)
				if tc.limit != failing {
					return
				}
				// With no slot left for its check, the failure is still waited out before the stop.
				log := b.Log()
				gapsAre(t, "the wait before the logout", gaps(log[len(log)-2:]), 5*time.Second)
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Backoff: 1})
			}))
		}
	})
}

func TestThresholds(t *testing.T) {
	t.Run("T-CAP-023", func(t *testing.T) {
		t.Run("each threshold flag is recorded", func(t *testing.T) {
			needFixed(t)
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--interval", "1ms", "--timeout", "7.5s",
				"--backoff-base", "2s", "--backoff-cap", "4s", "--retries", "2", "--error-run", "4", "--max-requests", "900",
				"--max-runtime", "3m", "--relogin-window", "45s", "--max-body", "2MiB", "--log-pages", "3", "--log-entries", "7",
				"--max-members", "300", "--max-links", "70000", "--max-link-bytes", "3MiB", "--latency-factor", "5",
				"--health-fails", "2",
				"--max-unhealthy", "7m", "--probe-timeout", "5m")
			if got := command(t, args...); got.code != 0 {
				t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
			}
			want := capdir.Limits{IntervalMS: 1, TimeoutMS: 7500, BackoffBaseMS: 2000, BackoffCapMS: 4000, Retries: 2,
				ErrorRun: 4, MaxRequests: 900, MaxRuntimeMS: 180000, ReloginWindowMS: 45000, MaxBody: 2 << 20, LogPages: 3,
				LogEntries: 7, MaxMembers: new(300), MaxLinks: 70000, MaxLinkBytes: 3 << 20, LatencyFactor: 5,
				Pass2DelayMS: 60000, Pass2Changes: 10000, HealthFails: 2, MaxUnhealthyMS: 420000, ProbeTimeoutMS: 300000}
			if got := captured(t, out).Limits; !reflect.DeepEqual(got, want) {
				t.Fatalf("capture.json limits = %s, want %s", asJSON(t, got), asJSON(t, want))
			}
		})

	})
}

func TestLoadFlags(t *testing.T) {
	t.Run("T-CAP-213", func(t *testing.T) {
		t.Run("the retired latency window is refused", func(t *testing.T) {
			needFixed(t)
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			for _, extra := range [][]string{
				{"--latency-window", "50"},
				{"--config", writeConfig(t, "latency-window: 50\n")},
			} {
				usage(t, cliArgs(t, "https://"+b.Addr(), "plat", append([]string{"--out", out}, extra...)...)...)
			}
			// The retired flag is refused in the fixed words, which name no flag.
			got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--latency-window", "50")...)
			if !strings.Contains(got.stderr, errWordsFlag) || strings.Contains(got.stderr, "latency-window") {
				t.Errorf("--latency-window: stderr %q, want the fixed words and no flag name", got.stderr)
			}
			nothingReached(t, b, out)
			if _, c := unreachable(t, "--error-run", "1"); c.Limits.ErrorRun != 1 {
				t.Errorf("capture.json limits %+v, want errorRun 1", c.Limits)
			}
		})

		t.Run("a latency factor of 0 runs, and no latency window is recorded", func(t *testing.T) {
			needFixed(t)
			for _, tc := range []struct{ name, factor string }{{"--latency-factor 0", "0"}, {"--latency-factor 1", "1"}} {
				t.Run(tc.name, func(t *testing.T) {
					withCredentials(t)
					b := serve(t, nil)
					out := filepath.Join(t.TempDir(), "out")
					args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--error-run", "7", "--latency-factor",
						tc.factor)
					if got := command(t, args...); got.code != 0 {
						t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
					}
					data, err := os.ReadFile(filepath.Join(out, "capture.json"))
					if err != nil {
						t.Fatal(err)
					}
					for _, want := range []string{`"errorRun":7,`, `"latencyFactor":` + tc.factor + `,`,
						`"guards":{"backoff":0,"errors":0,"latency":`} {
						if !bytes.Contains(data, []byte(want)) {
							t.Errorf("capture.json lacks %s: %s", want, data)
						}
					}
					if bytes.Contains(data, []byte("latencyWindow")) {
						t.Errorf("capture.json records a latency window: %s", data)
					}
					for name, spoil := range map[string][2]string{
						"limits.latencyWindow added": {`"latencyFactor":`, `"latencyWindow":50,"latencyFactor":`},
						"guards.errors missing":      {`"errors":0,`, ``},
					} {
						spoilt := filepath.Join(t.TempDir(), "spoilt")
						if err := os.CopyFS(spoilt, os.DirFS(out)); err != nil {
							t.Fatal(err)
						}
						edited := bytes.Replace(data, []byte(spoil[0]), []byte(spoil[1]), 1)
						if err := os.WriteFile(filepath.Join(spoilt, "capture.json"), edited, 0o600); err != nil {
							t.Fatal(err)
						}
						if d, err := capdir.Open(spoilt); err == nil {
							d.Close()
							t.Errorf("the reader takes a capture.json with %s", name)
						}
					}
				})
			}
		})
	})
}

func TestIdledOut(t *testing.T) {
	t.Run("T-CAP-034", inBubble(func(t *testing.T) {
		// The wait outlasts the session's idle time, so the retry after it meets a 401.
		const idle, base = 30 * time.Second, 45 * time.Second
		b := serve(t, func(sc *stubbmc.Script) {
			sc.Sessions.Idle = idle
			sc.Rules = append(sc.Rules, busy(registries, 1))
		})
		r, _ := newRun(t, b)
		r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 1, base, 90*time.Second
		clean(t, driven(t, r, b))
		onlyRequests(t, b, insertAfter(reqs(wholeRun(coll+"/2")), registries, rootAgain, get(registries), post(coll),
			remove(session1), get(registries))...)
		gapsAre(t, "the wait before the check", rootGaps(b.Log()), base)
		d := readOut(t, r.Out)
		statusesAre(t, d, registries, 503, 401, 200)
		if logins := linesOf(d, "POST", coll); len(logins) != 2 || logins[1].Phase != "session" || logins[1].Status != 201 {
			t.Errorf("login lines %+v; want the re-login's, in phase session, answered 201", logins)
		}
		if gone := linesOf(d, "DELETE", session1); len(gone) != 1 || gone[0].Phase != "session" {
			t.Errorf("lines for the old session's DELETE %+v; want one, in phase session", gone)
		}
		noneLive(t, b)
	}))
}
