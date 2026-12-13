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
		got := g.Tick(1, 5, everything, dark, map[string]string{"gpu1.temp": "91.25"})
		if got["gpu1.temp"] != "91.25" || got["gpu1.margin"] != "5.7" || got["psu1.rating"] != "3000" {
			t.Errorf("Tick = %v; want 91.25, its margin 5.7 and the rating", got)
		}
		free := g.Tick(1, 5, everything, dark, nil)
		temp, err := strconv.Atoi(free["gpu1.temp"])
		if err != nil || temp < 38 || temp > 42 {
			t.Errorf("with nothing held the temperature is %q, want the graph's draw", free["gpu1.temp"])
		}
	})
	t.Run("a held signal that may not be sampled is left out, and so is each signal reading it", func(t *testing.T) {
		g := compiled(t, defs)
		got := g.Tick(1, 5, func(id string) bool { return id != "gpu1.temp" }, dark,
			map[string]string{"gpu1.temp": "91.25"})
		if _, ok := got["gpu1.temp"]; ok || len(got) != 1 {
			t.Errorf("Tick = %v; want only the rating", got)
		}
	})
	t.Run("a value a held input drives out of range is left out, and so is each signal reading it", func(t *testing.T) {
		a8 := "sum(" + strings.Repeat("a.x, ", 7) + "a.x)"
		g := compiled(t, map[string]string{"a.x": "1", "a.y": a8, "a.z": "sum(a.y, 1)",
			"a.d": "sum(" + strings.Repeat("a.y, ", 7) + "a.y)", "a.k": "2"})
		got := g.Tick(1, 5, everything, dark, map[string]string{"a.x": "100000000"})
		if got["a.y"] != "800000000" || got["a.z"] != "800000001" || len(got) != 4 {
			t.Errorf("Tick = %v; want the sums in range and the one past it left out", got)
		}
		if got := g.Tick(1, 5, everything, dark, map[string]string{"a.x": "-999999999"}); len(got) != 2 {
			t.Errorf("held below the range, Tick = %v; want every sum left out", got)
		}
		if got := g.Tick(1, 5, everything, dark, map[string]string{"a.x": "2"}); got["a.d"] != "128" || got["a.z"] != "17" {
			t.Errorf("held in range, Tick = %v; want the sums of the held value", got)
		}
	})
}

func TestNumber(t *testing.T) {
	for _, s := range []string{"36.25", "-3", "0.123456", "999999999.999999", "0"} {
		if !signal.Number(s) {
			t.Errorf("Number(%q) = false, want a number a definition can write", s)
		}
	}
	for _, s := range []string{"", "1e3", "1.1234567", "1234567890", " 1", "1.", "-", "+1", "0x1", "NaN"} {
		if signal.Number(s) {
			t.Errorf("Number(%q) = true, want refused", s)
		}
	}
}
