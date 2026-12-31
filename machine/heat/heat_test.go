// SPDX-License-Identifier: BSD-3-Clause

package heat_test

import (
	"math"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/tyto/machine/heat"
)

// small has one of each thing that a device can have, and a signal for each word. Every signal is named by what it is of.
func small() *physics.Device {
	tells := func(of string, words []string) map[string]string {
		out := map[string]string{}
		for _, w := range words {
			out[w] = of + "." + w
		}
		return out
	}
	return &physics.Device{
		Air: physics.Air{Inlet: "air.in", Sensor: "air.sensor", Flow: "air.given", Line: 0.6, Streams: []physics.Stream{{
			Name: "main", Full: 0.1,
			Stages: []physics.Stage{{Movers: []int{0}}, {Supplies: []physics.Place{{Index: 0, Share: 1}}}},
			Tells:  tells("main", physics.AirWords)}}},
		Coolant: []physics.Coolant{{Stream: physics.Stream{Name: "left", Full: 5e-5, Capacity: 4e6,
			Stages: []physics.Stage{{Parts: []physics.Place{{Index: 0, Share: 1}}}}, Tells: tells("left", physics.CoolantWords)},
			Passes: 2e-5, Inlet: "left.in", Flow: "left.given", Open: "left.open"}},
		Parts: []physics.Part{
			{Name: "gpu1", Idle: 100, Ready: 150, Busy: 700, Load: "gpu1.load", Cap: "gpu1.cap", Job: "gpu1.job",
				Foul: "gpu1.foul", Body: physics.Body{Stores: 900, Within: 0.01, Passes: 50, ToAir: 1},
				Tells: tells("gpu1", physics.PartWords)},
			{Name: "board", Busy: 1, Load: "board.watts", Body: physics.Body{Stores: 500, ToAir: 5}, While: "host.power"},
		},
		Movers: []physics.Mover{{Name: "fan1", Turning: 80, Rotation: 9000, Speed: "fan1.duty", Tells: tells("fan1",
			physics.MoverWords)}},
		Supplies: []physics.Supply{{Name: "psu1", Rated: 2000, Loss: [3]float64{0.01, 0.02, 0.03},
			Body: physics.Body{Stores: 1000, Passes: 20}, Tells: tells("psu1", physics.SupplyWords)}},
		Feeds: []physics.Feed{{Name: "feed-a", Share: 1, Tells: tells("feed-a", physics.FeedWords)}},
		Tells: tells("node", physics.DeviceWords),
	}
}

func deviceOf(t *testing.T, d *physics.Device) *heat.Device {
	t.Helper()
	h, err := heat.New(d)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func allOn() heat.On {
	return heat.On{Parts: []bool{true, true}, Movers: []bool{true}, Supplies: []bool{true}}
}

// calm are readings that a device can have; others are laid over them.
func calm(others map[string]float64) func(string) float64 {
	at := map[string]float64{"air.in": 25, "air.given": 3, "left.in": 35, "left.given": 1.5, "left.open": 1, "gpu1.load": 0.5,
		"gpu1.cap": 300, "gpu1.job": 0, "gpu1.foul": 1, "board.watts": 60, "fan1.duty": 0.5}
	return func(id string) float64 {
		if v, ok := others[id]; ok {
			return v
		}
		v, ok := at[id]
		if !ok {
			panic("a reading of " + id)
		}
		return v
	}
}

func none(string) bool { return false }
func each(string) bool { return true }

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-9*max(1, math.Abs(b)) }

// Each word is told what the step came to, in the unit of the signals.
func TestTold(t *testing.T) {
	h := deviceOf(t, small())
	in := h.Input(allOn(), calm(nil), none)
	_, out, err := h.Rest(in)
	if err != nil {
		t.Fatal(err)
	}
	got, names := map[string]float64{}, h.Tells()
	h.Told(&in, &out, func(i int, is float64) { got[names[i]] = is })
	psu, gpu := out.Power.Supplies[0], out.Power.Parts[0]
	want := map[string]float64{
		"node.draw": psu.Drawn, "node.exhaust": out.Edge.Exhaust, "node.shed": out.Edge.Shed, "node.speed": 0.5,
		"main.flow": 0.05 * 60, "main.outlet": out.Air[0].Outlet,
		"left.flow": 1.5, "left.outlet": out.Coolant[0].Outlet, "left.heat": out.Edge.Coolant[0].Heat, "left.passes": 1.2,
		"gpu1.temperature": out.Parts[0].Temperature, "gpu1.inlet": 35, "gpu1.power": 300, "gpu1.clock": gpu.Clock,
		"fan1.rotation": 4500, "fan1.power": 10,
		"psu1.temperature": out.Supplies[0].Temperature, "psu1.inlet": out.Supplies[0].Inlet, "psu1.draw": psu.Drawn,
		"psu1.given": 370, "psu1.load": 0.185, "feed-a.draw": psu.Drawn,
	}
	if len(got) != len(want) || !slices.IsSorted(names) {
		t.Errorf("told %v, want each once and in order", names)
	}
	for id, is := range want {
		if v, ok := got[id]; !ok || !near(v, is) {
			t.Errorf("%s is told %v (%v), want %v", id, v, ok, is)
		}
	}
	for _, id := range []string{"node.shed", "left.heat", "node.exhaust", "psu1.load"} { // or the wants prove nothing
		if got[id] == 0 {
			t.Errorf("%s is 0 in this test", id)
		}
	}
}

