// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sineferro/tyto/machine/signal"
)

const curve = ", 30: 0.30, 60: 0.60, 80: 1)"

func TestTable(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "40.0", "gpu2.temp": "-50", "a.hot": "max(gpu1.temp, gpu2.temp)",
		"a.fans": "table(a.hot" + curve, "a.duty": "sum(a.fans, 0.001)",
		"b.steep": "table(gpu1.temp, -999999999: -999999999, 999999999: 999999999)"})
	at := func(temp string) map[string]string {
		return sampled(g, 1, 5, everything, lit, map[string]string{"gpu1.temp": temp})
	}
	for temp, want := range map[string]string{
		"-40": "0.30", "30": "0.30", "45": "0.45", "45.4": "0.45", "45.5": "0.46", "60": "0.60", "70": "0.80", "80": "1.00",
		"999999999": "1.00",
	} {
		if got := at(temp)["a.fans"]; got != want {
			t.Errorf("at %s it is %q, want %s", temp, got, want)
		}
	}
	// What reads it reads what is written.
	if got := at("45.4")["a.duty"]; got != "0.451" {
		t.Errorf("a sum over a table reads %q", got)
	}
	if got := at("-49"); got["a.hot"] != "-49.0" {
		t.Errorf("the most of -49 and -50 is %q", got["a.hot"])
	}
	if got := at("123456789"); got["b.steep"] != "123456789" {
		t.Errorf("a table over the whole range is %q at 123456789", got["b.steep"])
	}
}

// A sensor that is lost has the fans at their most: they never turn slower for want of a reading.
func TestTableMissing(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "40.0", "gpu2.temp": "35", "a.hot": "max(gpu1.temp, gpu2.temp)",
		"a.fans": "table(a.hot" + curve, "a.own": "table(max(gpu1.temp, gpu2.temp)" + curve,
		"a.off": "on(host.power, table(a.hot" + curve + ", 0.2)", "a.each": "max(table(gpu1.temp" + curve + ", gpu2.temp)",
		"a.count": "counter(1)", "a.wide": "table(a.count, 0: 0, 5: 7)"})
	lost := func(id string) bool { return id != "gpu1.temp" }
	got := sampled(g, 1, 5, lost, lit, nil)
	for id, want := range map[string]string{"a.hot": "", "a.fans": "1.00", "a.own": "1.00", "a.off": "1.00", "a.each": "35.00"} {
		if got[id] != want {
			t.Errorf("without a sensor %s reads %q, want %q", id, got[id], want)
		}
	}
	if got := sampled(g, 1, 5, lost, dark, nil)["a.off"]; got != "0.20" {
		t.Errorf("without a sensor, in a branch that is not taken, it reads %q", got)
	}
	if got := sampled(g, 1, 5, func(id string) bool { return id != "gpu2.temp" }, lit, nil)["a.each"]; got != "" {
		t.Errorf("without what is outside of its table it reads %q", got)
	}
	wide := map[string]string{"a.count": strconv.Itoa(1 << 60)}
	if got := sampled(g, 1, 5, everything, lit, wide)["a.wide"]; got != "7" {
		t.Errorf("by a count that no signal can read it is %q", got)
	}
}

// It rises at once, and falls only once it is back by more than its number.
func TestHysteresis(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "40.0", "a.hot": "hysteresis(gpu1.temp, 2)", "a.next": "sum(a.hot, 1)"})
	last := map[string]string{}
	for _, c := range []struct{ temp, want string }{{"40.0", "40.0"}, {"40.1", "40.1"}, {"38.1", "40.1"}, {"40.1", "40.1"},
		{"38.0", "38.0"}, {"36.5", "38.0"}, {"60.0", "60.0"}, {"-5.0", "-5.0"}} {
		last = sampledAfter(g, 1, 5, everything, lit, map[string]string{"gpu1.temp": c.temp}, last)
		if last["a.hot"] != c.want {
			t.Errorf("at %s it reads %q, want %s", c.temp, last["a.hot"], c.want)
		}
	}
	if last["a.next"] != "-4.0" {
		t.Errorf("what reads it reads %q", last["a.next"])
	}
	got := sampledAfter(g, 1, 5, func(id string) bool { return id != "gpu1.temp" }, lit, nil, map[string]string{"a.hot": "60.0"})
	if len(got) != 0 {
		t.Errorf("without a sensor there is %v", got)
	}
	// An offset would be added again at each tick to what it last read with it.
	in := signal.Sampling{Live: []bool{true, true, true}, Offset: map[int]string{1: "5"}, Last: []string{"40.0", "40.0", "41.0"}}
	if got := g.Sampler().Sample(in)[1]; got != "40.0" || g.Shifts("a.hot", "5", "") {
		t.Errorf("offset it reads %q", got)
	}
}

// The least of two caps, of which the one that is left still holds.
func TestLeast(t *testing.T) {
	g := compiled(t, map[string]string{"gpu1.temp": "40.0", "gpu2.temp": "-50", "a.low": "min(gpu1.temp, 300, gpu2.temp)",
		"a.own": "min(gpu1.temp, sum(gpu2.temp, 1))", "b.own": "noise(min(gpu1.temp, 7), 0)"})
	without := func(parts ...string) map[string]string {
		return sampled(g, 1, 5, func(id string) bool { return !slices.Contains(parts, id) }, lit, nil)
	}
	for _, c := range []struct {
		out  []string
		want [3]string
	}{
		{nil, [3]string{"-50.0", "-49.0", "7.0"}},
		{[]string{"gpu2.temp"}, [3]string{"40.0", "40.0", "7.0"}},
		{[]string{"gpu1.temp", "gpu2.temp"}, [3]string{"300.0", "", "7.0"}},
	} {
		got := without(c.out...)
		if is := [3]string{got["a.low"], got["a.own"], got["b.own"]}; is != c.want {
			t.Errorf("without %v they read %q, want %q", c.out, is, c.want)
		}
	}
}

func TestLacks(t *testing.T) {
	g := compiled(t, map[string]string{"a.x": "1", "b.x": "2", "c.x": "max(b.x, table(a.x, 0: 0, 1: 1))"})
	for lost, want := range map[int]bool{0: false, 1: true} {
		if at, lacks := g.Lacks(2, func(i int) bool { return i == lost }); lacks != want || lacks && at != lost {
			t.Errorf("without the signal at %d it lacks %v at %d, want %v", lost, lacks, at, want)
		}
	}
}
