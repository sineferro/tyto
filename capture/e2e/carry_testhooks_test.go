// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/clocktest"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// after is the stub's log from place n on.
func after(b *bmc, n int) []stubbmc.Entry { return b.Log()[n:] }

// waitBefore is the time between the request at place i of log and the one before it.
func waitBefore(log []stubbmc.Entry, i int) time.Duration {
	return log[i].Arrived.Sub(log[i-1].Arrived)
}

// placeOf is the place in log of the first request for method and target from place from on.
func placeOf(t *testing.T, log []stubbmc.Entry, from int, method, target string) int {
	t.Helper()
	for i := from; i < len(log); i++ {
		if log[i].Method == method && log[i].Target == target {
			return i
		}
	}
	t.Fatalf("the stub saw no %s %s from place %d: %v", method, target, from, targets(log))
	return 0
}

func TestResumeCarries(t *testing.T) {
	t.Run("T-CAP-239", func(t *testing.T) {
		t.Run("(a) the resume's root GET and login count toward --max-requests", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRequests = 10
			killRun(t, r, "journal", 7)
			res := resumeIn(t, b, r.Out.Path, nil)
			ended(t, res, r.Out.Path, 10, "max-requests")
			onlyRequests(t, b, slices.Concat(reqs(wholeRun(session1)[:7]), []stubbmc.Req{get("/redfish/v1/"), post(coll),
				remove(session1), get("/redfish/v1/odata"), remove(coll + "/2")})...)
		}))

		t.Run("(b) --max-runtime counts the time spent running, not the gap", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRuntime, r.Limits.Interval = time.Hour, 20*time.Minute
			killRun(t, r, "journal", 3) // 40 min in: the third request waited the interval twice
			n := len(b.Log())
			time.Sleep(5 * time.Hour)
			res := resumeIn(t, b, r.Out.Path, nil)
			ended(t, res, r.Out.Path, 10, "max-runtime")
			c := captured(t, r.Out.Path)
			if len(c.Runs) != 2 || c.End.Sub(c.Runs[1].Start) != 20*time.Minute ||
				c.Runs[1].GapMS != (5*time.Hour).Milliseconds() {
				t.Errorf("runs %s, end %v; want the resume to stop 20 min after its start, 5 h after the kill", asText(c.Runs),
					c.End)
			}
			onlyRequests(t, b, slices.Concat(reqs(wholeRun(session1)[:3]), []stubbmc.Req{get("/redfish/v1/")})...)
			if len(b.Log()) != n+1 {
				t.Errorf("the resume sent %v, want its root GET alone before the runtime ran out", targets(after(b, n)))
			}
		}))

		t.Run("(c) the unhealthy time carries, a span closed before the kill", inBubble(func(t *testing.T) {
			const half = 10 * time.Minute
			b := serve(t, addRules(busy("/redfish", 1), busy("/redfish/v1/$metadata", 1)))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxUnhealthy = 0, half, half, 2*half
			killRun(t, r, "journal", 7) // the 503 on /redfish, then its passing check
			n := len(b.Log())
			res := resumeIn(t, b, r.Out.Path, nil)
			ended(t, res, r.Out.Path, 10, "unhealthy-time")
			if got := targets(after(b, n)); !slices.Equal(got[:min(4, len(got))], []string{"/redfish/v1/", coll, session1,
				"/redfish/v1/$metadata"}) || slices.Contains(got[1:], "/redfish/v1/") {
				t.Errorf("the resume sent %v; want the 503 on $metadata to stop it before any wait and check", got)
			}
		}))

		t.Run("(c) an unhealthy span open at the kill carries the time it had run", inBubble(func(t *testing.T) {
			// The first run's second wait, 10 min, is short of 16 less the 5 min its span has run; the resume's
			// 12 min is not, but only with those 5 min carried.
			b := serve(t, addRules(busy("/redfish", 1), busy("/redfish/v1/", 2), busy("/redfish/v1/$metadata", 1, "720")))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.MaxUnhealthy = 0, 5*time.Minute,
				10*time.Minute, 16*time.Minute
			dir := killRun(t, r, "journal", 7) // the 503, a failed check, and the next wait begun
			if j := journalOf(t, dir); j.UnhealthyMS != (5 * time.Minute).Milliseconds() {
				t.Fatalf("the journal counts %d ms unhealthy, want the open span's 5 min", j.UnhealthyMS)
			}
			n := len(b.Log())
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "unhealthy-time")
			if got := targets(after(b, n)); slices.Contains(got[1:], "/redfish/v1/") {
				t.Errorf("the resume sent %v; want it to stop before a wait and a check", got)
			}
		}))
		t.Run("(c) the failed-check count starts at 0", inBubble(func(t *testing.T) {
			b := serve(t, addRules(busy("/redfish", 1), busy("/redfish/v1/", 2), busy("/redfish/v1/$metadata", 1),
				busy("/redfish/v1/", 4), busy("/redfish/v1/", 5)))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap, r.Limits.HealthFails = 0, time.Minute, time.Minute, 2
			dir := killRun(t, r, "journal", 7) // one check failed
			n := len(b.Log())
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "unhealthy")
			if checks := count(after(b, n), "GET", "/redfish/v1/") - 1; checks != 2 {
				t.Errorf("the resume sent %d checks before it stopped, want 2: --health-fails counted afresh", checks)
			}
		}))
		t.Run("(b) running time carries across two resumes", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRuntime, r.Limits.Interval = time.Hour, 20*time.Minute
			dir := killRun(t, r, "journal", 2) // 20 min in
			time.Sleep(time.Hour)
			dir = killRun(t, resumeRun(t, b, dir), "journal", 4) // its login, 20 min after its root GET
			if j := journalOf(t, dir); j.RuntimeMS != (40 * time.Minute).Milliseconds() {
				t.Fatalf("the journal counts %d ms run, want 40 min: 20 in each run", j.RuntimeMS)
			}
			time.Sleep(time.Hour)
			ended(t, resumeIn(t, b, dir, nil), dir, 10, "max-runtime")
			if c := captured(t, dir); len(c.Runs) != 3 || c.End.Sub(c.Runs[2].Start) != 20*time.Minute {
				t.Errorf("runs %s, end %v; want the third run to stop 20 min after its start", asText(c.Runs), c.End)
			}
		}))
		t.Run("the guards and the clock skew carry", inBubble(func(t *testing.T) {
			dated := jsonAnswer("GET", "/redfish/v1/", 1, `{"@odata.id":"/redfish/v1/"}`)
			dated.Respond.Headers = append(dated.Respond.Headers, wire.Header{Name: "Date",
				Value: epoch.Add(-11 * time.Second).Format(http.TimeFormat)})
			b := serve(t, addRules(dated, busy("/redfish", 1)))
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 0, time.Minute, time.Minute
			dir := killRun(t, r, "journal", 7) // the 503 and its passing check
			clean(t, resumeIn(t, b, dir, nil))
			c := captured(t, dir)
			if c.Guards.Backoff != 1 || c.Skew == nil || *c.Skew != (capdir.Skew{MS: -11000, Seq: 1}) {
				t.Errorf("guards %+v, skew %+v; want the first run's back-off counted, its skew of -11 s at seq 1", c.Guards,
					c.Skew)
			}
		}))

		backoffRules := addRules(busy("/redfish", 1), busy("/redfish/v1/$metadata", 1))
		backoffRun := func(t *testing.T, b *bmc) *capture.Run {
			r := killable(t, b)
			r.Limits.Retries, r.Limits.BackoffBase, r.Limits.BackoffCap = 0, time.Minute, time.Hour
			return r
		}
		// The wait after the 503 on $metadata, the second failure in a row.
		secondWait := func(t *testing.T, b *bmc) time.Duration {
			log := b.Log()
			i := placeOf(t, log, 0, "GET", "/redfish/v1/$metadata")
			if i+1 >= len(log) || log[i+1].Target != "/redfish/v1/" {
				t.Fatalf("no check after the 503 on $metadata: %v", targets(log))
			}
			return waitBefore(log, i+1)
		}
		t.Run("(d) the back-off count carries, (f) as with no kill", inBubble(func(t *testing.T) {
			b := serve(t, backoffRules)
			r := backoffRun(t, b)
			killRun(t, r, "journal", 7)
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			if w := secondWait(t, b); w != 2*time.Minute {
				t.Errorf("the resume's first failure waited %v, want 2b, 2m0s", w)
			}
			whole := serve(t, backoffRules)
			clean(t, driven(t, backoffRun(t, whole), whole))
			if w := secondWait(t, whole); w != 2*time.Minute {
				t.Errorf("with no kill the second failure waited %v, want 2b, 2m0s, as after the resume", w)
			}
		}))

		errorRules := addRules(busyWith("/redfish", 1, 500), busyWith("/redfish/v1/$metadata", 1, 500),
			busyWith("/redfish/v1/odata", 1, 500))
		errorRun := func(t *testing.T, b *bmc) *capture.Run {
			r := killable(t, b)
			r.Limits.ErrorRun, r.Limits.BackoffBase, r.Limits.BackoffCap = 3, time.Minute, time.Hour
			return r
		}
		// fired holds when a check follows the 500 on odata and the run counts one error run.
		fired := func(t *testing.T, b *bmc, out string) {
			t.Helper()
			log := b.Log()
			i := placeOf(t, log, 0, "GET", "/redfish/v1/odata")
			if i+1 >= len(log) || log[i+1].Target != "/redfish/v1/" || waitBefore(log, i+1) != time.Minute {
				t.Errorf("after the third 500, %v; want a wait of b and a check", targets(log[i:]))
			}
			if g := captured(t, out).Guards; g.Errors != 1 {
				t.Errorf("capture.json guards %+v, want one error run", g)
			}
		}
		t.Run("(e) the error run carries, (f) as with no kill", inBubble(func(t *testing.T) {
			b := serve(t, errorRules)
			r := errorRun(t, b)
			killRun(t, r, "journal", 7) // two 500s in a row
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			fired(t, b, r.Out.Path)
			whole := serve(t, errorRules)
			w := errorRun(t, whole)
			clean(t, driven(t, w, whole))
			fired(t, whole, w.Out.Path)
		}))
	})

	t.Run("T-CAP-245", func(t *testing.T) {
		t.Run("every run is listed: killed, stopped, complete", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			r.Limits.MaxRequests = 8
			killRun(t, r, "journal", 5)
			created, err := readFile(r.Out.Path, "UNSANITIZED")
			if err != nil {
				t.Fatal(err)
			}
			start := captured(t, r.Out.Path).Start
			time.Sleep(time.Hour)
			ended(t, resumeIn(t, b, r.Out.Path, nil), r.Out.Path, 10, "max-requests")
			time.Sleep(2 * time.Hour)
			clean(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Limits.MaxRequests = 1000 }))
			c := captured(t, r.Out.Path)
			stopsAre(t, c.Runs, "killed", "max-requests", "complete")
			if len(c.Runs) == 3 && (c.Runs[0].GapMS != 0 || c.Runs[0].StaleLogout != nil ||
				c.Runs[1].GapMS != time.Hour.Milliseconds() || !slices.Equal(c.Runs[1].StaleLogout, []string{"ok"}) ||
				c.Runs[2].GapMS != (2*time.Hour).Milliseconds() || c.Runs[2].StaleLogout == nil ||
				len(c.Runs[2].StaleLogout) != 0 || c.Runs[0].Start != start || c.Runs[1].Start != start.Add(time.Hour)) {
				t.Errorf("runs %s; want gaps 0, 1 h and 2 h, the first with no staleLogout, the second [ok], the third []",
					asText(c.Runs))
			}
			if c.Start != start {
				t.Errorf("capture.json start %v, want the first run's, %v", c.Start, start)
			}
			if now, err := readFile(r.Out.Path, "UNSANITIZED"); err != nil || now != created {
				t.Errorf("the marker is %q (%v), want it as created, %q", now, err, created)
			}
		}))
		for _, c := range []struct {
			name  string
			shift time.Duration
			gapMS int64
			back  bool
		}{
			{"a local clock set back gives a gap of 0, marked", -time.Hour, 0, true},
			{"a clock that moved on gives no clockBack", time.Hour, time.Hour.Milliseconds(), false},
		} {
			t.Run(c.name, inBubble(func(t *testing.T) {
				b := serve(t, nil)
				r := killable(t, b)
				killRun(t, r, "journal", 5)
				clean(t, resumeIn(t, b, r.Out.Path, func(r *capture.Run) { r.Clock = clocktest.Shifted(r.Clock, c.shift) }))
				if runs := captured(t, r.Out.Path).Runs; len(runs) != 2 || runs[1].GapMS != c.gapMS ||
					runs[1].ClockBack != c.back || runs[0].ClockBack {
					t.Errorf("runs %s, want the resume's gap %d ms, clockBack %v", asText(runs), c.gapMS, c.back)
				}
			}))
		}
	})
}

func readFile(dir, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	return string(data), err
}
