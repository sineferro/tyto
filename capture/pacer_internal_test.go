// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"errors"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

var origin = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

const sec = time.Second

func after(d time.Duration) time.Time { return origin.Add(d) }

func head(status int, fields ...wire.Header) *wire.Response {
	return &wire.Response{Status: status, Headers: fields}
}

func retryAfterOf(v string) wire.Header { return wire.Header{Name: "Retry-After", Value: v} }

// pacerAfter is a pacer for lim whose last request was sent at sentAt and ended at endAt.
func pacerAfter(lim *Limits, sentAt, endAt time.Duration) *pacer {
	p := &pacer{lim: lim, start: origin, lastSend: after(sentAt)}
	p.finished(after(endAt))
	return p
}

// roomy is limits with the back-off and unhealthy time given and an hour of runtime.
func roomy(base, ceiling, unhealthy time.Duration) Limits {
	return Limits{BackoffBase: base, BackoffCap: ceiling, MaxUnhealthy: unhealthy, MaxRuntime: time.Hour}
}

func TestPacerGap(t *testing.T) {
	for _, tc := range []struct {
		name             string
		lim              Limits
		sentAt, endAt    time.Duration
		notBefore, now   time.Duration
		deleting, unpace bool
		want             time.Duration
		byLatency        bool
	}{
		{name: "the interval runs from the last send", lim: Limits{Interval: 7 * sec}, now: 2 * sec, want: 5 * sec},
		{name: "a slow answer is followed by no wait", lim: Limits{Interval: 7 * sec}, endAt: 21 * sec, now: 21 * sec},
		{name: "the latency term holds the next send by the factor times the answer's time",
			lim: Limits{Interval: sec, LatencyFactor: 2}, endAt: 2500 * time.Millisecond, now: 2500 * time.Millisecond,
			want: 5 * sec, byLatency: true},
		{name: "a factor of 0 leaves the interval alone",
			lim: Limits{Interval: sec}, endAt: 2500 * time.Millisecond, now: 2500 * time.Millisecond},
		{name: "a latency term that only meets the interval is not counted",
			lim: Limits{Interval: sec, LatencyFactor: 1}, endAt: 500 * time.Millisecond, now: 500 * time.Millisecond,
			want: 500 * time.Millisecond},
		{name: "a DELETE is not held to the latency term",
			lim: Limits{Interval: sec, LatencyFactor: 2}, endAt: 2500 * time.Millisecond, now: 2500 * time.Millisecond,
			deleting: true},
		{name: "a DELETE is held to the interval", lim: Limits{Interval: 7 * sec}, now: 2 * sec, deleting: true, want: 5 * sec},
		{name: "an unpaced send waits for nothing", lim: Limits{Interval: 7 * sec}, now: 2 * sec, unpace: true},
		{name: "the second pass's delay holds a send", lim: Limits{Interval: sec}, sentAt: sec, endAt: sec,
			notBefore: 10 * sec, now: 2 * sec, want: 8 * sec},
		{name: "the second pass's delay does not hold a DELETE", lim: Limits{Interval: sec}, sentAt: sec, endAt: sec,
			notBefore: 10 * sec, now: 2 * sec, deleting: true},
		{name: "a product too large to hold is the longest wait", lim: Limits{LatencyFactor: math.MaxInt},
			sentAt: 0, endAt: sec, now: sec, want: math.MaxInt64, byLatency: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pacerAfter(&tc.lim, tc.sentAt, tc.endAt)
			p.notBefore = after(tc.notBefore)
			if tc.notBefore == 0 {
				p.notBefore = time.Time{}
			}
			got, byLatency := p.gap(after(tc.now), tc.deleting, tc.unpace)
			if got != tc.want || byLatency != tc.byLatency {
				t.Errorf("gap = %v, %v; want %v, %v", got, byLatency, tc.want, tc.byLatency)
			}
		})
	}
}

