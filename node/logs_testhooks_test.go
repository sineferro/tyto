// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
)

// The logs hold the same whether the clock goes through some hours in one advance, on whose way the machine drops most of what it
// did from its history, or in many with a look at them after each. Nothing follows the machine here but what it has on its
// writer, as the life never begins.
func TestLogsKeepUpWithAnAdvance(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "gpu-node")
	logged := func(steps int) (out []string, whole bool) {
		t.Helper()
		n := modelServed(t, cfg).n
		l, _, err := n.compose(n.res, n.tree, n.model, 1)
		testkit.Must(t, err)
		testkit.Must(t, n.clk.SetScale(0))
		m, began := n.model.m, n.clk.Now()
		seq := m.View().Seq()
		// A dirty GPU under load is throttled again and again.
		m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.SetInputs{Inputs: []machine.SetInput{
			{Quantity: "gpu1.load", Text: "1"}, {Quantity: "gpu1.foul", Text: "2.5"}, {Quantity: "chassis.inlet", Text: "15"}}}})
		for range steps {
			testkit.Must(t, n.clk.Advance(3*time.Hour/time.Duration(steps)))
			out = nil
			for _, e := range l.ctl.LoggedAlarms(m.View()) {
				out = append(out, e.At.Sub(began).String()+" "+e.Path+" "+e.Message)
			}
		}
		_, _, whole = m.Events(seq)
		return out, whole
	}
	once, whole := logged(1)
	many, _ := logged(36)
	if whole || len(many) == 0 {
		t.Fatalf("the machine has all that it did: %v, and the logs hold %d entries: this shows nothing", whole, len(many))
	}
	if !slices.Equal(once, many) {
		t.Errorf("after one advance the logs hold %d entries\n%q\nand after many %d\n%q", len(once), once, len(many), many)
	}
}
