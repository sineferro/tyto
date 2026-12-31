// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	grammar "github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/tyto/machine/signal"
)

func compiled(t testing.TB, defs map[string]string) *signal.Graph {
	t.Helper()
	g, err := signal.Compile(defs)
	if err != nil || g == nil {
		t.Fatalf("Compile(%v) = %v, %v", defs, g, err)
	}
	return g
}

// sampled is Sample by signal id, as the tests write the signals: live and held by id, and the texts it returns keyed
// by id, a signal left out absent.
func sampled(g *signal.Graph, seed uint64, tick int64, live, on func(string) bool, held map[string]string) map[string]string {
	return sampledAfter(g, seed, tick, live, on, held, nil)
}

// sampledAfter is sampled with last, by id, the texts the tick before left.
func sampledAfter(g *signal.Graph, seed uint64, tick int64, live, on func(string) bool, held,
	last map[string]string) map[string]string {
	order := g.Order()
	alive, holds, was := make([]bool, len(order)), map[int]string{}, make([]string, len(order))
	for i, id := range order {
		alive[i], was[i] = live(id), last[id]
		if text, ok := held[id]; ok {
			holds[i] = text
		}
	}
	out := map[string]string{}
	for i, text := range g.Sampler().Sample(signal.Sampling{Seed: seed, At: tick, Live: alive, On: on, Held: holds, Last: was}) {
		if text != "" {
			out[order[i]] = text
		}
	}
	return out
}

func everything(string) bool { return true }

// dark has every region off; lit every region on.
func dark(string) bool { return false }

func lit(string) bool { return true }

func TestFixed(t *testing.T) {
	t.Run("a whole definition in exponent form is the signal's text, as written, at every tick", func(t *testing.T) {
		defs := map[string]string{"a.x": "1.5e-254", "a.big": "-9.99E+400", "a.low": "1e-400", "a.pad": " \t2.50e+007 ",
			"a.full": "1.2345678901234567e0", "a.k": "2"}
		want := maps.Clone(defs)
		want["a.pad"] = "2.50e+007"
		g := compiled(t, defs)
		for tick := range int64(3) {
			if got := sampled(g, 7, tick, everything, lit, nil); !maps.Equal(got, want) {
				t.Fatalf("tick %d: Sample = %v, want %v", tick, got, want)
			}
		}
		if got := sampled(g, 7, 1, func(id string) bool { return id == "a.k" }, lit, nil); len(got) != 1 {
			t.Errorf("Sample with only a.k live = %v; want it alone", got)
		}
		if zero, ok := g.Zero("a.x"); ok {
			t.Errorf("Zero = %q; want none, as it is no counter", zero)
		}
	})
	t.Run("held it reads its held text, and whatever offset it is given it reads its own", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "1.5e-254"})
		for _, held := range []string{"2.5e+300", "7.5"} {
			if got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": held})["a.x"]; got != held {
				t.Errorf("held at %s it reads %q", held, got)
			}
		}
		got := g.Sampler().Sample(signal.Sampling{Seed: 1, At: 5, Live: []bool{true}, On: dark, Offset: map[int]string{0: "1"},
			Last: []string{"2.5e+300"}})
		if !slices.Equal(got, []string{"1.5e-254"}) {
			t.Errorf("offset by 1, and last read held, it reads %v, want its own text", got)
		}
	})
}

// FuzzSample holds a definition that parses to what its signal reads: one fixed in exponent form its own text, which it can be
// held at and which takes no offset, and any other a plain number or nothing.
func FuzzSample(f *testing.F) {
	for _, def := range []string{"1.5e-254", "-9.99E+400", " 2.50e+007\t", "24.50", "noise(40, 2)", "on(host.power, 1, -2.5)",
		"counter(2)", "sum(a.k, 1)", "noise(sum(a.k, -0.5), 0.125)",
		"table(max(a.k, noise(1, 3)), -1: 0.25, 30.5: 0.5)", "table(a.k, -999999999: -999999999, 999999999: 999999999)",
		"hysteresis(sum(a.k, 0.5), 2)", "min(a.k, 0.5)"} {
		f.Add(def)
	}
	f.Fuzz(func(t *testing.T, def string) {
		g, err := signal.Compile(map[string]string{"a.x": def, "a.k": "2"})
		if err != nil {
			return
		}
		got := sampled(g, 1, 5, everything, lit, nil)["a.x"]
		if text, fixed := grammar.Fixed(def); fixed {
			if got != text || !g.Takes("a.x", text) || g.Shifts("a.x", "1", "") {
				t.Fatalf("%q reads %q; want its own text, which it can be held at, and no offset taken", def, got)
			}
		} else if got != "" && !decimal.MatchString(got) {
			t.Fatalf("%q reads %q, no plain number", def, got)
		}
	})
}

