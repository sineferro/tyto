// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine/signal"
)

func TestHeld(t *testing.T) {
	defs := map[string]string{"gpu1.temp": "noise(40, 2)", "gpu1.margin": "sum(gpu1.temp, -85.5)", "psu1.rating": "3000"}
	t.Run("a held signal reads its held text, and each signal reading it reads that value", func(t *testing.T) {
		g := compiled(t, defs)
		got := sampled(g, 1, 5, everything, dark, map[string]string{"gpu1.temp": "91.25"})
		if got["gpu1.temp"] != "91.25" || got["gpu1.margin"] != "5.8" || got["psu1.rating"] != "3000" {
			t.Errorf("Sample = %v; want 91.25, its margin 5.75 rounded to 5.8, and the rating", got)
		}
		free := sampled(g, 1, 5, everything, dark, nil)
		temp, err := strconv.Atoi(free["gpu1.temp"])
		if err != nil || temp < 38 || temp > 42 {
			t.Errorf("with nothing held the temperature is %q, want the graph's draw", free["gpu1.temp"])
		}
	})
	t.Run("a held signal that may not be sampled is left out, and so is each signal reading it", func(t *testing.T) {
		g := compiled(t, defs)
		got := sampled(g, 1, 5, func(id string) bool { return id != "gpu1.temp" }, dark,
			map[string]string{"gpu1.temp": "91.25"})
		if _, ok := got["gpu1.temp"]; ok || len(got) != 1 {
			t.Errorf("Sample = %v; want only the rating", got)
		}
	})
	t.Run("a value a held input drives out of range is left out, and so is each signal reading it", func(t *testing.T) {
		a8 := "sum(" + strings.Repeat("a.x, ", 7) + "a.x)"
		g := compiled(t, map[string]string{"a.x": "1", "a.y": a8, "a.z": "sum(a.y, 1)",
			"a.d": "sum(" + strings.Repeat("a.y, ", 7) + "a.y)", "a.k": "2"})
		got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": "100000000"})
		if got["a.y"] != "800000000" || got["a.z"] != "800000001" || len(got) != 4 {
			t.Errorf("Sample = %v; want the sums in range and the one past it left out", got)
		}
		if got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": "-999999999"}); len(got) != 2 {
			t.Errorf("held below the range, Sample = %v; want every sum left out", got)
		}
		if got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": "2"}); got["a.d"] != "128" || got["a.z"] != "17" {
			t.Errorf("held in range, Sample = %v; want the sums of the held value", got)
		}
		g = compiled(t, map[string]string{"a.x": "0", "a.up": "sum(a.x, 999999999)", "a.down": "sum(a.x, -999999999)"})
		if got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": "0.5"}); got["a.down"] != "-999999999" ||
			len(got) != 2 {
			t.Errorf("held at 0.5, Sample = %v; want the sum that rounds past the range left out", got)
		}
		if got := sampled(g, 1, 5, everything, dark, map[string]string{"a.x": "-0.5"}); got["a.up"] != "999999999" ||
			len(got) != 2 {
			t.Errorf("held at -0.5, Sample = %v; want the sum that rounds past the range left out", got)
		}
	})
}

// A signal is held at a number a definition can write; a count of a whole rate, also at a whole number to 2^63-1; and one
// fixed in exponent form, which nothing reads, also at a number in that form.
func TestTakes(t *testing.T) {
	g := compiled(t, map[string]string{"a.x": "3", "a.c": "counter(1)", "a.f": "counter(0.5)", "a.e": "1.5e-254"})
	numbers := []string{"36.25", "-3", "0.123456", "999999999.999999", "0"}
	for _, c := range []struct {
		id         string
		takes, not []string
	}{
		{"a.x", numbers, []string{"", "1e3", "1.1234567", "1234567890", " 1", "1.", "-", "+1", "0x1", "NaN"}},
		{"a.c", append(numbers, "1234567890", "9223372036854775807"),
			[]string{"9223372036854775808", "+1", "1e3", "", "007", "-07", "00.5"}},
		{"a.f", numbers, []string{"1234567890", "9223372036854775807", "007"}},
		{"a.x", []string{"007"}, []string{"1.5e-254"}},
		{"a.none", nil, numbers},
		{"a.e", append(numbers, "1.5e-254", "-2.50E+07"), []string{"", "12e3", " 1.5e-254", "1.5e-254 ", "1e401", "0e0"}},
	} {
		for _, s := range c.takes {
			if !g.Takes(c.id, s) {
				t.Errorf("Takes(%s, %q) = false, want taken", c.id, s)
			}
		}
		for _, s := range c.not {
			if g.Takes(c.id, s) {
				t.Errorf("Takes(%s, %q) = true, want refused", c.id, s)
			}
		}
	}
}

func TestGiven(t *testing.T) {
	g := compiled(t, map[string]string{"psu1.load": "2500", "psu1.total": "sum(psu1.load, 50)"})
	at := func(text string) map[int]string { return map[int]string{0: text} }
	for what, c := range map[string]struct {
		held, given, offset map[int]string
		load, total         string
	}{
		"given nothing":             {load: "2500", total: "2550"},
		"given a value":             {given: at("3100.5"), load: "3100.5", total: "3151"},
		"given one and held":        {given: at("3100.5"), held: at("7"), load: "7", total: "57"},
		"given one and offset":      {given: at("3100.5"), offset: at("0.25"), load: "3100.75", total: "3151"},
		"given one offset past all": {given: at("999999999"), offset: at("1")},
	} {
		got := g.Sampler().Sample(signal.Sampling{Seed: 1, At: 5, Live: []bool{true, true}, On: dark, Held: c.held,
			Given: c.given, Offset: c.offset, Last: make([]string, 2)})
		if got[0] != c.load || got[1] != c.total {
			t.Errorf("%s: Sample = %q; want %q and its sum %q", what, got, c.load, c.total)
		}
	}
}

