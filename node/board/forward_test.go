// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/nodeclock"
)

// A datagram held back no time at all is sent at once, on either clock a node runs on, and holds no room.
func TestDelayedPacketsNoDelay(t *testing.T) {
	t.Parallel()
	for name, clk := range map[string]clock.Clock{
		"driven": clock.NewDriven(time.Unix(0, 0)),
		"scaled": nodeclock.NewScaled(clock.NewDriven(time.Unix(0, 0))),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var h delayedPackets
			sent, done := 0, make(chan bool, 1)
			go func() { done <- h.after(clk, 0, func() { sent++ }) }()
			select {
			case room := <-done:
				if !room || sent != 1 {
					t.Errorf("a datagram held back no time: room %v, sent %d times, want it sent once", room, sent)
				}
			case <-time.After(time.Minute):
				t.Fatal("a datagram held back no time was never sent")
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.timers) != 0 {
				t.Errorf("%d datagrams are held after one sent at once, want none", len(h.timers))
			}
		})
	}
}