func TestOn(t *testing.T) {
	t.Run("on takes its first value while the region is on and its second while it is off", func(t *testing.T) {
		g := compiled(t, map[string]string{"psu1.in": "on(host.power, 300, 40.5)", "gpu1.temp": "noise(47, 2)",
			"psu1.load": "on( host.power , sum(gpu1.temp, 200), 0 )", "fan1.rpm": "on(node.power, 9000, 0)"})
		if got := sampled(g, 1, 5, everything, lit, nil); got["psu1.in"] != "300.0" || got["fan1.rpm"] != "9000" {
			t.Errorf("with every region on, Sample = %v; want 300.0 and 9000", got)
		}
		on := func(r string) bool { return r == "node.power" }
		got := sampled(g, 1, 5, everything, on, nil)
		if got["psu1.in"] != "40.5" || got["psu1.load"] != "0" || got["fan1.rpm"] != "9000" {
			t.Errorf("with the host off, Sample = %v; want 40.5, 0 and 9000", got)
		}
		temp, _ := strconv.Atoi(got["gpu1.temp"])
		if lit := sampled(g, 1, 5, everything, lit, nil); lit["psu1.load"] != strconv.Itoa(temp+200) {
			t.Errorf("with the host on the load is %q, want the temperature's draw %d plus 200", lit["psu1.load"], temp)
		}
	})
	t.Run("a signal reading one left out is left out whichever branch on takes", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "40", "psu1.load": "on(host.power, 0, gpu1.temp)"})
		if got := sampled(g, 1, 5, func(id string) bool { return id != "gpu1.temp" }, lit, nil); len(got) != 0 {
			t.Errorf("Sample = %v; want both left out", got)
		}
	})
}

func TestPast(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "40", "gpu1.power": "past(gpu1.temp.upper-critical, 400.5, noise(700, 0))"})
	read := func(past func(string) bool) string {
		return g.Sampler().Sample(signal.Sampling{Live: []bool{true, true}, Past: past})[slices.Index(g.Order(), "gpu1.power")]
	}
	hot := func(limit string) bool { return limit == "gpu1.temp.upper-critical" }
	for want, past := range map[string]func(string) bool{"400.5": hot, "700.0": func(string) bool { return false }} {
		if got := read(past); got != want {
			t.Errorf("Sample = %q, want %q", got, want)
		}
	}
	if got := read(nil); got != "700.0" {
		t.Errorf("with nothing that says what is passed, Sample = %q, want 700.0", got)
	}
}

// Wrote gives the value of the text and not the finer one that the text was rounded from, which a limit would judge otherwise.
func TestWrote(t *testing.T) {
	g := compiled(t, map[string]string{"a.x": "noise(1.0, 0.5)", "a.y": "sum(a.x, 1.25)", "a.z": "7"})
	s, order := g.Sampler(), g.Order()
	held := map[int]string{slices.Index(order, "a.x"): "89.96"}
	for i, text := range s.Sample(signal.Sampling{Live: []bool{true, true, true}, Held: held}) {
		want, _, _ := grammar.Number(text)
		got, ok := s.Wrote(i, text)
		if _, isHeld := held[i]; ok == isHeld || ok && got != want {
			t.Errorf("Wrote(%s, %s) = %d, %v, want %d", order[i], text, got, ok, want)
		}
		if _, ok := s.Wrote(i, text+"0"); ok {
			t.Errorf("Wrote knows a text of %s that it did not write", order[i])
		}
	}
}