func TestPacerRetreat(t *testing.T) {
	const huge = time.Duration(math.MaxInt64/2 + 1)
	type step struct {
		at        time.Duration // the time the failure is met at
		rep       reply
		heal      bool // the check passes after the wait
		wait      time.Duration
		byLatency bool
		stop      capdir.Stop
	}
	busy, error500 := reply{resp: head(503)}, reply{resp: head(500)}
	for _, tc := range []struct {
		name          string
		lim           Limits
		sentAt, endAt time.Duration
		steps         []step
		recovery      time.Duration
	}{
		{name: "waits double to the cap",
			lim: roomy(3*sec, 10*sec, time.Hour),
			steps: []step{{rep: busy, wait: 3 * sec}, {rep: busy, wait: 6 * sec}, {rep: busy, wait: 10 * sec},
				{rep: busy, wait: 10 * sec}}},
		{name: "a cap past half the longest wait is doubled to, not past",
			lim:   Limits{BackoffBase: huge, BackoffCap: huge, MaxUnhealthy: math.MaxInt64, MaxRuntime: math.MaxInt64},
			steps: []step{{rep: busy, wait: huge}, {rep: busy, wait: huge}}},
		{name: "a Retry-After longer than the back-off sets the wait",
			lim:   roomy(3*sec, 10*sec, time.Hour),
			steps: []step{{rep: reply{resp: head(503, retryAfterOf("120"))}, wait: 120 * sec}}},
		{name: "an error answer's Retry-After plays no part",
			lim:   roomy(3*sec, 10*sec, time.Hour),
			steps: []step{{rep: reply{resp: head(500, retryAfterOf("120"))}, wait: 3 * sec}}},
		{name: "a check waits for the longer of the pacing and the back-off, not their sum",
			lim: Limits{Interval: 100 * time.Millisecond, LatencyFactor: 1, BackoffBase: 5 * sec, BackoffCap: time.Hour,
				MaxUnhealthy: time.Hour, MaxRuntime: time.Hour},
			endAt: 10 * sec, steps: []step{{at: 10 * sec, rep: busy, wait: 10 * sec, byLatency: true}}},
		{name: "a back-off longer than the pacing holds the check alone",
			lim: Limits{Interval: 100 * time.Millisecond, LatencyFactor: 1, BackoffBase: 5 * sec, BackoffCap: time.Hour,
				MaxUnhealthy: time.Hour, MaxRuntime: time.Hour},
			endAt: 2 * sec, steps: []step{{at: 2 * sec, rep: busy, wait: 5 * sec}}},
		{name: "pacing that meets the back-off is not counted",
			lim: Limits{LatencyFactor: 1, BackoffBase: 5 * sec, BackoffCap: time.Hour, MaxUnhealthy: time.Hour,
				MaxRuntime: time.Hour},
			endAt: 5 * sec, steps: []step{{at: 5 * sec, rep: busy, wait: 5 * sec}}},
		{name: "a wait that would reach the unhealthy limit is not taken, and the logout waits the back-off alone",
			lim: Limits{LatencyFactor: 1, BackoffBase: 5 * sec, BackoffCap: time.Hour, MaxUnhealthy: 8 * sec,
				MaxRuntime: time.Hour},
			endAt: 10 * sec, steps: []step{{at: 10 * sec, rep: busy, stop: capdir.StopUnhealthyTime}}, recovery: 5 * sec},
		{name: "a wait that stays under the unhealthy limit is taken",
			lim: Limits{LatencyFactor: 1, BackoffBase: 5 * sec, BackoffCap: time.Hour, MaxUnhealthy: 10*sec + 1,
				MaxRuntime: time.Hour},
			endAt: 10 * sec, steps: []step{{at: 10 * sec, rep: busy, wait: 10 * sec, byLatency: true}}},
		{name: "a Retry-After is honoured beyond the cap",
			lim:   roomy(5*sec, 5*time.Minute, 20*time.Minute),
			steps: []step{{rep: reply{resp: head(503, retryAfterOf("900"))}, wait: 15 * time.Minute}}},
		{name: "a Retry-After past the unhealthy limit is not taken, and the logout's wait is capped",
			lim:      roomy(5*sec, 5*time.Minute, 10*time.Minute),
			steps:    []step{{rep: reply{resp: head(503, retryAfterOf("900"))}, stop: capdir.StopUnhealthyTime}},
			recovery: 5 * time.Minute},
		{name: "a value too long to hold is the longest wait, which no limit takes",
			lim:      roomy(5*sec, 5*time.Minute, 20*time.Minute),
			steps:    []step{{rep: reply{resp: head(503, retryAfterOf("99999999999999999999"))}, stop: capdir.StopUnhealthyTime}},
			recovery: 5 * time.Minute},
		{name: "a failed check's own Retry-After sets the next wait",
			lim: roomy(5*sec, 5*time.Minute, 30*time.Minute),
			steps: []step{{rep: busy, wait: 5 * sec}, {at: 5 * sec, rep: reply{resp: head(503, retryAfterOf("900"))},
				wait: 15 * time.Minute}}},
		{name: "the cap holds the computed back-off",
			lim:   roomy(10*time.Minute, 5*time.Minute, 20*time.Minute),
			steps: []step{{rep: busy, wait: 5 * time.Minute}}},
		{name: "the logout's wait after an unhealthy stop is the Retry-After, to the cap",
			lim:      roomy(3*sec, 30*sec, 10*sec),
			steps:    []step{{rep: reply{resp: head(503, retryAfterOf("120"))}, stop: capdir.StopUnhealthyTime}},
			recovery: 30 * sec},
		{name: "unhealthy time sums over a second episode",
			lim: roomy(5*sec, time.Hour, 25*sec/2),
			steps: []step{{rep: error500, heal: true, wait: 5 * sec},
				{at: 5 * sec, rep: error500, stop: capdir.StopUnhealthyTime}}, recovery: 10 * sec},
		{name: "a failure meeting the runtime and unhealthy limits together stops on unhealthy time",
			lim:   Limits{BackoffBase: 5 * sec, BackoffCap: time.Hour, MaxUnhealthy: 5 * sec, MaxRuntime: 47 * sec},
			steps: []step{{at: 47 * sec, rep: busy, stop: capdir.StopUnhealthyTime}}, recovery: 5 * sec},
		{name: "a failure at the runtime cap is followed by no wait",
			lim:   Limits{BackoffBase: 5 * sec, BackoffCap: time.Hour, MaxUnhealthy: time.Hour, MaxRuntime: 47 * sec},
			steps: []step{{at: 47 * sec, rep: busy, stop: capdir.StopMaxRuntime}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pacerAfter(&tc.lim, tc.sentAt, tc.endAt)
			for i, s := range tc.steps {
				now := after(s.at)
				p.fell(now)
				wait, byLatency, st := p.retreat(now, s.rep)
				var got capdir.Stop
				if st != nil {
					got = st.reason
				}
				if got != s.stop || wait != s.wait || byLatency != s.byLatency {
					t.Fatalf("step %d: wait %v, by latency %v, stop %q; want %v, %v, %q", i, wait, byLatency, got, s.wait,
						s.byLatency, s.stop)
				}
				if s.heal {
					p.healed(now.Add(wait))
				}
			}
			if p.recovery != tc.recovery {
				t.Errorf("recovery %v, want %v", p.recovery, tc.recovery)
			}
		})
	}
}

