// SPDX-License-Identifier: BSD-3-Clause

package machinetest_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	epoch    = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	hostPwr  = statekey.Region("host", statekey.PowerRegion)
	gpuTemp  = statekey.Quantity("gpu1.temp0")
	on       = machine.Value{Text: statekey.PowerOn, Validity: machine.Valid}
	off      = machine.Value{Text: statekey.PowerOff, Validity: machine.Valid}
	fromBMC  = machine.Source{Kind: machine.Controller, ID: "bmc"}
	powerOn  = machine.Command{From: fromBMC, Act: machine.Power{Computer: "host", Op: machine.On}}
	powerOff = machine.Command{From: fromBMC, Act: machine.Power{Computer: "host", Op: machine.Off}}
)

// hostPower turns the host on and off, refuses a second power-on, and answers a moot power-off with no change.
func hostPower(c machine.Command, s machine.Instant) (machine.Result, []machine.Change) {
	p, ok := c.Act.(machine.Power)
	if !ok {
		return machine.Result{Outcome: machine.Invalid}, nil
	}
	cur, _ := s.Value(hostPwr)
	switch {
	case p.Op == machine.On && cur.Text == statekey.PowerOn:
		return machine.Result{Outcome: machine.Refused, Constraint: "already-on"}, nil
	case p.Op == machine.On:
		return machine.Result{Outcome: machine.Applied}, []machine.Change{{Key: hostPwr, Value: on},
			{Key: gpuTemp, Value: machine.Value{Text: "44.5", Validity: machine.Valid}}}
	case cur.Text == statekey.PowerOff:
		return machine.Result{Outcome: machine.Applied}, nil
	}
	return machine.Result{Outcome: machine.Applied}, []machine.Change{{Key: hostPwr, Value: off},
		{Key: gpuTemp, Gone: true}}
}

