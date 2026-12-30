// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"time"

	"github.com/sineferro/libhootl/clock"
)

// settler is a node as the wait for it to come to rest sees it: whether it has, and a channel closed at its next change.
type settler interface {
	Settled() (bool, <-chan struct{})
}

// waitSettled returns once s is settled, or by has passed on clk, whichever is first, and never later than by: an act of
// the clock's advance on a node whose clock is real, where nothing can be moved forward. A node that is settled to begin
// with is waited on until it next changes, for its guest may act at any time and the machine cannot say when: the wait
// then ends at that change. It waits on the node's changes and on one timer, never by polling.
func waitSettled(ctx context.Context, clk clock.Clock, s settler, by time.Duration) error {
	if by <= 0 {
		return nil
	}
	settled, changed := s.Settled()
	rested := settled
	end := clk.NewTimer(by)
	defer end.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end.C():
			return nil
		case <-changed:
		}
		if settled, changed = s.Settled(); settled || rested {
			return nil
		}
	}
}

// waitOut returns once by has passed on clk, or with the context's error where it ends first.
func waitOut(ctx context.Context, clk clock.Clock, by time.Duration) error {
	end := clk.NewTimer(by)
	defer end.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-end.C():
		return nil
	}
}