func TestPacerBound(t *testing.T) {
	lim := Limits{MaxRuntime: 20 * sec}
	for _, tc := range []struct {
		name    string
		d       time.Duration
		bounded bool
		want    time.Duration
		stop    capdir.Stop
	}{
		{"a wait under the runtime left is taken whole", 5 * sec, true, 5 * sec, ""},
		{"a wait that reaches the runtime cap is cut there, and stops the run", 15 * sec, true, 15 * sec, capdir.StopMaxRuntime},
		{"a wait past it is cut to what is left", time.Hour, true, 15 * sec, capdir.StopMaxRuntime},
		{"the logout's wait is not bounded", time.Hour, false, time.Hour, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &pacer{lim: &lim, start: origin, carried: 0}
			got, st := p.bound(after(5*sec), tc.d, tc.bounded)
			var reason capdir.Stop
			if st != nil {
				reason = st.reason
			}
			if got != tc.want || reason != tc.stop {
				t.Errorf("bound = %v, %q; want %v, %q", got, reason, tc.want, tc.stop)
			}
		})
	}
	t.Run("the runtime of earlier runs is spent", func(t *testing.T) {
		p := &pacer{lim: &lim, start: origin, carried: 12 * sec}
		if left := p.remaining(after(5 * sec)); left != 3*sec {
			t.Errorf("remaining %v, want 3s", left)
		}
	})
}