func TestOffset(t *testing.T) {
	defs := map[string]string{"gpu1.temp": "noise(40, 2)", "gpu1.margin": "sum(gpu1.temp, -85)", "psu1.rating": "3000"}
	offset := func(g *signal.Graph, held, by map[string]string) map[string]string {
		order := g.Order()
		alive, holds, offsets := make([]bool, len(order)), map[int]string{}, map[int]string{}
		for i, id := range order {
			alive[i] = true
			if text, ok := held[id]; ok {
				holds[i] = text
			}
			if text, ok := by[id]; ok {
				offsets[i] = text
			}
		}
		out := map[string]string{}
		for i, text := range g.Sampler().Sample(signal.Sampling{Seed: 1, At: 5, Live: alive, On: dark, Held: holds,
			Offset: offsets, Last: make([]string, len(order))}) {
			if text != "" {
				out[order[i]] = text
			}
		}
		return out
	}
	g := compiled(t, defs)
	free := sampled(g, 1, 5, everything, dark, nil)
	t.Run("an offset signal reads the model's value and the offset, and each signal reading it reads that", func(t *testing.T) {
		got := offset(g, nil, map[string]string{"gpu1.temp": "50"})
		temp, _ := strconv.Atoi(free["gpu1.temp"])
		if want := strconv.Itoa(temp + 50); got["gpu1.temp"] != want || got["gpu1.margin"] != strconv.Itoa(temp-35) {
			t.Errorf("Sample = %v; want the draw %d and 50, and its margin", got, temp)
		}
	})
	t.Run("an offset finer than the signal is written in its own decimals", func(t *testing.T) {
		if got := offset(g, nil, map[string]string{"psu1.rating": "-2999.5"}); got["psu1.rating"] != "0.5" {
			t.Errorf("Sample = %v; want the rating at 0.5", got)
		}
	})
	t.Run("a counter is never offset", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.c": "counter(0.5)"})
		if got := offset(g, nil, map[string]string{"a.c": "1"}); got["a.c"] != "0.5" {
			t.Errorf("Sample = %v; want the count from zero alone, 0.5", got)
		}
	})
	t.Run("a held signal reads its held text, whatever its offset", func(t *testing.T) {
		got := offset(g, map[string]string{"psu1.rating": "7"}, map[string]string{"psu1.rating": "1"})
		if got["psu1.rating"] != "7" {
			t.Errorf("Sample = %v; want the rating held at 7", got)
		}
	})
	t.Run("an offset that drives a signal past the range leaves it out, and each signal reading it", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "999999990", "a.y": "sum(a.x, 1)", "a.k": "2"})
		if got := offset(g, nil, map[string]string{"a.x": "9.999999"}); got["a.x"] != "999999999.999999" || got["a.y"] != "" {
			t.Errorf("Sample = %v; want the signal at the top of the range and its reader left out", got)
		}
		if got := offset(g, nil, map[string]string{"a.x": "10"}); len(got) != 1 {
			t.Errorf("Sample = %v; want only the constant", got)
		}
	})
}

// Shifts takes a number written as it is written back, of a signal that is no counter, that cannot leave the range.
func TestShifts(t *testing.T) {
	g := compiled(t, map[string]string{"a.x": "noise(40, 2)", "a.c": "counter(1)", "a.big": "999999990",
		"a.e": "1.5e-254"})
	for _, c := range []struct {
		id         string
		takes, not []string
	}{
		{"a.x", []string{"50", "-2.5", "0", "0.000001", "999999957.999999", "-999999957"},
			[]string{"", "05", "-05", "-0", "-0.0", "00.5", "+1", "1e3", "1.", ".5", "1.1234567", "999999958", "-999999958",
				"x"}},
		{"a.big", []string{"9.999999", "-9"}, []string{"10"}},
		{"a.c", nil, []string{"1", "0"}},
		{"a.e", nil, []string{"1", "0", "1e3", "1.5e-254"}},
		{"a.none", nil, []string{"1"}},
	} {
		for _, s := range c.takes {
			if !g.Shifts(c.id, s, "") {
				t.Errorf("Shifts(%s, %q) = false, want taken", c.id, s)
			}
		}
		for _, s := range c.not {
			if g.Shifts(c.id, s, "") {
				t.Errorf("Shifts(%s, %q) = true, want refused", c.id, s)
			}
		}
	}
	// A signal given a value is read from it in place of its own, and so is offset from it.
	for _, c := range []struct {
		id, by, given string
		ok            bool
	}{{"a.big", "10", "1", true}, {"a.x", "1", "999999999", false}, {"a.x", "-1", "-999999999", false}} {
		if g.Shifts(c.id, c.by, c.given) != c.ok {
			t.Errorf("Shifts(%s, %q) given %s = %t, want %t", c.id, c.by, c.given, !c.ok, c.ok)
		}
	}
}
