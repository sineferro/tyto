// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/libhootl/qemu/devices/espi"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// computerOf is a machine of one computer, which is on, until the test ends.
func computerOf(t *testing.T) Machine {
	t.Helper()
	return remembering(t, 1<<10)
}

// remembering is computerOf whose machine keeps so many batches.
func remembering(t *testing.T, batches int) Machine {
	t.Helper()
	const p = "propagate"
	m, err := machine.New(machine.Config{SKU: "neutral", Clock: clock.NewDriven(time.Unix(0, 0)), History: batches,
		Hardware: &platform.Hardware{SKU: "neutral", Computers: map[string]platform.Computer{"host": {}},
			Components: map[string]platform.Component{"card": {Kind: "card"}},
			Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed": {External: true}}},
			Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
			Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion},
				ParentEvents: map[string]string{
					"ac-loss": p, "ac-restore": p, "host-reset": p, "dc-cycle": p, "ac-cycle": p}}}},
		State: map[statekey.Key]machine.Value{
			statekey.UnitPower: {Text: statekey.Main, Validity: machine.Valid},
			statekey.Region("host", statekey.PowerRegion): {Text: statekey.PowerOn, Validity: machine.Valid}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	return Machine{Core: m, Computer: "host"}
}

// waited is a context that tells as something waits for its end.
type waited struct {
	context.Context
	told func()
}

func (w waited) Done() <-chan struct{} { w.told(); return w.Context.Done() }

func resets(t *testing.T, mo Machine) {
	t.Helper()
	c := machine.Command{From: machine.Source{Kind: machine.Operator}, Act: machine.Reset{Target: "host", Class: machine.DCCycle}}
	if r := mo.Do(c); r.Outcome != machine.Applied {
		t.Fatalf("a cycle: %+v", r)
	}
}

// What waits for the wires to be set to a machine goes on where that machine was restored, and where the node runs another.
func TestWiresReached(t *testing.T) {
	first, second := computerOf(t), computerOf(t)
	var now atomic.Pointer[Machine]
	now.Store(&first)
	e := &Controller{c: &emulated.Controller{}, wires: newWires(), node: Node{Machine: func() Machine { return *now.Load() }}}
	ctx, cancel := context.WithCancel(t.Context())
	e.fed.Go(func() { e.followComputer(ctx, func(espi.Computer) {}) })
	t.Cleanup(func() { cancel(); e.fed.Wait() })
	// reached is closed as the wait is over, and waits as it has begun.
	reached := func(mo Machine, seq uint64) (over, waits <-chan struct{}) {
		done, began := make(chan struct{}), make(chan struct{})
		in := waited{ctx, sync.OnceFunc(func() { close(began) })}
		go func() { defer close(done); e.wires.reached(in, mo.Core, seq) }()
		return done, began
	}
	ends := func(what string, done <-chan struct{}) {
		t.Helper()
		await.Within(t, done, what+": the end of the wait")
	}
	over := func(mo Machine, seq uint64) <-chan struct{} { done, _ := reached(mo, seq); return done }
	var snap bytes.Buffer
	if err := first.Save(&snap, nil); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		resets(t, first)
	}
	before := first.View().Seq()
	ends("reset", over(first, before))
	img, err := first.Prepare(&snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Install(img, nil); err != nil {
		t.Fatal(err)
	}
	after := first.View()
	if v, _ := after.Value(statekey.Region("host", statekey.Resets)); after.Seq() <= before || v.Text == "3" {
		t.Errorf("restored it is at %d with %s resets, after %d", after.Seq(), v.Text, before)
	}
	ends("restored", over(first, after.Seq()))

	early, waits := reached(second, second.View().Seq())
	late, too := reached(first, first.View().Seq()+1) // which the machine stops before
	for _, began := range []<-chan struct{}{waits, too} {
		await.Within(t, began, "a wait for what the wires are not set to")
	}
	now.Store(&second)
	first.Stop()
	ends("the machine that the node runs now", early)
	ends("a machine that the node ran before", late)
	ends("the same, asked for later", over(first, first.View().Seq()+1))
	resets(t, second)
	ends("reset after it", over(second, second.View().Seq()))
}

// What the machine did in batches that it has no more shows as one reset, where there was one, and as one power cycle, where
// there was one.
func TestWiresAfterLostBatches(t *testing.T) {
	reset := machine.Reset{Target: "host", Class: machine.HostReset}
	cycle := machine.Reset{Target: "host", Class: machine.DCCycle}
	card := func(health string) machine.Act { return machine.Condition{Component: "card", Health: health} }
	for name, c := range map[string]struct {
		acts           []machine.Act
		resets, cycles uint64
	}{
		"resets":                         {[]machine.Act{reset, reset, reset}, 1, 0},
		"power cycles":                   {[]machine.Act{cycle, cycle, cycle}, 1, 1},
		"a power cycle, and then others": {[]machine.Act{cycle, reset, card(statekey.HealthWarning)}, 1, 1},
		"other events":                   {[]machine.Act{card(statekey.HealthWarning), card(statekey.HealthOK)}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			mo := remembering(t, 1)
			e := &Controller{wires: newWires(), node: Node{Machine: func() Machine { return mo }}}
			ctx, cancel := context.WithCancel(t.Context())
			var shown []espi.Computer
			e.followComputer(ctx, func(now espi.Computer) {
				if shown = append(shown, now); len(shown) > 1 {
					cancel()
					return
				}
				for _, act := range c.acts { // all of them before the machine is asked what it did
					r := mo.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: act})
					if r.Outcome != machine.Applied {
						t.Errorf("%+v: %+v", act, r)
					}
				}
			})
			if want := (espi.Computer{Power: espi.On, Resets: c.resets, Cycles: c.cycles}); len(shown) != 2 || shown[1] != want {
				t.Errorf("the wires were set to %+v, want %+v at last", shown, want)
			}
		})
	}
}

// A code whose machine the wires are never set to is held for a second, and no longer.
func TestCodeHeld(t *testing.T) {
	mo, clk := computerOf(t), clocktest.NewSpy(time.Unix(0, 0))
	e := &Controller{wires: newWires(), clk: clk}
	done := make(chan struct{})
	go func() { defer close(done); e.holdCode(t.Context(), mo, 0) }()
	clk.AwaitArms(t, time.Second, 1)
	clk.Advance(time.Second - 1)
	select {
	case <-done:
		t.Fatal("the code was not held for a second")
	default:
	}
	clk.Advance(1)
	await.Within(t, done, "the end of the hold after a second")
}
