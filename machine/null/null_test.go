// SPDX-License-Identifier: BSD-3-Clause

package null_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

func TestSnapshot(t *testing.T) {
	epoch := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clk := clock.NewDriven(epoch)
	m := null.New(clk)
	first := m.View()
	if got := first.Now(); !got.Equal(epoch) {
		t.Fatalf("a snapshot reads %v, want the node clock's %v", got, epoch)
	}
	clk.Advance(90 * time.Second)
	if got := first.Now(); !got.Equal(epoch) {
		t.Errorf("a snapshot taken before the clock moved reads %v, want its own instant %v", got, epoch)
	}
	if got, want := m.View().Now(), epoch.Add(90*time.Second); !got.Equal(want) {
		t.Errorf("a snapshot taken after the clock moved reads %v, want %v", got, want)
	}
}

func TestNothingToWrite(t *testing.T) {
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	m := null.New(clk)
	for _, act := range []machine.Act{machine.Power{Computer: "host", Op: machine.On}, machine.Feed{Feed: "feed-a"},
		machine.SetSignal{Quantity: "gpu1.temp0", Text: "40"}} {
		if got := m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: act}); got.Outcome != machine.Invalid {
			t.Errorf("Do(%#v) = %+v, want invalid: the replay modes hold no machine state", act, got)
		}
	}
	s := m.View()
	if s.Seq() != 0 {
		t.Errorf("Seq = %d after refused commands, want 0", s.Seq())
	}
	if v, ok := s.Value(statekey.Region("host", statekey.PowerRegion)); ok {
		t.Errorf("host power = %+v, want no value", v)
	}
	if batches, more, ok := m.Events(0); len(batches) != 0 || more != nil || !ok {
		t.Errorf("Events(0) = %v, %v, %v; want nothing, no channel, and nothing dropped", batches, more, ok)
	}
}