func TestPacerSettle(t *testing.T) {
	cut := errors.New("cut")
	answered := func(status int, err error) reply { return reply{resp: head(status), sent: true, err: err} }
	partial := func(status int, err error) reply { return reply{partial: head(status), sent: true, err: err} }
	const run = 3
	for _, tc := range []struct {
		name      string
		reps      []reply
		unwritten bool
		fires     []bool
		fails     int // the failures in a row after them, from 4
		errRn     int // the error answers in a row after them
	}{
		{name: "the third error answer in a row fires, and the run starts over",
			reps:  []reply{answered(500, nil), answered(502, nil), answered(500, nil)},
			fires: []bool{false, false, true}, fails: 4},
		{name: "a run shorter than the error run fires nothing",
			reps: []reply{answered(500, nil), answered(500, nil)}, fires: []bool{false, false}, fails: 4, errRn: 2},
		{name: "a 200 or a 404 starts the run over",
			reps:  []reply{answered(500, nil), answered(500, nil), answered(404, nil), answered(500, nil)},
			fires: []bool{false, false, false, false}, errRn: 1},
		{name: "a 404 cut short or malformed is no error answer and starts the run over",
			reps:  []reply{answered(500, nil), partial(404, cut), answered(500, nil), partial(404, wire.ErrMalformed)},
			fires: []bool{false, false, false, false}},
		{name: "a 401 leaves the run alone",
			reps:  []reply{answered(500, nil), answered(401, nil), answered(500, nil)},
			fires: []bool{false, false, false}, fails: 4, errRn: 2},
		{name: "a 5xx event stream or over the body cap leaves the run alone",
			reps: []reply{answered(500, nil), answered(500, errEventStream), answered(500, wire.ErrBodyOver),
				answered(500, nil)},
			fires: []bool{false, false, false, false}, fails: 4, errRn: 2},
		{name: "a 200 event stream or over the body cap starts the run over",
			reps: []reply{answered(500, nil), answered(200, errEventStream), answered(500, nil),
				answered(200, wire.ErrBodyOver)},
			fires: []bool{false, false, false, false}},
		{name: "a 3xx cut short and a malformed answer with no status line count",
			reps:  []reply{partial(302, cut), {sent: true, err: wire.ErrMalformed}, answered(500, nil)},
			fires: []bool{false, false, true}, fails: 4},
		{name: "a body that could not be written is no error answer",
			reps: []reply{answered(500, nil)}, unwritten: true, fires: []bool{false}, fails: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &pacer{lim: &Limits{ErrorRun: run}, fails: 4}
			for i, rep := range tc.reps {
				if got := p.settle(rep, tc.unwritten); got != tc.fires[i] {
					t.Fatalf("reply %d fired %v, want %v", i, got, tc.fires[i])
				}
			}
			if p.errRun != tc.errRn {
				t.Errorf("error run %d, want %d", p.errRun, tc.errRn)
			}
			if p.fails != tc.fails {
				t.Errorf("failures in a row %d, want %d", p.fails, tc.fails)
			}
		})
	}
}

