// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/clocktest"
)

func TestWait(t *testing.T) {
	c := clock.NewDriven(clocktest.Epoch)
	ctx, cancel := context.WithCancel(t.Context())
	got := make(chan error)
	wait := func() {
		go func() { got <- Wait(ctx, c, time.Second) }()
		if err := c.BlockUntil(1, 2*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	wait()
	c.Advance(time.Second)
	if err := <-got; err != nil {
		t.Errorf("a wait that passed: %v", err)
	}
	wait()
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) || c.Waiters() != 0 {
		t.Errorf("a wait cut short: %v, with %d timers left", err, c.Waiters())
	}
}
