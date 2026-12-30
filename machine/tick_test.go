// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	gpuTemp   = statekey.Quantity("gpu1.temp")
	gpuMargin = statekey.Quantity("gpu1.margin")
	psuOut    = statekey.Quantity("psu1.out")
	psuRating = statekey.Quantity("psu1.rating")
	psuDraw   = statekey.Quantity("psu1.draw")
	hostCPU   = statekey.Quantity("host.cpu")
	fanRPM    = statekey.Quantity("fan1.rpm")
	psuIn     = statekey.Quantity("psu1.in")
	psuAux    = statekey.Quantity("psu1.aux")
	gpuAbsent = statekey.Faulted("gpu1", statekey.FaultAbsent)
	sigKeys   = []statekey.Key{gpuTemp, gpuMargin, psuOut, psuRating, psuDraw, hostCPU, fanRPM, psuIn}

	tickCause = machine.Command{From: sched, Act: machine.Tick{}}
	gpuGone   = cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent})
	gpuBack   = cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent, Clear: true})

	wholeDegrees = regexp.MustCompile(`^-?[0-9]+$`)
	centivolts   = regexp.MustCompile(`^-?[0-9]+\.[0-9]{2}$`)
)

// sigHardware is one computer and a GPU it powers, a PSU on the standby rail and a fan with no chart, each with
// signals: a noised host load; a noised GPU temperature and a margin derived from it; a noised PSU output, a
// constant rating, and a draw the PSU's own part does not gate but the GPU temperature it reads does; a noised
// fan speed; a PSU input that depends on whether the host is on.
func sigHardware() *platform.Hardware {
	const p = "propagate"
	return &platform.Hardware{
		SKU:        "sig",
		Computers:  map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{"gpu1": {Kind: "gpu"}, "psu1": {Kind: "psu"}, "fan1": {Kind: "fan"}},
		Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Signals: map[string]platform.Signal{
			"gpu1.temp":   {From: "noise(40, 2)"},
			"gpu1.margin": {From: "sum(gpu1.temp, -85)"},
			"psu1.out":    {From: "noise(12.0, 0.25)"},
			"psu1.rating": {From: "3000"},
			"psu1.draw":   {From: "sum(gpu1.temp, 200)"},
			"host.cpu":    {From: "noise(50, 1)"},
			"fan1.rpm":    {From: "noise(9000, 50)"},
			"psu1.in":     {From: "on(host.power, 300, 40)"},
			"psu1.aux":    {From: "on(node.power, 5, 0)"},
		},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion, statekey.BootProgress},
				map[string]string{"ac-loss": p, "ac-restore": p}, nil),
			"gpu1": chart("host", []string{statekey.PowerRegion},
				map[string]string{"ac-loss": p, "power-on": p, "power-off": p}, nil),
			"psu1": chart("", []string{statekey.PowerRegion}, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
		},
	}
}

// sigOn is the signal rig with AC on, the host booted and every signal sampled once.
func sigOn() map[statekey.Key]machine.Value {
	return map[statekey.Key]machine.Value{
		nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn),
		hostBoot: valid("SystemHardwareInitializationComplete"), pw("gpu1"): valid(statekey.PowerOn),
		pw("psu1"): valid(statekey.PowerOn), gpuTemp: valid("40"), gpuMargin: valid("-45"), psuOut: valid("12.00"),
		psuRating: valid("3000"), psuDraw: valid("240"), hostCPU: valid("50"), fanRPM: valid("9000"), psuIn: valid("300"),
	}
}

// sigOff is the signal rig on standby: the host and its GPU off, their sensors unpowered.
func sigOff() map[statekey.Key]machine.Value {
	s := sigOn()
	s[nodePower], s[hostPower], s[hostBoot], s[pw("gpu1")] = valid(statekey.Standby), valid(statekey.PowerOff),
		valid(statekey.BootNone), valid(statekey.PowerOff)
	for _, k := range []statekey.Key{gpuTemp, gpuMargin, psuDraw, hostCPU} {
		s[k] = machine.Value{Text: s[k].Text, Validity: machine.Unpowered}
	}
	return s
}

func sigRig(t testing.TB, o rigOpts) (*machine.Core, *clock.Driven) {
	t.Helper()
	clk := clock.NewDriven(epoch)
	if o.clk != nil {
		clk = o.clk.(*clock.Driven)
	}
	o.clk, o.hw = clk, sigHardware()
	if o.state == nil {
		o.state = sigOn()
	}
	return build(t, o), clk
}

// tickAt is the instant of the n-th tick after epoch, which is a whole second.
func tickAt(n int) time.Time { return epoch.Add(time.Duration(n) * time.Second) }

func wantReading(t testing.TB, s machine.Instant, key statekey.Key, re *regexp.Regexp, lo, hi float64) float64 {
	t.Helper()
	v, _ := s.Value(key)
	n, err := strconv.ParseFloat(v.Text, 64)
	if v.Validity != machine.Valid || !re.MatchString(v.Text) || err != nil || n < lo || n > hi {
		t.Fatalf("%s = %+v at %v, want a valid reading of form %s in [%v, %v]", key, v, s.Now(), re, lo, hi)
	}
	return n
}