func TestScripted(t *testing.T) {
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{hostPwr: off})
	before := m.View()
	t.Run("the initial state is served at sequence 0", func(t *testing.T) {
		if v, ok := before.Value(hostPwr); !ok || v != off || before.Seq() != 0 || !before.Now().Equal(epoch) {
			t.Errorf("view = %+v %v at %d, %v; want host off at 0, %v", v, ok, before.Seq(), before.Now(), epoch)
		}
		if v, ok := before.Value(gpuTemp); ok {
			t.Errorf("an unset key reads %+v, want nothing", v)
		}
	})
	t.Run("without a script every command is invalid and changes nothing", func(t *testing.T) {
		if got := m.Do(powerOn); got.Outcome != machine.Invalid {
			t.Errorf("Do = %+v, want invalid", got)
		}
		if b, _, _ := m.Events(0); len(b) != 0 || m.View().Seq() != 0 {
			t.Errorf("an unscripted command published %v", b)
		}
	})
	m.Script(hostPower)
	clk.Advance(time.Second)
	res := m.Do(powerOn)
	t.Run("an applied command's changes are one batch with its cause and instant", func(t *testing.T) {
		if res.Outcome != machine.Applied {
			t.Fatalf("Do = %+v, want applied", res)
		}
		want := []machine.Batch{{Cause: powerOn, At: epoch.Add(time.Second), Events: []machine.Event{
			{Seq: 1, Change: machine.Change{Key: hostPwr, Value: on}},
			{Seq: 2, Change: machine.Change{Key: gpuTemp, Value: machine.Value{Text: "44.5", Validity: machine.Valid}}},
		}}}
		if got, _, _ := m.Events(0); !reflect.DeepEqual(got, want) {
			t.Errorf("Events(0) = %+v, want %+v", got, want)
		}
		s := m.View()
		if v, _ := s.Value(hostPwr); v != on || s.Seq() != 2 {
			t.Errorf("after power-on the host reads %+v at %d, want on at 2", v, s.Seq())
		}
	})
	t.Run("a snapshot keeps its own instant and state", func(t *testing.T) {
		if v, _ := before.Value(hostPwr); v != off || before.Seq() != 0 || !before.Now().Equal(epoch) {
			t.Errorf("the first snapshot now reads %+v at %d, %v", v, before.Seq(), before.Now())
		}
	})
	t.Run("a refused command changes nothing and publishes nothing", func(t *testing.T) {
		if got := m.Do(powerOn); got != (machine.Result{Outcome: machine.Refused, Constraint: "already-on"}) {
			t.Errorf("a second power-on = %+v, want refused by already-on", got)
		}
		if got, _, _ := m.Events(2); len(got) != 0 {
			t.Errorf("Events(2) = %+v, want none", got)
		}
	})
	_, more, _ := m.Events(2)
	m.Do(powerOff)
	t.Run("a later batch closes the channel and removes what is gone", func(t *testing.T) {
		select {
		case <-more:
		default:
			t.Fatal("the channel from Events(2) is still open after a batch was published")
		}
		got, _, _ := m.Events(2)
		if len(got) != 1 || got[0].Events[0].Seq != 3 || !got[0].Events[1].Gone {
			t.Fatalf("Events(2) = %+v, want the power-off batch from sequence 3", got)
		}
		if v, ok := m.View().Value(gpuTemp); ok {
			t.Errorf("a removed key reads %+v", v)
		}
		if all, _, _ := m.Events(0); len(all) != 2 {
			t.Errorf("Events(0) = %d batches, want 2", len(all))
		}
	})
	_, more, _ = m.Events(4)
	t.Run("an applied command that changes nothing publishes no batch", func(t *testing.T) {
		if got := m.Do(powerOff); got.Outcome != machine.Applied {
			t.Fatalf("a moot power-off = %+v, want applied", got)
		}
		if got, _, _ := m.Events(4); len(got) != 0 || m.View().Seq() != 4 {
			t.Errorf("a moot command published %+v", got)
		}
		select {
		case <-more:
			t.Error("the channel closed though nothing was published")
		default:
		}
	})
	t.Run("every command is recorded in order", func(t *testing.T) {
		m := machinetest.New(clock.NewDriven(epoch), map[statekey.Key]machine.Value{hostPwr: off})
		m.Script(hostPower)
		for _, c := range []machine.Command{powerOn, powerOn, powerOff, powerOff} {
			m.Do(c)
		}
		want := []machine.Command{powerOn, powerOn, powerOff, powerOff}
		if got := m.Commands(); !reflect.DeepEqual(got, want) {
			t.Errorf("Commands = %+v, want %+v", got, want)
		}
	})
	t.Run("a published batch takes the next sequence numbers", func(t *testing.T) {
		m := machinetest.New(clock.NewDriven(epoch), map[statekey.Key]machine.Value{hostPwr: off})
		tick := machine.Command{From: machine.Source{Kind: machine.Scheduler}}
		m.Publish(tick, machine.Change{Key: gpuTemp, Value: machine.Value{Validity: machine.Unpowered}})
		m.Publish(tick)
		got, _, _ := m.Events(0)
		if len(got) != 1 || got[0].Cause != tick || got[0].Events[0].Seq != 1 {
			t.Fatalf("Events(0) = %+v, want one scheduler batch at 1", got)
		}
		if v, _ := m.View().Value(gpuTemp); v.Validity != machine.Unpowered {
			t.Errorf("published value reads %+v", v)
		}
		if len(m.Commands()) != 0 {
			t.Error("a published batch was recorded as a command")
		}
	})
}

func TestScriptedRefusalsChangeNothing(t *testing.T) {
	m := machinetest.New(clock.NewDriven(epoch), nil)
	m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
		return machine.Result{Outcome: machine.Refused}, []machine.Change{{Key: hostPwr, Value: on}}
	})
	defer func() {
		if recover() == nil {
			t.Error("a script that changed state for a refused command went unnoticed")
		}
		if _, ok := m.View().Value(hostPwr); ok {
			t.Error("the refused command's change was applied")
		}
	}()
	m.Do(powerOn)
}

