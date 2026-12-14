// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
)

func TestFinishLetsGo(t *testing.T) {
	t.Run("finish lets go of the claim before the run shows ended", func(t *testing.T) {
		s := &Sim{upd: newUpdating(), clk: clock.NewDriven(time.Unix(0, 0))}
		l := NewLedger()
		id := l.begin("bmc", "push", s.clk.Now())
		if _, ok := s.upd.claim(id); !ok {
			t.Fatal("a free controller refused the claim")
		}
		f := &flight{run: id, phase: PhaseApply, cfg: &Update{Ledger: l}}
		s.upd.begin(f, task{id: 1, running: true})
		held := -1
		defer OnEnd(func() { held = s.upd.claimed })()
		s.upd.mu.Lock()
		s.finish(s.upd, f, RunCompleted, PhaseDone, nil)
		s.upd.mu.Unlock()
		if held != 0 {
			t.Errorf("as the run showed ended the claim was held by run %d, want none", held)
		}
	})
}