func TestPacerRetryAfter(t *testing.T) {
	imf := func(at time.Time) string { return at.Format(http.TimeFormat) }
	dated := func(v string) wire.Header { return wire.Header{Name: "Date", Value: v} }
	past, ahead, soon := origin.AddDate(-3, 0, 0), origin.AddDate(2, 0, 0), origin.Add(time.Minute)
	later := func(at time.Time) time.Time { return at.Add(90 * sec) }
	const rfc850 = "Monday, 02-Jan-06 15:04:05 GMT"
	whole := func(status int, fields ...wire.Header) reply { return reply{resp: head(status, fields...)} }
	broken := func(status int, fields ...wire.Header) reply {
		return reply{partial: head(status, fields...), err: wire.ErrMalformed}
	}
	for _, tc := range []struct {
		name string
		rep  reply
		want time.Duration
	}{
		{"seconds", whole(503, retryAfterOf("120")), 2 * time.Minute},
		{"a sign is not digits alone", whole(503, retryAfterOf("+120")), 0},
		{"the first field alone", whole(503, retryAfterOf("40"), retryAfterOf("120")), 40 * sec},
		{"an unreadable first field leaves the second unread", whole(503, retryAfterOf("soon"), retryAfterOf("40")), 0},
		{"named in any case", whole(503, wire.Header{Name: "retry-after", Value: "120"}), 2 * time.Minute},
		{"on a 429", whole(429, retryAfterOf("75")), 75 * sec},
		{"on no other status", whole(500, retryAfterOf("120")), 0},
		{"a value too long to hold is the longest wait", whole(503, retryAfterOf("99999999999999999999")), math.MaxInt64},
		{"the most seconds that fit", whole(503, retryAfterOf("9223372036")), 9223372036 * sec},
		{"one second more than fits is the longest wait", whole(503, retryAfterOf("9223372037")), math.MaxInt64},
		{"a date is measured against the answer's Date", whole(503, dated(imf(past)), retryAfterOf(imf(later(past)))), 90 * sec},
		{"a Date years ahead", whole(503, dated(imf(ahead)), retryAfterOf(imf(later(ahead)))), 90 * sec},
		{"an RFC 850 Date and an asctime date",
			whole(503, dated(past.Format(rfc850)), retryAfterOf(later(past).Format(time.ANSIC))), 90 * sec},
		{"an asctime Date and an RFC 850 date",
			whole(503, dated(past.Format(time.ANSIC)), retryAfterOf(later(past).Format(rfc850))), 90 * sec},
		{"no Date of its own, so the date is ignored", whole(503, retryAfterOf(imf(later(origin)))), 0},
		{"a first Date that does not parse", whole(503, dated("yesterday"), dated(imf(soon)), retryAfterOf(imf(later(soon)))), 0},
		{"a date before the Date", whole(503, dated(imf(soon)), retryAfterOf(imf(soon.Add(-10*sec)))), 0},
		{"seconds whatever the Date", whole(503, dated(imf(past)), retryAfterOf("120")), 2 * time.Minute},
		{"a 429's date", whole(429, dated(imf(past)), retryAfterOf(imf(later(past)))), 90 * sec},
		{"a malformed 503 whose Date and Retry-After came whole",
			broken(503, dated(imf(past)), retryAfterOf(imf(later(past)))), 90 * sec},
		{"a malformed 503 whose Date broke", broken(503, retryAfterOf(imf(later(soon)))), 0},
		{"a malformed answer that reads 200", broken(200, retryAfterOf("120")), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfter(tc.rep); got != tc.want {
				t.Errorf("retryAfter = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPacerGaveUp(t *testing.T) {
	past := origin.AddDate(-3, 0, 0)
	for _, tc := range []struct {
		name string
		fail reply
		want time.Duration
	}{
		{"the logout's wait stays capped", reply{resp: head(503, retryAfterOf("900"))}, 5 * time.Minute},
		{"a shorter ask beyond the back-off is honoured", reply{resp: head(503, retryAfterOf("60"))}, time.Minute},
		{"a date is measured against the check's own Date", reply{resp: head(503,
			wire.Header{Name: "Date", Value: past.Format(http.TimeFormat)},
			retryAfterOf(past.Add(2*time.Minute).Format(http.TimeFormat)))}, 2 * time.Minute},
		{"no ask leaves the next back-off", reply{resp: head(500)}, 10 * sec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &pacer{lim: &Limits{BackoffBase: 5 * sec, BackoffCap: 5 * time.Minute}, fails: 1}
			p.gaveUp(tc.fail)
			if p.recovery != tc.want {
				t.Errorf("recovery %v, want %v", p.recovery, tc.want)
			}
		})
	}
}
