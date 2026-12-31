// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"slices"
	"testing"

	grammar "github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/tyto/machine/signal"
)

func TestTold(t *testing.T) {
	parsed, err := grammar.Parse(map[string]string{"gpu1.a": "40.0", "gpu1.b": "sum(gpu1.a, 1.25)", "gpu1.c": "7"})
	if err != nil {
		t.Fatal(err)
	}
	g := signal.Of(parsed, "gpu1.a")
	if got := g.Moving(); !slices.Equal(got, []int{0, 1}) {
		t.Fatalf("what is told and what reads it are not all that moves: %v", got)
	}
	for what, c := range map[string]struct {
		told        *signal.Told
		held, by    map[int]string
		told1, sum1 string
	}{
		"nothing told, its own number": {told1: "40.0", sum1: "41.25"},
		"rounded, and read as rounded": {told: &signal.Told{Value: 61_249_999}, told1: "61.2", sum1: "62.45"},
		"in finer decimals":            {told: &signal.Told{Value: 61_250_000, Scale: 2}, told1: "61.25", sum1: "62.50"},
		"held": {told: &signal.Told{Value: 61_200_000}, held: map[int]string{0: "98"}, told1: "98",
			sum1: "99.25"},
		"offset":       {told: &signal.Told{Value: 61_200_000}, by: map[int]string{0: "-0.2"}, told1: "61.0", sum1: "62.25"},
		"past the end": {told: &signal.Told{Value: 1 << 62}, told1: "999999999.0"},
	} {
		s := g.Sampler()
		in := signal.Sampling{Live: []bool{true, true, true}, Held: c.held, Offset: c.by, Told: map[int]*signal.Told{0: c.told}}
		got := s.Sample(in)
		if got[0] != c.told1 || got[1] != c.sum1 {
			t.Errorf("%s: %q, want %q and %q", what, got, c.told1, c.sum1)
		}
		if c.told != nil { // the next tick's is another, which a sampler that goes on has to read
			c.told.Value, in.Again = 5_000_000, true
			if got := s.Sample(in); c.held == nil && c.by == nil && (got[1] != "6.25" && got[1] != "6.250") {
				t.Errorf("%s: told 5 on the next tick, %q", what, got)
			}
		}
	}
}

func TestSwing(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "noise(gpu1.heat, 0.5)", "gpu1.heat": "noise(40, 1)",
		"gpu1.cap": "past(gpu1.temp.upper-critical, 400, 700)"})
	at := func(id string) int { return slices.Index(g.Order(), id) }
	if got := g.Swing(at("gpu1.temp")); got != 1_500_000 {
		t.Errorf("Swing = %d, want that of both draws, 1.5", got)
	}
	if got := g.Swing(at("gpu1.cap")); got != 0 {
		t.Errorf("Swing of a signal that draws nothing = %d", got)
	}
}

// What noise can move a table by goes by how steep it is, and is no more than all of it.
func TestSwingOfTable(t *testing.T) {
	g := compiled(t, map[string]string{"a.temp": "noise(40, 1.5)", "a.other": "noise(50, 1)", "a.still": "40",
		"b.slow": "table(max(a.temp, a.other), 30: 0.30, 80: 0.80)", "b.step": "table(a.temp, 30: 0, 30.1: 1)",
		"b.still": "table(a.still, 0: 0, 700: 1)", "b.sum": "sum(b.slow, a.other)",
		"b.wait": "hysteresis(a.temp, 5)", "b.least": "min(a.temp, a.other)"})
	// 1.5 of a hundredth for each degree, and the last decimal that rounding can add to it.
	for id, want := range map[string]int64{"b.slow": 25_000, "b.step": 1_000_000, "b.still": 0, "b.sum": 1_025_000,
		"b.wait": 1_500_000, "b.least": 1_500_000} {
		if got := g.Swing(slices.Index(g.Order(), id)); got != want {
			t.Errorf("Swing of %s = %d, want %d", id, got, want)
		}
	}
}

func TestTell(t *testing.T) {
	g := compiled(t, map[string]string{"a.fine": "40.00", "a.whole": "7"})
	for v, want := range map[float64][2]string{61.2475: {"61.25", "61"}, -0.001: {"0.00", "0"},
		1e30: {"999999999.00", "999999999"}, -1e30: {"-999999999.00", "-999999999"}} {
		if got := [2]string{g.Tell(0, v).String(), g.Tell(1, v).String()}; got != want {
			t.Errorf("Tell %v = %q, want %q", v, got, want)
		}
	}
}

func TestDrawn(t *testing.T) {
	g := compiled(t, map[string]string{"a.heat": "40.0", "b.temp": "noise(a.heat, 0.5)", "c.sum": "sum(a.heat, 1)",
		"d.draw": "noise(40, 1)", "e.fixed": "1.5e-9"})
	for i, id := range g.Order() {
		if of, ok := g.Drawn(i); ok != (id == "b.temp") || ok && g.Order()[of] != "a.heat" {
			t.Errorf("Drawn(%s) = %d, %v", id, of, ok)
		}
	}
}
