// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// Whatever acts brought a machine to a state, a machine like it that takes the state back goes on as the first does: nothing that
// steers a machine is missing from its snapshot.
func TestRestoredGoesOnTheSame(t *testing.T) {
	t.Parallel()
	const after = 10 // the steps that both machines take from the snapshot
	opts := func(seed uint64, clk clock.Clock) rigOpts {
		st := powered()
		for _, p := range []string{"psu1", "psu2", "blower"} {
			st[statekey.Slot(p, "fw", statekey.Active)] = valid("1.0")
		}
		st[statekey.Serial("gpu1")] = valid("S1")
		resets := map[machine.ResetClass]time.Duration{machine.HostReset: 2 * time.Second, machine.DCCycle: 4 * time.Second,
			machine.ACCycle: 5 * time.Second}
		return rigOpts{state: st, clk: clk, seed: seed, hosts: none(machine.OSDelays),
			supplied: []string{"psu1", "psu2", "blower"},
			delays:   map[string]machine.Delays{"host": {On: 2 * time.Second, Off: 3 * time.Second, Resets: resets}}}
	}
	goesOnTheSame(t, after, feedAct, func(seed uint64, clk clock.Clock) *machine.Core {
		return onFeeds(t, manyFed(), opts(seed, clk))
	})
}

// So does one of two computers whose AC comes back a while after it went.
func TestRestoredTwinsGoOnTheSame(t *testing.T) {
	t.Parallel()
	each := machine.Delays{On: 2 * time.Second, Off: 3 * time.Second, Resets: map[machine.ResetClass]time.Duration{
		machine.DCCycle: 4 * time.Second, machine.ACCycle: 5 * time.Second}}
	hw := func() *platform.Hardware {
		hw := twinHardware()
		hw.Statechart["arm"] = chart("", []string{statekey.PowerRegion},
			map[string]string{"ac-loss": "propagate", "ac-restore": "power-on"}, nil)
		return hw
	}
	act := func(r *rand.Rand) machine.Command {
		computer := pick(r, "host", "arm")
		switch from := pick(r, bmc, operator); r.IntN(5) {
		case 0:
			return cmd(operator, machine.Feed{Feed: "feed-a", On: r.IntN(3) > 0})
		case 1, 2:
			return cmd(from, machine.Reset{Target: computer, Class: pick(r, machine.DCCycle, machine.ACCycle)})
		default:
			return cmd(from, machine.Power{Computer: computer, Op: pick(r, machine.On, machine.Off)})
		}
	}
	goesOnTheSame(t, 10, act, func(seed uint64, clk clock.Clock) *machine.Core {
		return build(t, rigOpts{hw: hw(), state: twinOff(), seed: seed, clk: clk,
			delays: map[string]machine.Delays{"host": each, "arm": each}})
	})
}

// goesOnTheSame takes a snapshot of a machine that made gives after steps that act gives, and requires that another one with it
// does the same in after more.
func goesOnTheSame(t *testing.T, after int, act func(*rand.Rand) machine.Command,
	made func(seed uint64, clk clock.Clock) *machine.Core) {
	t.Helper()
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 1))
		clk := clock.NewDriven(epoch)
		m := made(seed, clk)
		var walked []string
		step := func() (machine.Command, time.Duration) {
			c, d := act(r), time.Duration(r.IntN(4))*time.Second
			walked = append(walked, fmt.Sprintf("%s %T%+v, then %s", c.From.Kind, c.Act, c.Act, d))
			return c, d
		}
		for range 5 + r.IntN(15) {
			c, d := step()
			m.Do(c)
			clk.Advance(d)
		}
		blob := saved(t, m)
		walked = append(walked, "the snapshot")
		twinClk := clock.NewDriven(clk.Now())
		twin := made(seed+1, twinClk)
		mustRestore(t, twin, blob)
		keptAsAnew(t, twin)
		if again := saved(t, twin); !bytes.Equal(again, blob) {
			t.Fatalf("seed %d: saved again it differs:\n%s\n%s\nafter\n%q", seed, blob, again, walked)
		}
		for range after {
			c, d := step()
			did := func(m *machine.Core, clk *clock.Driven) outcome {
				seq := m.View().Seq()
				o := outcome{results: []machine.Result{m.Do(c)}}
				clk.Advance(d)
				for _, b := range since(t, m, seq) {
					o.batches = append(o.batches, batch(b.Cause, b.At, changes(b)...))
				}
				return o
			}
			if first, second := did(m, clk), did(twin, twinClk); !reflect.DeepEqual(first, second) {
				t.Fatalf("seed %d: the machine does\n%+v\nand the restored one\n%+v\nafter\n%q", seed, first, second, walked)
			}
		}
		keptAsAnew(t, twin)
		if first, second := saved(t, m), saved(t, twin); !bytes.Equal(first, second) {
			t.Fatalf("seed %d: at the end the two differ:\n%s\n%s\nafter\n%q", seed, first, second, walked)
		}
	}
}

// feedAct is anyAct, or as often an act on the feeds and what they feed.
func feedAct(r *rand.Rand) machine.Command {
	part := pick(r, "psu1", "psu2", "psu3", "blower", "psufan")
	switch r.IntN(8) {
	case 0, 1:
		return cmd(operator, machine.Feed{Feed: pick(r, "feed-a", "feed-b", "feed-c"), On: r.IntN(2) == 0})
	case 2:
		return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent, Clear: r.IntN(2) == 0})
	case 3:
		return stageImage(pick(r, "psu1", "psu2", "blower"), fmt.Sprint(2+r.IntN(3)))
	}
	return anyAct(r)
}
