// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/machine"
)

func TestState(t *testing.T) {
	m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: clock.NewDriven(epoch)})
	in, held := m.State()
	if want := holding(t, m); len(held) != len(want) || len(want) == 0 {
		t.Fatalf("the state holds %d keys, want the snapshot's %d", len(held), len(want))
	}
	for i, c := range held {
		if v, ok := in.Value(c.Key); !ok || v != c.Value || c.Gone || i > 0 && held[i-1].Key >= c.Key {
			t.Errorf("key %d is %+v, want in order what the instant holds, %+v %v", i, c, v, ok)
		}
	}
}

// A view held across commits reads every key as it did when taken, however many steps the machine takes after.
func TestHeldView(t *testing.T) {
	clk := clock.NewDriven(epoch)
	m := build(t, rigOpts{clk: clk, hw: manyHardware(64, noised), state: sigOn()})
	clk.Advance(time.Second)
	held, want := m.View(), holding(t, m)
	applied(t, m, gpuGone, cmd(operator, machine.SetSignal{Quantity: "psu1.out", Text: "11.5"}))
	clk.Advance(time.Minute)
	applied(t, m, gpuBack)
	clk.Advance(time.Minute)
	if maps.Equal(holding(t, m), want) {
		t.Fatal("the machine took no step that changed it")
	}
	for k, v := range want {
		if got, ok := held.Value(k); !ok || got != v {
			t.Errorf("%s reads %+v, %v; it read %+v", k, got, ok, v)
		}
	}
	if got, ok := held.Value(gpuAbsent); ok {
		t.Errorf("%s reads %+v, set only after the view was taken", gpuAbsent, got)
	}
}
