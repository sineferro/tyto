// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// variedHardware is the signal rig with signals of every kind, and readers of them, on parts of every kind.
func variedHardware() *platform.Hardware {
	hw := sigHardware()
	maps.Copy(hw.Signals, map[string]platform.Signal{
		"gpu1.given":    {From: "25", Input: true},
		"gpu1.sum":      {From: "sum(gpu1.given, gpu1.flat, 0.5)"},
		"gpu1.flat":     {From: "noise(7.0, 0)"},
		"gpu1.mixed":    {From: "on(host.power, noise(3, 1), gpu1.given)"},
		"gpu1.rate":     {From: "counter(3)"},
		"gpu1.read":     {From: "gpu1.rate"},
		"gpu1.idle":     {From: "counter(0)"},
		"fan1.energy":   {From: "counter(fan1.power)"},
		"fan1.power":    {From: "noise(2.5, 0.25)"},
		"fan1.top":      {From: "sum(999999990, fan1.trim)"},
		"fan1.trim":     {From: "2"},
		"fan1.over":     {From: "sum(fan1.top, fan1.trim, -4)"},
		"psu1.errors":   {From: "1.5e-12"},
		"psu1.gated":    {From: "counter(on(host.power, psu1.rating, 0))"},
		"psu1.standing": {From: "sum(psu1.in, psu1.aux)"},
	})
	hw.Counters = map[string]platform.CounterRow{
		"gpu": {Signals: []string{"gpu1.rate", "gpu1.idle"}, Lives: platform.InMachine, ResetOn: []string{"power-off"}}}
	return hw
}

// limit gives variedHardware limits that its draws, its counts and its sums pass at times, and a health and a draw that go by
// them.
func limit(hw *platform.Hardware) {
	hw.Limits = map[string]platform.LimitRule{
		"hot":   {Of: "gpu1.temp", From: platform.Invented, UpperCaution: limitOf("41"), UpperCritical: limitOf("42")},
		"count": {Of: "gpu1.rate", From: platform.Invented, UpperFatal: limitOf("20"), LowerCaution: limitOf("3")},
		"given": {Of: "gpu1.sum", From: platform.Invented, LowerFatal: limitOf("0.5"), UpperCaution: limitOf("20"),
			Hysteresis: limitOf("1.5"), TurnsOff: map[string]string{statekey.LowerFatal: "host"}},
	}
	hw.Alarms = map[string]platform.Alarm{
		"hot-part": {When: platform.AlarmCause{Key: "l:gpu1.temp.upper-critical"}, Health: &platform.AlarmHealth{Of: "gpu1",
			Is: statekey.HealthCritical}}}
	hw.Signals["fan1.step"] = platform.Signal{From: "past(gpu1.temp.upper-caution, noise(80, 5), sum(gpu1.given, 40))"}
	hw.Signals["fan1.far"] = platform.Signal{From: "past(gpu1.rate.upper-fatal, 1, 0)"}
}

// TestSamplingAgain pins what a tick straight after another leaves out: the signals nothing can have changed, and no longer
// once anything is done to the machine.
func TestSamplingAgain(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: variedHardware(), state: sigOn()})
	h := &recorder{}
	m.Hook("bmc", h)
	sampled := func(id string) bool {
		clk.Advance(time.Second)
		return slices.Contains(h.told[len(h.told)-1].targets, statekey.Quantity(id))
	}
	for _, id := range []string{"psu1.rating", "gpu1.temp"} {
		if !sampled(id) {
			t.Errorf("the first tick leaves %s out", id)
		}
		m.Do(cmd(operator, machine.Freeze{Quantity: "fan1.rpm"}))
	}
	if !sampled("psu1.rating") {
		t.Error("a tick after a command leaves a constant out")
	}
	if sampled("psu1.rating") || !sampled("gpu1.temp") {
		t.Error("a tick straight after another samples a constant, or leaves out what draws")
	}
}

