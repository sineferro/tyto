// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// A batch of no events changes nothing the reports follow and the batches after it are still taken.
func TestReportsTakeAnEmptyBatch(t *testing.T) {
	at := time.Unix(100, 0)
	off := machine.Event{Seq: 7, Change: machine.Change{Key: statekey.UnitPower,
		Value: machine.Value{Text: statekey.ACOff, Validity: machine.Valid}}}
	r := &Reports{m: &history{batches: []machine.Batch{{At: at}, {At: at, Events: []machine.Event{off}}}, whole: true},
		clk: clock.NewDriven(at), entries: map[string]*entry{}, follows: map[statekey.Key]bool{statekey.UnitPower: true},
		sources: map[statekey.Key]machine.Value{}}
	r.sync()
	if !r.dark() || r.seq != 7 {
		t.Errorf("after an empty batch and the loss of AC, dark %t at %d, want true at 7", r.dark(), r.seq)
	}
}

// Where the machine dropped history, the entries not read since it was last followed hold what was due by then.
func TestReportsKeepRefreshesDueBeforeDroppedHistory(t *testing.T) {
	at := time.Unix(100, 0)
	clk := clock.NewDriven(at)
	value := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	state := map[statekey.Key]machine.Value{statekey.Quantity("qx"): value("1"), statekey.Quantity("qy"): value("1")}
	m := machinetest.New(clk, state)
	r, err := NewReports(m, clk, []Entry{{ID: "x", Of: "qx", Every: time.Second, Captured: at},
		{ID: "y", Of: "qy", Every: time.Second, Captured: at}})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	r.Read("y")
	clk.Advance(time.Second / 2)
	m.Publish(machine.Command{}, machine.Change{Key: statekey.Quantity("qx"), Value: value("2")})
	m.Forget(m.View().Seq())
	if v, shown, _ := r.Read("x"); v.Text != "1" || !shown.Equal(at.Add(time.Second)) {
		t.Errorf("x is %q of %v, want the value the refresh before the drop read", v.Text, shown)
	}
	clk.Advance(time.Second / 2)
	if v, _, _ := r.Read("x"); v.Text != "2" {
		t.Errorf("x is %q at the next refresh, want the present value", v.Text)
	}
}

// A halted report takes no refresh on any instant the node's clock can reach.
func TestReportsHaltedToTheClocksEnd(t *testing.T) {
	at := nodeclock.Last.Add(-time.Hour)
	clk := clock.NewDriven(at)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{statekey.Quantity("q"): {Text: "1", Validity: machine.Valid}})
	r, err := NewReports(m, clk, []Entry{{ID: "x", Of: "q", Every: time.Second, Captured: at}})
	if err != nil {
		t.Fatal(err)
	}
	r.Halt()
	clk.Advance(time.Hour)
	if _, shown, _ := r.Read("x"); !shown.Equal(at) {
		t.Errorf("a halted entry refreshed at %v", shown)
	}
}