// startHardware is the signal rig with a count of whole numbers and one of decimals, and a PSU signal that reads the first.
func startHardware() *platform.Hardware {
	hw := inputHardware()
	hw.Signals["fan1.turns"] = platform.Signal{From: "counter(3)"}
	hw.Signals["fan1.energy"] = platform.Signal{From: "counter(1.25)"}
	hw.Signals["psu1.turns"] = platform.Signal{From: "fan1.turns"}
	return hw
}

// A machine starts with every signal read that a tick could read: as the state holds it, and else as the model gives it from
// what the state holds, with no count begun.
func TestSignalsAtStart(t *testing.T) {
	q := statekey.Quantity
	unread := func(text string, v machine.Validity) machine.Value { return machine.Value{Text: text, Validity: v} }
	for name, c := range map[string]struct {
		state map[statekey.Key]machine.Value
		gone  []statekey.Key // what the state lacks
		want  map[statekey.Key]machine.Value
	}{
		"constants, and what a region decides": {sigOn(), []statekey.Key{psuRating, psuIn},
			map[statekey.Key]machine.Value{psuRating: valid("3000"), psuIn: valid("300"), psuAux: valid("5")}},
		"with the computer off": {sigOff(), []statekey.Key{psuIn, hostCPU}, map[statekey.Key]machine.Value{psuIn: valid("40"),
			psuAux: valid("0"), hostCPU: unread("", machine.Unpowered), gpuTemp: unread("40", machine.Unpowered)}},
		"what reads a signal that the state holds": {with(sigOn(), gpuTemp, "47"), []statekey.Key{gpuMargin},
			map[statekey.Key]machine.Value{gpuTemp: valid("47"), gpuMargin: valid("-38")}},
		"one that the state holds, of one that it lacks": {with(sigOn(), psuDraw, "7"), []statekey.Key{gpuTemp},
			map[statekey.Key]machine.Value{psuDraw: valid("7")}},
		"what reads one that the state holds at no number": {with(sigOn(), gpuLoad, "odd"), nil,
			map[statekey.Key]machine.Value{gpuLoad: valid("odd"), gpuTotal: valid("300.0")}},
		"counts": {sigOn(), nil, map[statekey.Key]machine.Value{q("fan1.turns"): valid("0"), q("fan1.energy"): valid("0.00"),
			q("psu1.turns"): valid("0")}},
		"a count that the state holds": {with(sigOn(), q("fan1.turns"), "100"), nil,
			map[statekey.Key]machine.Value{q("fan1.turns"): valid("100"), q("psu1.turns"): valid("100")}},
		"an input, given and not": {with(sigOn(), gpuLoadInput, "310.5"), nil,
			map[statekey.Key]machine.Value{gpuLoad: valid("310.5"), gpuTotal: valid("360.5")}},
		"an input given nothing": {sigOn(), nil, map[statekey.Key]machine.Value{gpuLoad: valid("250.0")}},
		"a hold and an offset": {with(with(with(sigOn(), statekey.Held("fan1.turns"), "9"), statekey.Biased("psu1.rating"), "5"),
			statekey.Held("gpu1.temp"), "44"), []statekey.Key{psuRating, gpuTemp}, map[statekey.Key]machine.Value{
			q("fan1.turns"): valid("9"), psuRating: valid("3005"), gpuTemp: valid("44")}},
	} {
		t.Run(name, func(t *testing.T) {
			state := maps.Clone(c.state)
			for _, k := range c.gone {
				delete(state, k)
			}
			m, _ := driven(t, rigOpts{hw: startHardware(), state: state})
			if got := read(m.View(), slices.Collect(maps.Keys(c.want))...); !maps.Equal(got, c.want) {
				t.Errorf("it starts at %+v, want %+v", got, c.want)
			}
			nothingPublished(t, m, 0, "the start")
		})
	}
	t.Run("a signal reads as the tick of the second that it starts in has it", func(t *testing.T) {
		state := sigOn()
		delete(state, psuOut)
		for seed := range uint64(4) {
			clk := clock.NewDriven(epoch.Add(-time.Second))
			ran := build(t, rigOpts{clk: clk, hw: sigHardware(), state: state, seed: seed})
			clk.Advance(time.Second)
			for _, into := range []time.Duration{0, time.Second - 1} {
				m := build(t, rigOpts{clk: clock.NewDriven(epoch.Add(into)), hw: sigHardware(), state: state, seed: seed})
				if got, want := read(m.View(), psuOut), read(ran.View(), psuOut); !maps.Equal(got, want) {
					t.Errorf("%v into the second it starts at %+v, want %+v", into, got, want)
				}
			}
		}
	})
	t.Run("the first tick counts one second on from it", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: startHardware(), state: with(sigOn(), q("fan1.energy"), "10.00")})
		clk.Advance(time.Second)
		wantTexts(t, m, "at the first tick", map[statekey.Key]string{q("fan1.turns"): "3", q("fan1.energy"): "11.25"})
	})
	for rate, set := range map[string]func(*platform.Hardware, map[statekey.Key]machine.Value){
		"captured": func(_ *platform.Hardware, state map[statekey.Key]machine.Value) { state[q("fan1.rate")] = valid("3") },
		"absent":   func(*platform.Hardware, map[statekey.Key]machine.Value) {},
		"constant": func(hw *platform.Hardware, _ map[statekey.Key]machine.Value) {
			hw.Signals["fan1.turns"] = platform.Signal{From: "counter(3)"}
		},
	} {
		none := unread("", machine.NotSampled)
		for text, want := range map[string]struct{ read, turns, readNext machine.Value }{
			"odd":                  {none, valid("odd"), none},
			"1e3":                  {none, valid("1e3"), none},
			"99999999999999999999": {none, valid("99999999999999999999"), none},
			"007":                  {valid("7"), valid("10"), valid("10")},
		} {
			t.Run("a count captured at "+text+", its rate "+rate, func(t *testing.T) {
				hw, state := startHardware(), with(sigOn(), q("fan1.turns"), text)
				hw.Signals["fan1.rate"] = platform.Signal{From: "3"}
				hw.Signals["fan1.turns"] = platform.Signal{From: "counter(fan1.rate)"}
				set(hw, state)
				m, clk := driven(t, rigOpts{hw: hw, state: state})
				wants := func(when string, turns, reads machine.Value) {
					t.Helper()
					got := read(m.View(), q("fan1.turns"), q("psu1.turns"))
					if !maps.Equal(got, map[statekey.Key]machine.Value{q("fan1.turns"): turns, q("psu1.turns"): reads}) {
						t.Errorf("at the %s they are %+v, want the count %+v and its reader %+v", when, got, turns, reads)
					}
				}
				wants("start", valid(text), want.read)
				clk.Advance(time.Second)
				wants("first tick", want.turns, want.readNext)
			})
		}
	}
	t.Run("a guard on a signal holds, or not, before the first tick", func(t *testing.T) {
		for guard, want := range map[string]machine.Outcome{"mirror(q:gpu1.load) == 250.0": machine.Applied,
			"mirror(q:gpu1.load) != 250.0": machine.Refused} {
			hw := startHardware()
			c := hw.Statechart["host"]
			c.Guards = map[string]string{"power-off": guard}
			hw.Statechart["host"] = c
			m, _ := driven(t, rigOpts{hw: hw, state: sigOn()})
			mustDo(t, m, cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}), want)
		}
	})
	t.Run("a restore has what the snapshot holds, read or not, until a tick", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: startHardware(), state: sigOn()})
		blob := mutate(t, saved(t, m), func(v map[string]any) {
			stateOf(v)[psuRating.String()] = map[string]any{"text": "", "validity": "not-sampled"}
			entry(v, psuIn)["text"] = "12"
		})
		mustRestore(t, m, blob)
		want := map[statekey.Key]machine.Value{psuRating: unread("", machine.NotSampled), psuIn: valid("12")}
		if got := read(m.View(), psuRating, psuIn); !maps.Equal(got, want) {
			t.Errorf("restored it holds %+v, want %+v", got, want)
		}
		clk.Advance(time.Second)
		wantTexts(t, m, "at the next tick", map[statekey.Key]string{psuRating: "3000", psuIn: "300"})
	})
}

