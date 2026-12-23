// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/machine"
)

// A batch of no events changes nothing the reports follow and the batches after it are still taken.
func TestReportsTakeAnEmptyBatch(t *testing.T) {
	at := time.Unix(100, 0)
	off := machine.Event{Seq: 7, Change: machine.Change{Key: machine.UnitPower,
		Value: machine.Value{Text: machine.ACOff, Validity: machine.Valid}}}
	r := &Reports{m: &history{batches: []machine.Batch{{At: at}, {At: at, Events: []machine.Event{off}}}, whole: true},
		clk: clock.NewDriven(at), entries: map[string]*entry{}, follows: map[machine.Key]bool{machine.UnitPower: true},
		sources: map[machine.Key]machine.Value{}}
	r.sync()
	if !r.dark() || r.seq != 7 {
		t.Errorf("after an empty batch and the loss of AC, dark %t at %d, want true at 7", r.dark(), r.seq)
	}
}