func TestGated(t *testing.T) {
	defs := map[string]string{"psu1.in": "on(host.power, 300, 40)", "psu1.load": "sum(psu1.in, gpu1.temp)",
		"gpu1.temp": "noise(47, 2)", "fan1.rpm": "on(node.power, 9000, 0)", "cpu1.temp": "33"}
	t.Run("the signals a region gates, by on or through an input, sorted", func(t *testing.T) {
		if got := compiled(t, defs).Gated("host.power"); !slices.Equal(got, []string{"psu1.in", "psu1.load"}) {
			t.Errorf("Gated = %v, want psu1.in and the load that reads it", got)
		}
	})
	t.Run("no signal for a region none reads, nor one another region gates", func(t *testing.T) {
		g := compiled(t, defs)
		if got := g.Gated("chassis.power"); len(got) != 0 {
			t.Errorf("Gated of a region no signal reads = %v, want none", got)
		}
		if got := g.Gated("node.power"); !slices.Equal(got, []string{"fan1.rpm"}) {
			t.Errorf("Gated = %v, want the fan alone, none of the host's", got)
		}
	})
}

func TestMoving(t *testing.T) {
	g := compiled(t, map[string]string{"a.level": "4", "a.sum": "sum(a.level, 1)", "a.on": "on(host.power, a.sum, 0)",
		"a.fixed": "1.5e-9", "b.draw": "noise(a.level, 1)", "b.reader": "sum(b.draw, a.level)",
		"b.branch": "on(host.power, 0, noise(1, 1))", "b.count": "counter(0)", "b.last": "b.reader"})
	order := g.Order()
	var got []string
	for _, i := range g.Moving() {
		got = append(got, order[i])
	}
	slices.Sort(got)
	if want := []string{"b.branch", "b.count", "b.draw", "b.last", "b.reader"}; !slices.Equal(got, want) {
		t.Errorf("the signals that move are %v, want those that draw or count and what reads them, %v", got, want)
	}
}

func TestSample(t *testing.T) {
	t.Run("constants and sums keep the decimals they are written with", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "40", "a.y": "-3.25", "a.z": "0.50", "a.s": "sum(a.x, a.y, 2.5)",
			"a.n": "sum(a.y, -0.75)", "a.r": "a.z"})
		got := sampled(g, 1, 100, everything, dark, nil)
		want := map[string]string{"a.x": "40", "a.y": "-3.25", "a.z": "0.50", "a.s": "39.25", "a.n": "-4.00", "a.r": "0.50"}
		if !maps.Equal(got, want) {
			t.Errorf("Sample = %v, want %v", got, want)
		}
	})
	t.Run("noise stays within its amplitude, in steps of its finest decimal, and moves", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "noise(47, 2)", "psu1.out": "noise(12.0, 0.25)"})
		whole, cents := regexp.MustCompile(`^-?[0-9]+$`), regexp.MustCompile(`^-?[0-9]+\.[0-9]{2}$`)
		temps, outs := map[string]int{}, map[string]int{}
		for tick := range int64(1000) {
			v := sampled(g, 7, tick, everything, dark, nil)
			temps[v["gpu1.temp"]]++
			outs[v["psu1.out"]]++
			n, err := strconv.ParseFloat(v["gpu1.temp"], 64)
			if !whole.MatchString(v["gpu1.temp"]) || err != nil || n < 45 || n > 49 {
				t.Fatalf("tick %d: gpu1.temp = %q, want a whole number in [45, 49]", tick, v["gpu1.temp"])
			}
			n, err = strconv.ParseFloat(v["psu1.out"], 64)
			if !cents.MatchString(v["psu1.out"]) || err != nil || n < 11.75 || n > 12.25 {
				t.Fatalf("tick %d: psu1.out = %q, want two decimals in [11.75, 12.25]", tick, v["psu1.out"])
			}
		}
		if len(temps) != 5 || len(outs) != 51 {
			t.Errorf("1000 ticks drew %d temperatures and %d outputs; want every step of each range, 5 and 51",
				len(temps), len(outs))
		}
	})
	t.Run("noise of no amplitude is its level", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "noise(33.5, 0)"})
		for tick := range int64(50) {
			if got := sampled(g, 3, tick, everything, dark, nil)["a.x"]; got != "33.5" {
				t.Fatalf("tick %d: %q, want 33.5", tick, got)
			}
		}
	})
	t.Run("a draw depends on seed, quantity and tick alone", func(t *testing.T) {
		defs := map[string]string{"gpu1.temp": "noise(40, 1000)", "gpu2.temp": "noise(40, 1000)"}
		g, again := compiled(t, defs), compiled(t, defs)
		forward := map[int64]map[string]string{}
		for tick := range int64(40) {
			forward[tick] = sampled(g, 9, tick, everything, dark, nil)
		}
		sameAcross, sameSeed := 0, 0
		for tick := int64(39); tick >= 0; tick-- {
			back := sampled(again, 9, tick, everything, dark, nil)
			back2 := sampled(again, 9, tick, func(id string) bool { return id == "gpu1.temp" }, dark, nil)
			if !maps.Equal(back, forward[tick]) || back2["gpu1.temp"] != back["gpu1.temp"] {
				t.Fatalf("tick %d evaluated again, backwards or alone, = %v / %v, want %v", tick, back, back2,
					forward[tick])
			}
			if back["gpu1.temp"] == back["gpu2.temp"] {
				sameAcross++
			}
			if sampled(g, 10, tick, everything, dark, nil)["gpu1.temp"] == back["gpu1.temp"] {
				sameSeed++
			}
		}
		if sameAcross > 2 || sameSeed > 2 {
			t.Errorf("of 40 ticks, %d drew the same for two quantities and %d the same under two seeds; want draws "+
				"keyed by quantity and seed", sameAcross, sameSeed)
		}
		at := func(tick int64) string { return sampled(g, 9, tick, everything, dark, nil)["gpu1.temp"] }
		if at(1) == at(2) && at(3) == at(1) {
			t.Error("three ticks drew the same value; want draws keyed by tick")
		}
	})
	t.Run("a signal not live, and every signal reading it, is left out", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "noise(47, 2)", "gpu1.margin": "sum(gpu1.temp, -85)",
			"psu1.out": "12"})
		got := sampled(g, 1, 5, func(id string) bool { return id != "gpu1.temp" }, dark, nil)
		if _, ok := got["gpu1.temp"]; ok || len(got) != 1 || got["psu1.out"] != "12" {
			t.Errorf("Sample with gpu1.temp not live = %v; want only psu1.out", got)
		}
		all := sampled(g, 1, 5, everything, dark, nil)
		temp, _ := strconv.Atoi(all["gpu1.temp"])
		if all["gpu1.margin"] != strconv.Itoa(temp-85) {
			t.Errorf("Sample = %v; want gpu1.margin to read gpu1.temp's draw of the same tick", all)
		}
	})
}

