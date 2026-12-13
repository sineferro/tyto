// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"context"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// pace holds c back until the interval, the latency term and the second pass's delay allow it, and counts a
// wait that only the latency term makes longer than the other two.
func (s *state) pace(ctx context.Context, c call) *stop {
	d, byLatency := s.gap(s.r.Clock.Now(), c.method == "DELETE", c.unpaced)
	if d <= 0 {
		return nil
	}
	if byLatency {
		s.c.Guards.Latency++
	}
	return s.pause(ctx, d, !c.exempt)
}

// pause waits d on the run's clock. A signal ends it, and so does the runtime cap when bounded, which
// is what the logout's wait is not.
func (s *state) pause(ctx context.Context, d time.Duration, bounded bool) *stop {
	s.flush()
	d, st := s.bound(s.r.Clock.Now(), d, bounded)
	if d > 0 {
		t := s.r.Clock.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C():
		case <-ctx.Done():
			return stopped(capdir.StopSignal)
		}
	}
	return st
}

// recover waits, and checks the root, until a check passes, once a request has failed with rep.
func (s *state) recover(ctx context.Context, rep reply) *stop {
	s.fell(s.r.Clock.Now())
	for bad := 1; ; bad++ {
		if s.writeErr != nil {
			return s.writeErr
		}
		wait, byLatency, st := s.retreat(s.r.Clock.Now(), rep)
		if st != nil {
			return st
		}
		s.c.Guards.Backoff++
		if byLatency {
			s.c.Guards.Latency++
		}
		if st := s.pause(ctx, wait, true); st != nil {
			return st
		}
		check, st := s.do(ctx, call{phase: capdir.PhaseHealth, method: "GET", target: serviceRoot})
		if st != nil {
			return st
		}
		if check.resp != nil && check.resp.Status/100 == 2 && !failure(check) {
			s.healed(s.r.Clock.Now())
			return nil
		}
		if bad >= s.r.Limits.HealthFails {
			s.gaveUp(check)
			return stopped(capdir.StopUnhealthy)
		}
		rep = check
	}
}

// remaining is the time left before --max-runtime.
func (s *state) remaining() time.Duration { return s.pacer.remaining(s.r.Clock.Now()) }

// settle takes the answer to a GET that is no failure, and reports whether the error run fired.
func (s *state) settle(rep reply) bool {
	if !s.pacer.settle(rep, s.writeErr != nil) {
		return false
	}
	s.c.Guards.Errors++
	return true
}
