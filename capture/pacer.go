// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

// pacer holds what the load contract counts and decides every wait it imposes. It reads no clock: each
// method takes the time it is asked at, so the contract can be driven through any sequence of requests.
type pacer struct {
	lim       *Limits
	start     time.Time
	carried   time.Duration // the running time of the runs before this one
	lastSend  time.Time
	lastEnd   time.Time     // when the last exchange ended
	notBefore time.Time     // the second pass's delay holds every send but a DELETE until then
	hold      time.Duration // how long after lastEnd latency pacing holds the next send
	errRun    int           // error answers in a row
	fails     int           // failures and error runs in a row, health checks included
	sick      time.Time     // when the unhealthy time now running began; zero when healthy
	recovery  time.Duration // the back-off the logout waits after an unhealthy stop
	unhealthy time.Duration // of the episodes before it
}

// pacing is how long a send at now must still wait for the interval since the last send, and for the
// latency term, which the session DELETEs are not held to.
func (p *pacer) pacing(now time.Time, deleting bool) (interval, latency time.Duration) {
	interval = p.lastSend.Add(p.lim.Interval).Sub(now)
	if !deleting {
		latency = p.hold - now.Sub(p.lastEnd)
	}
	return interval, latency
}

// gap is how long a send at now waits for the interval, the latency term and the second pass's delay, and
// whether only the latency term makes it longer than the other two.
func (p *pacer) gap(now time.Time, deleting, unpaced bool) (d time.Duration, byLatency bool) {
	interval, latency := p.pacing(now, deleting)
	var delay time.Duration
	if !deleting {
		delay = p.notBefore.Sub(now)
	}
	d = max(interval, latency, delay)
	if d <= 0 || unpaced {
		return 0, false
	}
	return d, latency > max(interval, delay)
}

// finished notes that a request sent at lastSend ended at end, which sets the latency hold.
func (p *pacer) finished(end time.Time) {
	p.lastEnd, p.hold = end, p.latencyHold(end.Sub(p.lastSend))
}

// latencyHold is how long after a request that took d the latency term holds the next send, never over
// the largest duration.
func (p *pacer) latencyHold(d time.Duration) time.Duration {
	f := time.Duration(p.lim.LatencyFactor)
	if f > 0 && d > math.MaxInt64/f {
		return math.MaxInt64
	}
	return d * f
}

// remaining is the time left at now before --max-runtime.
func (p *pacer) remaining(now time.Time) time.Duration {
	return p.lim.MaxRuntime - p.carried - now.Sub(p.start)
}

// bound cuts a wait of d at now to the runtime left when bounded, and gives the stop that comes of it: a
// wait that would reach the cap is the last. The logout's wait is not bounded.
func (p *pacer) bound(now time.Time, d time.Duration, bounded bool) (time.Duration, *stop) {
	if left := p.remaining(now); bounded && d >= left {
		return left, stopped(capdir.StopMaxRuntime)
	}
	return d, nil
}

// backoff is the base doubled once for each failure in a row before this one, never over the cap.
func (p *pacer) backoff() time.Duration {
	w := p.lim.BackoffBase
	for range p.fails {
		w += min(w, p.lim.BackoffCap-w) // doubled, to the cap, with no overflow
	}
	p.fails++
	return min(w, p.lim.BackoffCap)
}

// fell starts the unhealthy time at now, unless one is running.
func (p *pacer) fell(now time.Time) {
	if p.sick.IsZero() {
		p.sick = now
	}
}