func TestScriptedHistory(t *testing.T) {
	m := machinetest.New(clock.NewDriven(epoch), nil)
	m.Publish(powerOn, machine.Change{Key: hostPwr, Value: on}, machine.Change{Key: gpuTemp, Value: on})
	m.Publish(powerOff, machine.Change{Key: hostPwr, Value: off})
	t.Run("an after in the middle of a batch returns that batch whole", func(t *testing.T) {
		got, _, ok := m.Events(1)
		if !ok || len(got) != 2 || got[0].Events[0].Seq != 1 || got[1].Events[0].Seq != 3 {
			t.Errorf("Events(1) = %+v, %v; want both batches, the first whole", got, ok)
		}
		if got, _, _ := m.Events(2); len(got) != 1 || got[0].Events[0].Seq != 3 {
			t.Errorf("Events(2) = %+v, want the second batch alone", got)
		}
	})
	m.Forget(2)
	t.Run("a read from before the history kept says batches were dropped", func(t *testing.T) {
		for _, after := range []uint64{0, 1} {
			if got, _, ok := m.Events(after); ok || len(got) != 1 || got[0].Events[0].Seq != 3 {
				t.Errorf("Events(%d) = %+v, %v; want the batch kept and not ok", after, got, ok)
			}
		}
	})
	t.Run("the last change of a key outlives the batch it was in", func(t *testing.T) {
		if got := m.LastChange(gpuTemp); got != 2 {
			t.Errorf("the last change is %d, want 2", got)
		}
	})
	t.Run("a read from within the history kept is whole", func(t *testing.T) {
		for _, after := range []uint64{2, 3} {
			if _, _, ok := m.Events(after); !ok {
				t.Errorf("Events(%d) says batches were dropped, but none after it were", after)
			}
		}
	})
}

func TestScriptedStop(t *testing.T) {
	m := machinetest.New(clock.NewDriven(epoch), nil)
	m.Script(hostPower)
	if got := m.Do(powerOn); got.Outcome != machine.Applied {
		t.Fatalf("Do before Stop = %+v, want applied", got)
	}
	_, held, _ := m.Events(m.View().Seq())
	select {
	case <-held:
		t.Fatal("the channel is closed before anything happened")
	default:
	}
	m.Stop()
	select {
	case <-held:
	default:
		t.Error("a channel handed out before Stop is still open")
	}
	if _, more, _ := m.Events(0); more != nil {
		t.Error("Events after Stop offers a channel for batches that will never come")
	}
	m.Publish(powerOff, machine.Change{Key: hostPwr, Value: off})
	if got := m.Do(powerOff); got.Outcome != machine.Invalid || got.Constraint != machine.Stopped {
		t.Errorf("Do after Stop = %+v, want invalid", got)
	}
	if v, _ := m.View().Value(hostPwr); v != on || m.View().Seq() != 2 {
		t.Errorf("a command after Stop changed the state: host %+v at %d", v, m.View().Seq())
	}
}

func TestScriptedSnapshotInstant(t *testing.T) {
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{hostPwr: off})
	m.Script(hostPower)
	t.Run("a snapshot after a clock step with no batch reads the clock", func(t *testing.T) {
		clk.Advance(time.Second)
		if now, at := m.View().Now(), epoch.Add(time.Second); !now.Equal(at) {
			t.Errorf("Now = %v, want the clock's %v", now, at)
		}
	})
	t.Run("a snapshot after a batch reads the clock, and the batch keeps its own instant", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, map[statekey.Key]machine.Value{hostPwr: off})
		m.Script(hostPower)
		clk.Advance(time.Second)
		m.Do(powerOn)
		clk.Advance(time.Second)
		if now, at := m.View().Now(), epoch.Add(2*time.Second); !now.Equal(at) {
			t.Errorf("Now = %v, want the clock's %v", now, at)
		}
		if b, _, _ := m.Events(0); len(b) != 1 || !b[0].At.Equal(epoch.Add(time.Second)) {
			t.Errorf("batches %+v, want the one at the instant of its Do", b)
		}
	})
}
