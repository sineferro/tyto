// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/libhootl/clock"
)

func TestAsk(t *testing.T) {
	other := errors.New("another")
	hangs := func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() }
	for _, c := range []struct {
		name    string
		caller  time.Duration // when it gives up
		request func(context.Context) (int, error)
		took    time.Duration
		want    int
		err     error
	}{
		{"answered", time.Hour, func(context.Context) (int, error) { return 7, nil }, 0, 7, nil},
		{"failed", time.Hour, func(context.Context) (int, error) { return 0, other }, 0, 0, other},
		{"no answer in time", time.Hour, hangs, time.Minute, 0, errLate},
		{"given up by its caller", time.Second, hangs, time.Second, 0, context.Canceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				defer time.AfterFunc(c.caller, cancel).Stop()
				from := time.Now()
				got, err := Ask(ctx, clock.Real(), time.Minute, c.request)
				if took := time.Since(from); got != c.want || err != c.err || took != c.took {
					t.Errorf("after %v it gave %d, %v; want %d, %v after %v", took, got, err, c.want, c.err, c.took)
				}
			})
		})
	}
}
