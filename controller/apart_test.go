// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"testing"

	"github.com/sineferro/tyto/machine"
)

// A batch of no events moves nothing and the batches after it are still taken.
func TestApartTakesAnEmptyBatch(t *testing.T) {
	const k = machine.Key("f:p.x")
	moved := machine.Event{Seq: 5, Change: machine.Change{Key: k, Value: machine.Value{Text: "moved", Validity: machine.Valid}}}
	a := &apart{m: &history{batches: []machine.Batch{{}, {Events: []machine.Event{moved}}}, whole: true},
		until: map[machine.Key]string{k: "captured"}, moved: map[machine.Key]bool{}}
	a.sync()
	if !a.moved[k] || a.seq != 5 {
		t.Errorf("after an empty batch and a move, moved %t at %d, want true at 5", a.moved[k], a.seq)
	}
}
