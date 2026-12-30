// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"context"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine/machinetest"
)

func TestJudgedInTurnLetsGo(t *testing.T) {
	t.Run("an update the controller went down under lets go of the claim before its run shows abandoned", func(t *testing.T) {
		clk := clock.NewDriven(time.Unix(0, 0))
		s := &Sim{id: "bmc", clk: clk, m: machinetest.New(clk, nil), holding: true,
			writeRules: &Writes{Update: &update.Config{Ledger: update.NewLedger()}}}
		s.updates = s.newUpdates(s.writeRules.Update)
		id := s.updates.Begin("push", clk.Now())
		epoch, ok := s.updates.Claim(id)
		if !ok {
			t.Fatal("a free controller refused the claim")
		}
		ended, free := false, false
		defer update.OnEnd(func() {
			ended = true
			_, free = s.updates.Claim(id + 1)
		})()
		if a := s.judgedInTurn(context.Background(), &Request{}, id, epoch, update.Digest{}, nil, clk.Now()); !a.Unanswered {
			t.Errorf("an update the controller went down under answered %d, want none", a.Status)
		}
		if !ended || !free {
			t.Errorf("the run ended %v, and as it showed the controller was free %v, want both", ended, free)
		}
	})
}
