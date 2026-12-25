// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"testing"
	"testing/synctest"

	"github.com/sineferro/roost/testing/machines"
)

// A release node starts, and its operator takes a snapshot of it: in a release nothing refuses either.
func TestReleaseNodeSnapshots(t *testing.T) {
	s := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch)
	if code, body := adminSend(t, s.r.n, "GET", "/admin/v1/snapshot", ""); code != 200 || body == "" {
		t.Errorf("a snapshot = %d %q, want 200 and the snapshot", code, body)
	}
}

// A release node times and pauses its lives on the wall clock, which nothing has to advance: on a clock that stood
// still, a node whose lives kept crashing would never start the next one. The bubble's time is the wall clock's.
func TestLivesPauseOnTheWallClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wall := livesClock()
		start := wall.Now()
		if !pause(t.Context(), wall, restartPause(9)) {
			t.Fatal("the pause ended with its context")
		}
		if waited := wall.Now().Sub(start); waited != restartPause(9) {
			t.Errorf("the pause took %v, want %v", waited, restartPause(9))
		}
	})
}