// TestSamplingAnew holds a machine that keeps what it can from one tick to the next to one that samples every signal
// anew at each: whatever is done to them, both make the same batches at the same instants and hold the same state, and
// what a reader was shown stays as it was.
func TestSamplingAnew(t *testing.T) {
	texts := []string{"", "0", "7", "007", "7.0", "12.25", "-3", "999999999", "9223372036854775800"}
	for seed := range uint64(12) {
		r := rand.New(rand.NewPCG(seed, 1))
		hw := variedHardware()
		if seed%2 == 1 {
			limit(hw)
		}
		ids := slices.Sorted(maps.Keys(hw.Signals))
		delays := map[string]machine.Delays{"host": {On: 2 * time.Second, Off: 1500 * time.Millisecond}}
		kept, clk := driven(t, rigOpts{hw: hw, state: sigOn(), seed: seed, delays: delays})
		anew, clkAnew := driven(t, rigOpts{hw: hw, state: sigOn(), seed: seed, delays: delays})
		type shown struct {
			at   machine.Instant
			held map[statekey.Key]machine.Value
		}
		var instants []shown
		keys := slices.Collect(maps.Keys(holding(t, kept)))
		for _, id := range ids {
			keys = append(keys, statekey.Quantity(id), statekey.Held(id), statekey.Biased(id), statekey.Input(id))
		}
		applied, earlier := 0, saved(t, kept)
		for step := range 150 {
			id, text := ids[r.IntN(len(ids))], texts[r.IntN(len(texts))]
			part := []string{"gpu1", "psu1", "fan1"}[r.IntN(3)]
			act := []machine.Act{
				machine.SetSignal{Quantity: id, Text: text}, machine.SetSignal{Quantity: id}, machine.Freeze{Quantity: id},
				machine.Offset{Quantity: id, By: text}, machine.Offset{Quantity: id, By: "0.0"},
				machine.SetInput{Quantity: "gpu1.given", Text: text},
				machine.Fault{Target: part, Name: statekey.FaultAbsent, Clear: r.IntN(3) > 0},
				machine.Power{Computer: "host", Op: []machine.PowerOp{machine.On, machine.Off}[r.IntN(2)]},
				machine.SetSignal{Quantity: id},
			}[r.IntN(9)]
			got, want := kept.Do(cmd(operator, act)), anew.Do(cmd(operator, act))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d step %d: %+v answers %+v, sampled anew %+v", seed, step, act, got, want)
			}
			if got.Outcome == machine.Applied {
				applied++
			}
			if r.IntN(20) == 0 {
				blob := saved(t, kept)
				if !bytes.Equal(blob, saved(t, anew)) {
					t.Fatalf("seed %d step %d: the snapshots differ", seed, step)
				}
				mustRestore(t, kept, earlier)
				mustRestore(t, anew, earlier)
				earlier = blob
			}
			by := time.Duration(r.IntN(9)) * 500 * time.Millisecond
			clk.Advance(by)
			for range by / (500 * time.Millisecond) {
				anew.SampleAnew()
				clkAnew.Advance(500 * time.Millisecond)
			}
			v := kept.View()
			instants = append(instants, shown{v, read(v, keys...)})
			if a := read(anew.View(), keys...); !reflect.DeepEqual(instants[step].held, a) {
				t.Fatalf("seed %d step %d, after %+v: the machine holds\n%v\nsampled anew\n%v", seed, step, act,
					instants[step].held, a)
			}
		}
		if applied < 50 {
			t.Errorf("seed %d: only %d acts were taken", seed, applied)
		}
		if passed := strings.Count(fmt.Sprint(allBatches(t, kept)), "{l:"); seed%2 == 1 && passed < 50 {
			t.Errorf("seed %d: limits were passed and over %d times", seed, passed)
		}
		wantBatches(t, allBatches(t, kept), allBatches(t, anew)...)
		for step, s := range instants {
			if !reflect.DeepEqual(read(s.at, keys...), s.held) {
				t.Fatalf("seed %d: what was shown at step %d has changed", seed, step)
			}
		}
	}
}