func TestInput(t *testing.T) {
	h := deviceOf(t, small())
	t.Run("the readings, each in its place", func(t *testing.T) {
		in := h.Input(allOn(), calm(map[string]float64{"gpu1.job": 1, "left.open": 0.25}), none)
		if in.Load[0] != 0.5 || in.Load[1] != 60 || in.Cap[0] != 300 || !math.IsInf(in.Cap[1], 1) || !in.Ready[0] ||
			in.Ready[1] || in.Speed[0] != 0.5 || in.Edge.Air.Temperature != 25 || in.Edge.Coolant[0].Temperature != 35 ||
			in.Open[0] != 0.25 {
			t.Errorf("Input = %+v", in)
		}
	})
	t.Run("dirt, of which a part has no less than none", func(t *testing.T) {
		for reading, want := range map[float64]float64{3: 3, 1: 1, 0: 1} {
			in := h.Input(allOn(), calm(map[string]float64{"gpu1.foul": reading}), none)
			if !slices.Equal(in.Foul, []float64{want, 1}) {
				t.Errorf("at %v the parts are fouled by %v, want %v and 1", reading, in.Foul, want)
			}
		}
		d := small()
		d.Parts[0].Foul = ""
		if in := deviceOf(t, d).Input(allOn(), calm(nil), none); in.Foul != nil {
			t.Errorf("a device of which nothing says how dirty it is has %v", in.Foul)
		}
	})
	t.Run("a flow that nobody gave", func(t *testing.T) {
		in := h.Input(allOn(), calm(nil), none)
		if in.Edge.Air.Told {
			t.Error("the air is told a flow, and not left to the fans")
		}
		if c := in.Edge.Coolant[0]; !c.Told || !near(c.Flow, 1.5/60000) {
			t.Errorf("a coolant that nothing in the device moves has %+v, want what its signal starts at", c)
		}
	})
	t.Run("a flow that somebody gave", func(t *testing.T) {
		in := h.Input(allOn(), calm(nil), each)
		if a := in.Edge.Air; !a.Told || !near(a.Flow, 0.05) {
			t.Errorf("the air has %+v, want 3 m3/min", a)
		}
	})
	t.Run("a pump of its own, until a flow is given", func(t *testing.T) {
		d := small()
		d.Coolant[0].Stages = append([]physics.Stage{{Movers: []int{0}}}, d.Coolant[0].Stages...)
		d.Air.Streams[0].Stages = d.Air.Streams[0].Stages[1:]
		h := deviceOf(t, d)
		if h.Input(allOn(), calm(nil), none).Edge.Coolant[0].Told || !h.Input(allOn(), calm(nil), each).Edge.Coolant[0].Told {
			t.Error("whose word the flow is goes by something else than whether one was given")
		}
	})
	t.Run("a supply that no one gives power, and with it all", func(t *testing.T) {
		on := allOn()
		on.Supplies[0] = false
		in := h.Input(on, calm(nil), none)
		if slices.Contains(in.PartOn, true) || slices.Contains(in.MoverOn, true) {
			t.Errorf("Input = %+v, want all of it dark", in)
		}
	})
}

// No reading that a signal can hold is one that a step refuses.
func TestInputTakesAnyReading(t *testing.T) {
	h := deviceOf(t, small())
	for _, id := range h.Reads() {
		for _, v := range []float64{-999999999, -1, 2, 999999999} {
			in := h.Input(allOn(), calm(map[string]float64{id: v}), each)
			if _, _, err := h.Step(h.Start(25), in, 1); err != nil {
				t.Errorf("%s at %v: %v", id, v, err)
			}
		}
	}
	if got := h.Input(allOn(), calm(map[string]float64{"board.watts": 5000}), none).Load[1]; got != 5000 {
		t.Errorf("a draw of 5000 W is held to %v", got)
	}
}

func TestReads(t *testing.T) {
	reads := deviceOf(t, small()).Reads()
	slices.Sort(reads)
	if want := []string{"air.given", "air.in", "board.watts", "fan1.duty", "gpu1.cap", "gpu1.foul", "gpu1.job", "gpu1.load",
		"left.given", "left.in", "left.open"}; !slices.Equal(reads, want) {
		t.Errorf("Reads = %v, want %v", reads, want)
	}
}