// retreat is the wait before the next check of the root at now, once rep has failed: the longest of the
// back-off, rep's Retry-After and the pacing, and whether only the latency term made it so. The stop is
// that the wait would use up the unhealthy time, or that no runtime is left.
func (p *pacer) retreat(now time.Time, rep reply) (wait time.Duration, byLatency bool, st *stop) {
	back := p.backoff()
	interval, latency := p.pacing(now, false)
	after := max(back, retryAfter(rep))
	wait = max(after, interval, latency)
	if wait >= p.lim.MaxUnhealthy-p.unhealthy-now.Sub(p.sick) {
		p.recovery = min(after, p.lim.BackoffCap)
		return 0, false, stopped(capdir.StopUnhealthyTime)
	}
	if p.remaining(now) <= 0 {
		return 0, false, stopped(capdir.StopMaxRuntime)
	}
	return wait, latency > max(after, interval), nil
}

// healed ends the unhealthy time that has run until now.
func (p *pacer) healed(now time.Time) {
	p.unhealthy += now.Sub(p.sick)
	p.sick = time.Time{}
}

// gaveUp sets the wait the logout takes after the failed check, which was the last allowed.
func (p *pacer) gaveUp(check reply) {
	p.recovery = min(max(p.backoff(), retryAfter(check)), p.lim.BackoffCap)
}

// settle takes the answer to a GET that is no failure: an error answer counts toward the error run and an
// answer that was sent ends it, and the failures in a row. A 401, a 5xx not taken as an error answer and a
// reply whose body could not be written (unwritten) leave both alone. It reports whether the run fired.
func (p *pacer) settle(rep reply, unwritten bool) bool {
	head := cmp.Or(rep.resp, rep.partial)
	switch {
	case unwritten, head != nil && (head.Status == http.StatusUnauthorized || head.Status/100 == 5 && !erred(rep)):
	case erred(rep):
		if p.errRun++; p.errRun >= p.lim.ErrorRun {
			p.errRun = 0
			return true
		}
	case rep.sent:
		p.fails, p.errRun = 0, 0
	}
	return false
}

// failure says whether rep is one the load contract backs off from: a 503 or 429, a timeout whenever
// it came, or no whole head for any reason but a malformed answer, unless that one's status line read
// 503 or 429. A BMC under strain fails in ways no list of errors foresees, so any other is taken for one.
func failure(rep reply) bool {
	if resp := rep.resp; resp != nil {
		return overloaded(resp) || errors.Is(rep.err, wire.ErrTimeout)
	}
	if errors.Is(rep.err, wire.ErrMalformed) {
		return rep.partial != nil && overloaded(rep.partial)
	}
	return rep.err != nil
}

func overloaded(head *wire.Response) bool {
	return head.Status == http.StatusServiceUnavailable || head.Status == http.StatusTooManyRequests
}

// erred says whether rep, which is no failure, is an error answer: a 5xx, or any status but a 4xx with
// its body cut short or the answer malformed, unless the body was over the cap or an event stream.
func erred(rep reply) bool {
	head := cmp.Or(rep.resp, rep.partial)
	switch {
	case head != nil && head.Status/100 == 4, errors.Is(rep.err, errEventStream), errors.Is(rep.err, wire.ErrBodyOver):
		return false
	case rep.resp != nil && rep.resp.Status/100 == 5:
		return true
	}
	return rep.err != nil
}

// retryAfter reads the first Retry-After of a 503 or 429, a malformed one's among the fields read whole
// before it broke: digits alone as seconds, or an HTTP date against the answer's own Date; anything else
// is no wait.
func retryAfter(rep reply) time.Duration {
	head := rep.resp
	if head == nil && errors.Is(rep.err, wire.ErrMalformed) {
		head = rep.partial
	}
	if head == nil || !overloaded(head) {
		return 0
	}
	v, _ := wire.Get(head.Headers, "Retry-After")
	if v != "" && strings.Trim(v, "0123456789") == "" {
		n, _ := strconv.ParseUint(v, 10, 64) // only a range error, which gives the largest
		if n > math.MaxInt64/uint64(time.Second) {
			return math.MaxInt64
		}
		return time.Duration(n) * time.Second
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	d, _ := wire.Get(head.Headers, "Date")
	date, err := http.ParseTime(d)
	if err != nil {
		return 0
	}
	return max(0, t.Sub(date))
}
