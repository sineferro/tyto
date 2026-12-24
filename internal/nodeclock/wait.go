// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"context"
	"time"

	"github.com/sineferro/roost/clock"
)

// Wait waits until d has passed on c, or until ctx ends, whose error it then gives.
func Wait(ctx context.Context, c clock.Clock, d time.Duration) error {
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