func TestSignalGraph(t *testing.T) {
	t.Run("T-MODEL-040", func(t *testing.T) {
		t.Run("over a period the readings move within their modelled ranges, derived from one another", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			temps, outs := map[float64]bool{}, map[float64]bool{}
			for n := 1; n <= 60; n++ {
				clk.Advance(time.Second)
				s := m.View()
				temp := wantReading(t, s, gpuTemp, wholeDegrees, 38, 42)
				if margin := wantReading(t, s, gpuMargin, wholeDegrees, -47, -43); margin != temp-85 {
					t.Fatalf("tick %d: margin %v from a temperature of %v, want the temperature less 85", n, margin, temp)
				}
				outs[wantReading(t, s, psuOut, centivolts, 11.75, 12.25)] = true
				wantReading(t, s, psuRating, regexp.MustCompile(`^3000$`), 3000, 3000)
				temps[temp] = true
			}
			if len(temps) < 3 || len(outs) < 10 {
				t.Errorf("60 ticks gave %d temperatures and %d outputs; want readings that move", len(temps), len(outs))
			}
			b := allBatches(t, m)
			for i, x := range b {
				if !reflect.DeepEqual(x.Cause, tickCause) || x.At.Before(tickAt(1)) || x.At.After(tickAt(60)) ||
					!x.At.Equal(x.At.Truncate(time.Second)) || i > 0 && !x.At.After(b[i-1].At) {
					t.Fatalf("batch %d %+v at %v, want one tick batch per whole second, in order", i, x.Cause, x.At)
				}
			}
			if len(b) < 55 {
				t.Errorf("60 ticks published %d batches; want nearly every tick to move a reading", len(b))
			}
		})
		t.Run("a step over many seconds evaluates every tick in it, in order, as single steps do", func(t *testing.T) {
			stepped, clk1 := sigRig(t, rigOpts{seed: 4})
			leapt, clk2 := sigRig(t, rigOpts{seed: 4})
			ragged, clk3 := sigRig(t, rigOpts{seed: 4})
			for range 30 {
				clk1.Advance(time.Second)
			}
			clk2.Advance(30 * time.Second)
			for _, d := range []time.Duration{250 * time.Millisecond, 7 * time.Second, 750 * time.Millisecond,
				0, 22 * time.Second} {
				clk3.Advance(d)
			}
			want := allBatches(t, stepped)
			if len(want) < 25 {
				t.Fatalf("30 single steps published %d batches", len(want))
			}
			wantBatches(t, allBatches(t, leapt), want...)
			wantBatches(t, allBatches(t, ragged), want...)
		})
		t.Run("the synthetic platform's bound accelerator temperature moves within its range", func(t *testing.T) {
			hw, state := modelledPlatform(t)
			clk := clock.NewDriven(epoch)
			m := build(t, rigOpts{hw: hw, state: state, clk: clk})
			key := statekey.Quantity("accel1.temp0")
			var mid, spread float64
			if n, err := fmt.Sscanf(hw.Signals["accel1.temp0"].From, "noise(%g, %g)", &mid, &spread); n != 2 || spread <= 0 {
				t.Fatalf("the platform's accelerator temperature is no noise around a level: %v", err)
			}
			seen := map[float64]bool{}
			for range 30 {
				clk.Advance(time.Second)
				seen[wantReading(t, m.View(), key, regexp.MustCompile(`^[0-9]+\.[0-9]$`), mid-spread, mid+spread)] = true
			}
			if len(seen) < 3 {
				t.Errorf("30 ticks gave %d readings of %s; want it to move", len(seen), key)
			}
		})
		t.Run("with the host off its sensors are unpowered and hold, while the standby rail's move on", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(time.Second)
			held := []statekey.Key{gpuTemp, gpuMargin, psuDraw, hostCPU}
			before := read(m.View(), held...)
			mustDo(t, m, hostOff, machine.Applied)
			outs := map[string]bool{}
			for range 20 {
				clk.Advance(time.Second)
				s := read(m.View(), append(held, psuOut)...)
				for _, k := range held {
					if want := (machine.Value{Text: before[k].Text, Validity: machine.Unpowered}); s[k] != want {
						t.Fatalf("%s = %+v with the host off, want %+v", k, s[k], want)
					}
				}
				outs[s[psuOut].Text] = s[psuOut].Validity == machine.Valid
			}
			if len(outs) < 5 || slices.Contains(slices.Collect(maps.Values(outs)), false) {
				t.Errorf("the standby PSU read %v over 20 ticks; want valid and moving", outs)
			}
		})
		t.Run("while the host powers on its own sensors are unpowered, and a transition due at a tick applies first",
			func(t *testing.T) {
				m, clk := sigRig(t, rigOpts{state: sigOff(), delays: map[string]machine.Delays{"host": {On: 3 * time.Second}}})
				clk.Advance(time.Second)
				mustDo(t, m, hostOn, machine.Applied)
				for range 2 {
					clk.Advance(time.Second)
					if v, _ := m.View().Value(hostCPU); v.Validity != machine.Unpowered {
						t.Fatalf("host powering on, its sensor reads %+v; want unpowered", v)
					}
				}
				clk.Advance(time.Second)
				wantReading(t, m.View(), hostCPU, wholeDegrees, 49, 51)
				wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
			})
		t.Run("without AC a part with no chart of its own is unpowered", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(time.Second)
			wantReading(t, m.View(), fanRPM, wholeDegrees, 8950, 9050)
			mustDo(t, m, feedOff, machine.Applied)
			if v, _ := m.View().Value(fanRPM); v.Validity != machine.Unpowered {
				t.Errorf("without AC the fan reads %+v; want unpowered", v)
			}
		})
		t.Run("an initial state that calls a sensor valid on a part with no power is corrected at once", func(t *testing.T) {
			state := sigOff()
			state[gpuTemp] = valid("40")
			m, _ := sigRig(t, rigOpts{state: state})
			if v, _ := m.View().Value(gpuTemp); v != (machine.Value{Text: "40", Validity: machine.Unpowered}) {
				t.Errorf("%s = %+v; want its text held and unpowered", gpuTemp, v)
			}
		})
		t.Run("a host powering off reads unpowered, as one powering on does", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: 3 * time.Second}}})
			clk.Advance(time.Second)
			mustDo(t, m, hostOff, machine.Applied)
			if v, _ := m.View().Value(hostPower); v != valid(statekey.PoweringOff) {
				t.Fatalf("host %+v after a power-off with a delay, want powering off", v)
			}
			clk.Advance(time.Second)
			if v, _ := m.View().Value(hostCPU); v.Validity != machine.Unpowered {
				t.Errorf("host powering off, its sensor reads %+v; want unpowered", v)
			}
		})
		t.Run("a term on a region takes its value by the region's state at the tick, and holds between", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(time.Second)
			if v, _ := m.View().Value(psuIn); v != valid("300") {
				t.Fatalf("with the host on the PSU input reads %+v, want 300", v)
			}
			clk.Advance(300 * time.Millisecond)
			mustDo(t, m, hostOff, machine.Applied)
			if v, _ := m.View().Value(psuIn); v != valid("300") {
				t.Errorf("between ticks after the host went off the input reads %+v; want 300 held", v)
			}
			if v, _ := m.View().Value(psuAux); v != valid("5") {
				t.Errorf("with the node on main power the auxiliary reads %+v, want 5", v)
			}
			clk.Advance(700 * time.Millisecond)
			if v, _ := m.View().Value(psuIn); v != valid("40") {
				t.Errorf("at the tick after the host went off the input reads %+v, want 40", v)
			}
			if v, _ := m.View().Value(psuAux); v != valid("0") {
				t.Errorf("with the node on standby the auxiliary reads %+v, want 0", v)
			}
		})
		t.Run("a part unpowered itself reads unpowered, even with an input absent", func(t *testing.T) {
			m, _ := sigRig(t, rigOpts{})
			applied(t, m, gpuGone, feedOff)
			if got := read(m.View(), psuDraw, gpuTemp); got[psuDraw].Validity != machine.Unpowered ||
				got[gpuTemp].Validity != machine.Absent {
				t.Errorf("without AC and with the GPU absent the PSU draw and GPU read %+v; want unpowered and absent", got)
			}
		})
		t.Run("a restore takes the restored state's validity again, in the restore's batch", func(t *testing.T) {
			m, _ := sigRig(t, rigOpts{state: sigOff()})
			stale := mutate(t, saved(t, m), func(v map[string]any) { entry(v, gpuTemp)["validity"] = "valid" })
			fresh, _ := sigRig(t, rigOpts{})
			seq := fresh.View().Seq()
			mustRestore(t, fresh, stale)
			b := since(t, fresh, seq)
			if len(b) != 1 {
				t.Fatalf("the restore published %+v, want one batch", b)
			}
			want := machine.Value{Text: sigOff()[gpuTemp].Text, Validity: machine.Unpowered}
			holds(t, b[0], machine.Change{Key: gpuTemp, Value: want})
			if v, _ := fresh.View().Value(gpuTemp); v != want {
				t.Errorf("restored with its part off, the sensor reads %+v; want %+v", v, want)
			}
		})
		t.Run("a machine with no signals and no samples arms no tick and publishes nothing over time", func(t *testing.T) {
			m, clk := driven(t, rigOpts{})
			if n := clk.Waiters(); n != 0 {
				t.Fatalf("%d timers armed with nothing to sample", n)
			}
			clk.Advance(time.Hour)
			nothingPublished(t, m, 0, "an hour with nothing to sample")
		})
		t.Run("the tick is one timer, and Stop leaves none armed", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			if n := clk.Waiters(); n != 1 {
				t.Fatalf("%d timers armed for the tick, want 1", n)
			}
			clk.Advance(5 * time.Second)
			if n := clk.Waiters(); n != 1 {
				t.Fatalf("%d timers armed after five ticks, want 1", n)
			}
			m.Stop()
			if n := clk.Waiters(); n != 0 {
				t.Errorf("%d timers armed after Stop", n)
			}
		})
		t.Run("a tick a command reaches before its timer fires is not ticked again, and leaves one timer", func(t *testing.T) {
			lag := &laggard{now: epoch}
			m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: lag})
			lag.set(tickAt(1).Add(500 * time.Millisecond))
			mustDo(t, m, gpuGone, machine.Applied)
			if n := lag.pending(); n != 1 {
				t.Fatalf("%d timers armed after a command drained the tick, want 1", n)
			}
			seq := m.View().Seq()
			lag.fire()
			nothingPublished(t, m, seq, "the late tick timer")
		})
		t.Run("a timer that fires early is armed again, for the tick and for a transition", func(t *testing.T) {
			lag := &laggard{now: epoch}
			m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: lag,
				delays: map[string]machine.Delays{"host": {Off: 2 * time.Second}}})
			mustDo(t, m, hostOff, machine.Applied)
			lag.set(epoch.Add(500 * time.Millisecond))
			lag.wake()
			if n := lag.pending(); n != 2 {
				t.Fatalf("%d timers armed after both fired early, want the tick's and the transition's", n)
			}
			lag.set(tickAt(2))
			lag.fire()
			if v, _ := m.View().Value(hostPower); v != valid(statekey.PowerOff) {
				t.Errorf("after an early wake and its due time the host is %+v; want off", v)
			}
			if b := allBatches(t, m); !slices.ContainsFunc(b, func(x machine.Batch) bool {
				return reflect.DeepEqual(x.Cause, tickCause) && x.At.Equal(tickAt(2))
			}) {
				t.Errorf("after an early wake no tick was taken at its time: %+v", b)
			}
		})
		t.Run("nobody but the scheduler ticks", func(t *testing.T) {
			m, _ := sigRig(t, rigOpts{})
			for _, from := range []machine.Source{operator, bmc, sched} {
				mustDo(t, m, cmd(from, machine.Tick{}), machine.Invalid)
			}
			nothingPublished(t, m, 0, "a refused tick")
		})
	})
	t.Run("T-MODEL-228", func(t *testing.T) {
		t.Run("between ticks a reading holds; an absent fault invalidates at once, and its end reads what the tick would have",
			func(t *testing.T) {
				m, clk := sigRig(t, rigOpts{})
				clk.Advance(time.Second)
				ticked := read(m.View(), sigKeys...)
				clk.Advance(300 * time.Millisecond)
				first := read(m.View(), sigKeys...)
				clk.Advance(400 * time.Millisecond)
				second := read(m.View(), sigKeys...)
				if !reflect.DeepEqual(first, ticked) || !reflect.DeepEqual(second, ticked) {
					t.Fatalf("between ticks read %+v then %+v; want both the tick's %+v", first, second, ticked)
				}
				seq := m.View().Seq()
				mustDo(t, m, gpuGone, machine.Applied)
				absent := func(k statekey.Key) machine.Change {
					return machine.Change{Key: k, Value: machine.Value{Text: ticked[k].Text, Validity: machine.Absent}}
				}
				wantBatches(t, since(t, m, seq), batch(gpuGone, clk.Now(), set(gpuAbsent, ""), absent(gpuTemp),
					absent(gpuMargin), absent(psuDraw)))
				if got := read(m.View(), psuOut, psuRating); got[psuOut] != ticked[psuOut] ||
					got[psuRating] != ticked[psuRating] {
					t.Errorf("the fault moved the PSU's readings: %+v", got)
				}
				for range 5 {
					clk.Advance(time.Second)
					got := read(m.View(), gpuTemp, gpuMargin)
					if got[gpuTemp] != absent(gpuTemp).Value || got[gpuMargin] != absent(gpuMargin).Value {
						t.Fatalf("at a tick with the GPU absent its sensors read %+v; want them absent and held", got)
					}
					if v, _ := m.View().Value(psuDraw); v != absent(psuDraw).Value {
						t.Fatalf("at a tick with the GPU absent its sensors read %+v; want them absent and held", got)
					}
				}
				clk.Advance(500 * time.Millisecond)
				seq = m.View().Seq()
				mustDo(t, m, gpuBack, machine.Applied)
				other, clk2 := sigRig(t, rigOpts{})
				clk2.Advance(clk.Now().Sub(epoch))
				never := read(other.View(), sigKeys...)
				wantBatches(t, since(t, m, seq), batch(gpuBack, clk.Now(), machine.Change{Key: gpuAbsent, Gone: true},
					set(gpuTemp, never[gpuTemp].Text), set(gpuMargin, never[gpuMargin].Text), set(psuDraw, never[psuDraw].Text)))
				seq, was := m.View().Seq(), other.View().Seq()
				clk.Advance(10 * time.Second)
				clk2.Advance(10 * time.Second)
				got, want := since(t, m, seq), since(t, other, was)
				if len(got) != len(want) {
					t.Fatalf("put back, the GPU had %d ticks change a reading, and one never out %d", len(got), len(want))
				}
				for i := range got {
					if !got[i].At.Equal(want[i].At) || !reflect.DeepEqual(changes(got[i]), changes(want[i])) {
						t.Fatalf("put back, a tick changed %+v, and with one never out %+v", got[i], want[i])
					}
				}
			})
		t.Run("a guard on a signal of a part takes it as the part gets its power back", func(t *testing.T) {
			hw, state := startHardware(), sigOff()
			host := hw.Statechart["host"]
			host.Guards = map[string]string{"power-off": "mirror(q:gpu1.load) == 250.0"}
			hw.Statechart["host"] = host
			m, clk := driven(t, rigOpts{hw: hw, state: state})
			clk.Advance(300 * time.Millisecond)
			applied(t, m, hostOn, cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}))
			applied(t, m, gives("9"), hostOn)
			mustDo(t, m, cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}), machine.Refused)
		})
		t.Run("a part that gets its power back reads the regions as they then are, and the others' signals as they are shown",
			func(t *testing.T) {
				hw, own, others := startHardware(), statekey.Quantity("gpu1.own"), statekey.Quantity("gpu1.others")
				hw.Signals["gpu1.own"] = platform.Signal{From: "on(host.power, 5, 0)"}
				hw.Signals["gpu1.others"] = platform.Signal{From: "sum(psu1.in, 1)"}
				m, clk := driven(t, rigOpts{hw: hw, state: sigOff()})
				clk.Advance(1300 * time.Millisecond)
				applied(t, m, hostOn)
				wantTexts(t, m, "at the power-on", map[statekey.Key]string{own: "5", psuIn: "40", others: "41"})
				clk.Advance(time.Second)
				wantTexts(t, m, "at the next tick", map[statekey.Key]string{own: "5", psuIn: "300", others: "301"})
			})
		t.Run("a power-on that is only asked about leaves the next tick as it was", func(t *testing.T) {
			var ticked [2]map[statekey.Key]machine.Value
			for i := range ticked {
				m, clk := sigRig(t, rigOpts{state: sigOff()})
				clk.Advance(1300 * time.Millisecond)
				if i > 0 && !m.Takes(hostOn) {
					t.Fatal("the machine would refuse the power-on")
				}
				clk.Advance(time.Second)
				ticked[i] = read(m.View(), sigKeys...)
			}
			if !maps.Equal(ticked[0], ticked[1]) {
				t.Errorf("once asked the tick reads %+v, want %+v", ticked[1], ticked[0])
			}
		})
		t.Run("parts that get AC back read by the power that came with it, and count from where they were",
			func(t *testing.T) {
				m, clk := driven(t, rigOpts{hw: startHardware(), state: sigOn()})
				clk.Advance(10500 * time.Millisecond)
				feed := func(on bool) machine.Command { return cmd(operator, machine.Feed{Feed: "feed-a", On: on}) }
				applied(t, m, feed(false), feed(true))
				wantTexts(t, m, "as AC is back", map[statekey.Key]string{psuIn: "40", psuAux: "0", psuRating: "3000",
					statekey.Quantity("fan1.turns"): "30"})
				clk.Advance(time.Second)
				wantTexts(t, m, "at the next tick", map[statekey.Key]string{psuIn: "40", statekey.Quantity("fan1.turns"): "33"})
			})
		t.Run("a power-off between ticks invalidates in its batch, and a power-on reads the tick's again", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(1500 * time.Millisecond)
			ticked := read(m.View(), gpuTemp, gpuMargin)
			seq := m.View().Seq()
			mustDo(t, m, hostOff, machine.Applied)
			oneBatch(t, m, seq, set(hostPower, statekey.PowerOff), set(pw("gpu1"), statekey.PowerOff),
				machine.Change{Key: gpuTemp, Value: machine.Value{Text: ticked[gpuTemp].Text, Validity: machine.Unpowered}},
				machine.Change{Key: gpuMargin, Value: machine.Value{Text: ticked[gpuMargin].Text,
					Validity: machine.Unpowered}})
			mustDo(t, m, hostOn, machine.Applied)
			if got := read(m.View(), gpuTemp, gpuMargin); !maps.Equal(got, ticked) {
				t.Errorf("powered on again between ticks the sensors read %+v, want %+v", got, ticked)
			}
		})
		t.Run("an absent part stays absent through a power cycle and a save and restore", func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			applied(t, m, gpuGone, hostOff)
			if v, _ := m.View().Value(gpuTemp); v.Validity != machine.Absent {
				t.Errorf("absent and unpowered, the sensor reads %+v; want absent", v)
			}
			mustDo(t, m, hostOn, machine.Applied)
			clk.Advance(time.Second)
			blob := saved(t, m)
			again, _ := sigRig(t, rigOpts{clk: clock.NewDriven(clk.Now())})
			mustRestore(t, again, blob)
			for _, s := range []machine.Instant{m.View(), again.View()} {
				if got := read(s, gpuAbsent, gpuTemp); got[gpuAbsent] != valid("") ||
					got[gpuTemp].Validity != machine.Absent {
					t.Errorf("powered on again, and restored, the part reads %+v; want it absent", got)
				}
			}
		})
		t.Run("a fault that changes nothing publishes nothing", func(t *testing.T) {
			m, _ := sigRig(t, rigOpts{})
			applied(t, m, gpuBack, gpuGone)
			seq := m.View().Seq()
			mustDo(t, m, gpuGone, machine.Applied)
			nothingPublished(t, m, seq, "a fault set twice")
		})
		t.Run("only the operator sets a fault, and only absent on a component", func(t *testing.T) {
			m, _ := sigRig(t, rigOpts{})
			for _, c := range []struct {
				c    machine.Command
				want machine.Outcome
			}{
				{cmd(bmc, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent}), machine.Unreachable},
				{cmd(machine.Source{Kind: machine.Computer, ID: "host"},
					machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent}), machine.Unreachable},
				{cmd(operator, machine.Fault{Target: "gpu9", Name: statekey.FaultAbsent}), machine.Invalid},
				{cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultAbsent}), machine.Invalid},
				{cmd(operator, machine.Fault{Target: "gpu1", Name: "molten"}), machine.Invalid},
				{cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent, Arg: "x"}), machine.Invalid},
			} {
				mustDo(t, m, c.c, c.want)
			}
			nothingPublished(t, m, 0, "refused faults")
		})
	})
	t.Run("T-MODEL-229", func(t *testing.T) {
		// Each quantity with the places that show it: the first is where its value is read from.
		places := map[string][]string{
			gpuTemp.String(): {"/redfish/v1/Chassis/G/Sensors/T#/Reading",
				"/redfish/v1/Chassis/1/Thermal#/Temperatures/0/ReadingCelsius",
				"/redfish/v1/Systems/H/Processors/G/EnvironmentMetrics#/TemperatureCelsius/Reading"},
			psuOut.String(): {"/redfish/v1/Chassis/1/Sensors/V#/Reading", "/redfish/v1/Chassis/1/Power#/Voltages/0/ReadingVolts"},
		}
		bound := map[string]statekey.Key{}
		for q, ats := range places {
			key, err := statekey.Parse(q)
			if err != nil {
				t.Fatal(err)
			}
			for _, at := range ats {
				bound[at] = key
			}
		}
		paths := slices.Sorted(maps.Keys(bound))
		// series reads each tick's value of every alias, by tick instant.
		type series map[time.Time]map[string]string
		once := func(m *machine.Core, clk *clock.Driven, ticks int) series {
			out := series{}
			for range ticks {
				clk.Advance(time.Second)
				s := m.View()
				row := map[string]string{}
				for _, at := range paths {
					v, _ := s.Value(bound[at])
					row[at] = v.Text
				}
				out[clk.Now()] = row
			}
			return out
		}
		// The machine holds one value per quantity, so every alias reads it; that a rendered alias reads it is
		// proven where the binding renders.
		t.Run("one seed gives the same value per tick on every alias, however often and in whatever order read",
			func(t *testing.T) {
				a, clkA := sigRig(t, rigOpts{seed: 7})
				want := once(a, clkA, 30)
				off := clock.NewDriven(epoch.Add(250 * time.Millisecond))
				b, clkB := sigRig(t, rigOpts{seed: 7, clk: off})
				got := series{}
				clkB.Advance(750 * time.Millisecond)
				for range 30 {
					row := map[string]string{}
					for i := range 3 {
						s := b.View()
						for j := len(paths) - 1; j >= 0; j-- {
							at := paths[(j+i)%len(paths)]
							v, _ := s.Value(bound[at])
							if prev, ok := row[at]; ok && prev != v.Text {
								t.Fatalf("%s read %q then %q within one tick", at, prev, v.Text)
							}
							row[at] = v.Text
						}
						clkB.Advance(250 * time.Millisecond)
					}
					got[clkB.Now().Truncate(time.Second)] = row
					clkB.Advance(250 * time.Millisecond)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("read often, in another order, from another start:\n%v\nwant\n%v", got, want)
				}
				for at, row := range want {
					for _, p := range paths {
						if first := places[bound[p].String()][0]; row[p] != row[first] {
							t.Fatalf("at %v alias %s reads %q, its quantity's authoritative place %q", at, p, row[p], row[first])
						}
					}
				}
				c, clkC := sigRig(t, rigOpts{seed: 8})
				other, same := once(c, clkC, 30), 0
				for at, row := range other {
					auth := places[psuOut.String()][0]
					if row[auth] == want[at][auth] {
						same++
					}
				}
				if reflect.DeepEqual(other, want) || same > 5 {
					t.Errorf("another seed matched the first on %d of 30 ticks; want different values", same)
				}
			})
		t.Run("a run saved and restored into a machine of another seed continues the same series", func(t *testing.T) {
			a, clkA := sigRig(t, rigOpts{seed: 7})
			once(a, clkA, 10)
			blob := saved(t, a)
			b, clkB := sigRig(t, rigOpts{seed: 99, clk: clock.NewDriven(clkA.Now())})
			mustRestore(t, b, blob)
			want, got := once(a, clkA, 10), once(b, clkB, 10)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("restored it ran\n%v\nwhere the original ran\n%v", got, want)
			}
			c, clkC := sigRig(t, rigOpts{seed: 99, clk: clock.NewDriven(clkA.Now().Add(-10 * time.Second))})
			if reflect.DeepEqual(once(c, clkC, 10), want) {
				t.Error("a machine of the other seed ran the same series unrestored; the restore proved nothing")
			}
		})
	})
}

// A tick is taken at its instant, whatever the clock is advanced by while its timer is armed: all of the wait, or some.
func TestTickArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{time.Second, 500 * time.Millisecond} {
		clk := clocktest.NewStepping(epoch)
		clk.Next(during)
		m := build(t, rigOpts{clk: clk, hw: sigHardware(), state: sigOn()})
		m.Do(cmd(operator, machine.Tick{})) // refused, and answered only once the machine has armed
		if left := clk.Left(); left != 0 {
			t.Fatalf("no timer was armed to advance %v in", during)
		}
		clk.Advance(time.Second - during)
		b, more, _ := m.Events(0)
		if len(b) == 0 {
			waitMore(t, more)
			b = allBatches(t, m)
		}
		if !reflect.DeepEqual(b[0].Cause, tickCause) || !b[0].At.Equal(tickAt(1)) {
			t.Errorf("advanced by %v as it was armed, and to 1s: first batch %+v at %v, want the tick at 1s", during,
				b[0].Cause, b[0].At)
		}
	}
}
