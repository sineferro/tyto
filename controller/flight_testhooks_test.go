// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
)

func TestFinishLetsGo(t *testing.T) {
	t.Run("finish lets go of the claim before the run shows ended", func(t *testing.T) {
		s := &Sim{updates: newUpdating(), clk: clock.NewDriven(time.Unix(0, 0))}
		l := NewLedger()
		id := l.begin("bmc", "push", s.clk.Now())
		if _, ok := s.updates.claim(id); !ok {
			t.Fatal("a free controller refused the claim")
		}
		f := &flight{run: id, phase: PhaseApply, cfg: &Update{Ledger: l}}
		s.updates.begin(f, task{id: 1, running: true})
		held := -1
		defer OnEnd(func() { held = s.updates.claimed })()
		s.updates.mu.Lock()
		s.finish(s.updates, f, RunCompleted, PhaseDone, nil)
		s.updates.mu.Unlock()
		if held != 0 {
			t.Errorf("as the run showed ended the claim was held by run %d, want none", held)
		}
	})
}