var epochish = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func TestCounter(t *testing.T) {
	t.Run("a counter adds its rate at each tick to what it last read, from zero where it read nothing", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.errors": "counter(2.5)", "gpu1.joules": "counter(on(host.power, 300, 20))"})
		if got := sampledAfter(g, 1, 5, everything, lit, nil, nil); got["gpu1.errors"] != "2.5" || got["gpu1.joules"] != "300" {
			t.Errorf("first tick = %v; want one tick's rate of each", got)
		}
		got := sampledAfter(g, 1, 6, everything, dark, nil, map[string]string{"gpu1.errors": "10.0", "gpu1.joules": "300"})
		if got["gpu1.errors"] != "12.5" || got["gpu1.joules"] != "320" {
			t.Errorf("after 10.0 and 300, with the host off = %v; want 12.5 and 320", got)
		}
	})
	t.Run("a counter never falls: a rate below zero adds nothing", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(on(host.power, 1, -1))"})
		if got := sampledAfter(g, 1, 5, everything, dark, nil, map[string]string{"a.c": "7"})["a.c"]; got != "7" {
			t.Errorf("a counter at 7 with a rate of -1 reads %q, want 7", got)
		}
	})
	t.Run("a counter stops at the most it can be written as: a whole count at 2^63-1, a fractional one in its decimals",
		func(t *testing.T) {
			g := compiled(t, map[string]string{"a.c": "counter(5)", "a.d": "counter(0.5)"})
			got := sampledAfter(g, 1, 5, everything, dark, nil,
				map[string]string{"a.c": "9223372036854775805", "a.d": "999999999.5"})
			if got["a.c"] != "9223372036854775807" || got["a.d"] != "999999999.9" {
				t.Errorf("near the top = %v; want 9223372036854775807 and 999999999.9", got)
			}
		})
	t.Run("a whole count past the range of a number counts on; a signal reading it reads nothing", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(on(host.power, 300, 20))", "a.r": "a.c"})
		got := sampledAfter(g, 1, 5, everything, lit, nil, map[string]string{"a.c": "64000000000"})
		if got["a.c"] != "64000000300" || len(got) != 1 {
			t.Errorf("Sample = %v; want the count alone at 64000000300", got)
		}
		if got := sampledAfter(g, 1, 5, everything, lit, nil, map[string]string{"a.c": "999999699"}); got["a.r"] != "999999999" {
			t.Errorf("Sample = %v; want the reader at the top of the range", got)
		}
		if got := sampledAfter(g, 1, 5, everything, lit, nil, map[string]string{"a.c": "999999700"}); len(got) != 1 {
			t.Errorf("Sample = %v; want the reader to read nothing one past the top", got)
		}
	})
	t.Run("a counter whose start it cannot count from reads it as it is, and counts no further", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(1)", "a.f": "counter(0.5)", "a.r": "a.c"})
		for _, start := range []string{"18446744073709551615", "1.5e3", "9223372036854775808"} {
			got := sampledAfter(g, 1, 5, everything, dark, nil, map[string]string{"a.c": start, "a.f": start})
			if got["a.c"] != start || got["a.f"] != start {
				t.Errorf("from %s, Sample = %v; want both at %s", start, got, start)
			}
			if _, ok := got["a.r"]; ok {
				t.Errorf("from %s, the reader reads %q; want nothing", start, got["a.r"])
			}
		}
		got := sampledAfter(g, 1, 5, everything, dark, nil, map[string]string{"a.f": "1234567890"})
		if got["a.f"] != "1234567890" {
			t.Errorf("a fractional counter past its range reads %q, want it as it is", got["a.f"])
		}
	})
	t.Run("a counter last read in finer decimals than its rate's counts on in them", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(1)", "a.d": "counter(0.5)"})
		got := sampledAfter(g, 1, 5, everything, dark, nil, map[string]string{"a.c": "4.25", "a.d": "999999999.95"})
		if got["a.c"] != "5.25" || got["a.d"] != "999999999.99" {
			t.Errorf("Sample = %v; want 5.25, and the top in its own decimals, 999999999.99", got)
		}
	})
	t.Run("a whole rate read finer than whole is rounded as any value is written", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.in": "1", "a.c": "counter(a.in)"})
		for in, want := range map[string]string{"1.5": "12", "1.49": "11", "2.5": "13"} {
			got := sampledAfter(g, 1, 5, everything, dark, map[string]string{"a.in": in}, map[string]string{"a.c": "10"})
			if got["a.c"] != want {
				t.Errorf("a rate held at %s added to 10 reads %q, want %s", in, got["a.c"], want)
			}
		}
	})
	t.Run("a signal reading a counter reads its new count", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(3)", "a.r": "a.c"})
		if got := sampledAfter(g, 1, 5, everything, dark, nil, map[string]string{"a.c": "4"}); got["a.r"] != "7" {
			t.Errorf("Sample = %v; want the reader at the counter's 7", got)
		}
	})
	t.Run("a held counter reads its held text; released, it counts on from what it last read", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(3)"})
		last := map[string]string{"a.c": "4"}
		if got := sampledAfter(g, 1, 5, everything, dark, map[string]string{"a.c": "50"}, last)["a.c"]; got != "50" {
			t.Errorf("held at 50, the counter reads %q", got)
		}
		if got := sampledAfter(g, 1, 6, everything, dark, nil, map[string]string{"a.c": "50"})["a.c"]; got != "53" {
			t.Errorf("released at 50, the counter reads %q, want 53", got)
		}
	})
	t.Run("a counter not live is left out and reads nothing new", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(3)"})
		none := func(string) bool { return false }
		if got := sampledAfter(g, 1, 5, none, dark, nil, map[string]string{"a.c": "4"}); len(got) != 0 {
			t.Errorf("Sample = %v; want it left out", got)
		}
	})
	t.Run("Zero is the text a counter resets to, in its decimals; no other signal has one", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(0.25)", "a.d": "counter(4)", "a.x": "3.5"})
		for id, want := range map[string]string{"a.c": "0.00", "a.d": "0"} {
			if got, ok := g.Zero(id); !ok || got != want {
				t.Errorf("Zero(%s) = %q, %v; want %q", id, got, ok, want)
			}
		}
		for _, id := range []string{"a.x", "a.none"} {
			if got, ok := g.Zero(id); ok {
				t.Errorf("Zero(%s) = %q; want none", id, got)
			}
		}
	})
}
