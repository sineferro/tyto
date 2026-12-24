// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/machine/machinetest"
)

func TestJudgedInTurnLetsGo(t *testing.T) {
	t.Run("an update the controller went down under lets go of the claim before its run shows abandoned", func(t *testing.T) {
		clk := clock.NewDriven(time.Unix(0, 0))
		l := NewLedger()
		s := &Sim{updates: newUpdating(), clk: clk, m: machinetest.New(clk, nil), holding: true,
			writeRules: &Writes{Update: &Update{Ledger: l}}}
		id := l.begin("bmc", "push", clk.Now())
		epoch, ok := s.updates.claim(id)
		if !ok {
			t.Fatal("a free controller refused the claim")
		}
		held := -1
		defer OnEnd(func() { held = s.updates.claimed })()
		if a := s.judgedInTurn(context.Background(), &Request{}, id, epoch, [32]byte{}, nil, clk.Now()); !a.Unanswered {
			t.Errorf("an update the controller went down under answered %d, want none", a.Status)
		}
		if held != 0 {
			t.Errorf("as the run showed ended the claim was held by run %d, want none", held)
		}
	})
}