// Two feeds give what the file has as the share of each.
func TestFeedShares(t *testing.T) {
	d := small()
	second := d.Supplies[0]
	second.Name, second.Feed, second.Tells = "psu2", 1, nil
	d.Supplies = append(d.Supplies, second)
	d.Feeds = []physics.Feed{{Name: "feed-a", Share: 0.7}, {Name: "feed-b", Share: 0.3}}
	d.Air.Streams[0].Stages[1].Supplies = []physics.Place{{Index: 0, Share: 0.5}, {Index: 1, Share: 0.5}}
	h, on := deviceOf(t, d), allOn()
	on.Supplies = []bool{true, true}
	_, out, err := h.Rest(h.Input(on, calm(nil), none))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := out.Power.Supplies[0].Given, out.Power.Supplies[1].Given; !near(a, 0.7*(a+b)) || a+b < 300 {
		t.Errorf("a feed with 0.7 of the draw gives %v W, and the other %v", a, b)
	}
}

// The body that Seen gives a part has its sensor read what it was asked for.
func TestWatts(t *testing.T) {
	if got, err := deviceOf(t, small()).Watts(0, 40, calm(map[string]float64{"gpu1.load": 0, "gpu1.job": 1})); err != nil ||
		math.Abs(got-150) > 1e-5 {
		t.Errorf("with work set up on it: %v W, %v, want 150", got, err)
	}
	d := small()
	d.Parts[0].Leaks, d.Parts[0].LeaksFrom, d.Parts[0].Lowest = 2, 40, 250
	h := deviceOf(t, d)
	for name, c := range map[string]struct {
		part   int
		sensor float64
		read   map[string]float64
		want   float64
	}{
		"by its load":                    {0, 40, map[string]float64{"gpu1.cap": 700}, 400},
		"a warm one leaks":               {0, 60, map[string]float64{"gpu1.cap": 700}, 440},
		"held by its cap":                {0, 40, nil, 300},
		"by no cap below its lowest":     {0, 40, map[string]float64{"gpu1.cap": 100}, 250},
		"one whose load is in watts":     {1, 40, nil, 60},
		"a load of more than all is all": {0, 40, map[string]float64{"gpu1.load": 50, "gpu1.cap": 900}, 700},
	} {
		got, err := h.Watts(c.part, c.sensor, calm(c.read))
		if err != nil || math.Abs(got-c.want) > 1e-5 {
			t.Errorf("%s: %v W, %v, want %v", name, got, err, c.want)
		}
	}
}

func TestSeen(t *testing.T) {
	d := small()
	d.Supplies[0].Body.Within = 0.1
	h := deviceOf(t, d)
	in := h.Input(allOn(), calm(map[string]float64{"gpu1.foul": 3}), none)
	state, out, err := h.Rest(in)
	if err != nil {
		t.Fatal(err)
	}
	// At 370 W given, the sensor of the supply is 0.1 K/W times its loss warmer than its body, and that of the GPU 3 x 0.01 x
	// 300.
	psu := out.Power.Supplies[0]
	for i, warmer := range []float64{9, 0, 0.1 * (psu.Drawn - psu.Given)} {
		if got := h.Seen(i, 50, &state, &out); !near(got, 50-warmer) {
			t.Errorf("body %d is at %v for a sensor at 50, want %v below it", i, got, warmer)
		}
	}
	if got := h.Sensors(); !slices.Equal(got, []string{"gpu1.temperature", "", "psu1.temperature"}) {
		t.Errorf("Sensors = %v", got)
	}
}

// A supply's points of efficiency are fitted, and numbers that make no device are refused.
func TestNew(t *testing.T) {
	d := small()
	d.Supplies[0].Loss, d.Supplies[0].Efficiency = [3]float64{}, []physics.Point{{Load: 0.1, Efficiency: 0.9},
		{Load: 0.2, Efficiency: 0.94}, {Load: 0.5, Efficiency: 0.96}, {Load: 1, Efficiency: 0.94}}
	h := deviceOf(t, d)
	_, out, err := h.Rest(h.Input(allOn(), calm(map[string]float64{"board.watts": 630}), none))
	if err != nil {
		t.Fatal(err)
	}
	if p := out.Power.Supplies[0]; math.Abs(p.Given/p.Drawn-0.96) > 0.005 {
		t.Errorf("a supply at %.2f of its rating has an efficiency of %.3f, want about 0.96", p.Load, p.Given/p.Drawn)
	}
	d.Supplies[0].Efficiency = []physics.Point{{Load: 0.5, Efficiency: 0.9}}
	if _, err := heat.New(d); err == nil {
		t.Error("one point makes a curve")
	}
	d = small()
	d.Parts[0].Body.Stores = 0
	if _, err := heat.New(d); err == nil {
		t.Error("a body that stores nothing makes a device")
	}
}
