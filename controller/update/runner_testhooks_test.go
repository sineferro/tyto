// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package update

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
)

func TestFinishLetsGo(t *testing.T) {
	t.Run("finish lets go of the claim before the run shows ended", func(t *testing.T) {
		l, clk := NewLedger(), clock.NewDriven(time.Unix(0, 0))
		r := New(Controller{ID: "bmc", Clock: clk, Tell: shown}, &Config{Ledger: l})
		id := r.Begin("push", clk.Now())
		if _, ok := r.Claim(id); !ok {
			t.Fatal("a free controller refused the claim")
		}
		f := &flight{run: id, phase: PhaseApply, cfg: r.cfg}
		r.begin(f, Task{ID: 1, Running: true})
		held := -1
		defer OnEnd(func() { held = r.claimed })()
		r.mu.Lock()
		r.finish(f, RunCompleted, PhaseDone, nil)
		r.mu.Unlock()
		if held != 0 {
			t.Errorf("as the run showed ended the claim was held by run %d, want none", held)
		}
	})
}
