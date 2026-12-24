// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"errors"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/signal"
)

// canary marks text a refusal must never quote.
const canary = "zq9canary"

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

func TestCompile(t *testing.T) {
	t.Run("the order puts each signal after what it reads, and lists what each reads", func(t *testing.T) {
		g := compiled(t, map[string]string{
			"psu1.out":   "noise(12.0, 0.25)",
			"gpu1.temp":  "noise(sum(psu1.out, 28), 2)",
			"gpu1.power": "sum( gpu1.temp , psu1.out,-1 )",
			"amb":        "21",
		})
		if got, want := g.Order(), []string{"amb", "psu1.out", "gpu1.temp", "gpu1.power"}; !slices.Equal(got, want) {
			t.Errorf("Order = %v, want %v", got, want)
		}
		for id, want := range map[string][]string{"amb": nil, "psu1.out": nil, "gpu1.temp": {"psu1.out"},
			"gpu1.power": {"gpu1.temp", "psu1.out"}} {
			if got := g.Inputs(id); !slices.Equal(got, want) {
				t.Errorf("Inputs(%s) = %v, want %v", id, got, want)
			}
		}
	})
	t.Run("noise that reaches the edge of the range is taken", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "noise(-999999999, 0.999999)"})
		for tick := range int64(20) {
			v, err := strconv.ParseFloat(sampled(g, 1, tick, everything, dark, nil)["a.x"], 64)
			if err != nil || v < -999999999.999999 {
				t.Fatalf("tick %d: %v, %v; want a number in range", tick, v, err)
			}
		}
	})
	t.Run("a definition the graph cannot evaluate is refused, unquoted", func(t *testing.T) {
		deep := strings.Repeat("sum(", 9) + "1" + strings.Repeat(")", 9)
		deepOn := strings.Repeat("sum(", 8) + "on(host.power, 1, 2)" + strings.Repeat(")", 8)
		for name, def := range map[string]string{
			"empty":                                   "",
			"blank":                                   "   ",
			"an unknown function":                     canary + "(1)",
			"an unknown signal":                       "sum(" + canary + ", 1)",
			"trailing text":                           "noise(1, 1) " + canary,
			"an unclosed call":                        "sum(1, 2",
			"a stray close":                           "1)",
			"an empty argument":                       "sum(1, , 2)",
			"a call with no arguments":                "sum()",
			"a bare function name":                    "noise",
			"noise of one argument":                   "noise(1)",
			"a noise amplitude that is not a number":  "noise(1, amb)",
			"a negative noise amplitude":              "noise(1, -1)",
			"two noises in one signal":                "sum(noise(1, 1), noise(2, 1))",
			"a number too long":                       "1234567890",
			"too many decimals":                       "1.1234567",
			"a number with no digits after the point": "1.",
			"an exponent of two whole digits":         "12e3",
			"an exponent led by a zero":               "0.5e3",
			"a zero in exponent form":                 "0e0",
			"an exponent of no digits":                "1e",
			"an exponent of four digits":              "1e0001",
			"an exponent past the bound":              "1e401",
			"an exponent past the bound below":        "1e-401",
			"a zero exponent with a minus":            "1e-00",
			"an exponent after too many decimals":     "1.00000000000000001e-9",
			"no digits between a dot and an e":        "1.e3",
			"an exponent signed twice":                "1e+-3",
			"an exponent with text after it":          "1e3 x",
			"an exponent in a sum":                    "sum(1.5e-254, 1)",
			"an exponent after 7 decimals in a sum":   "sum(1.2345678e-9, 1)",
			"an exponent of a capital E in a sum":     "sum(1E3, 1)",
			"an exponent below zero in a sum":         "sum(-1.5e-9, 1)",
			"an exponent in noise":                    "noise(1.5e-9, 0)",
			"an exponent as an amplitude":             "noise(1, 1.5e-9)",
			"an exponent in on":                       "on(host.power, 1.5e-9, 0)",
			"a counter of an exponent":                "counter(1.5e-9)",
			"a plus sign":                             "+1",
			"calls nested too deep":                   deep,
			"too many arguments":                      "sum(1, 2, 3, 4, 5, 6, 7, 8, 9)",
			"a sum out of range":                      "sum(" + strings.Repeat("999999999, ", 7) + "999999999)",
			"a reference to itself":                   "sum(x.self, 1)",
			"a non-ASCII byte":                        "sum(1, \xff)",
			"a quote":                                 `"1"`,
			"a function the graph does not model yet": "thermal(1, 2)",
			"a definition too long, and only that":    "sum(1," + strings.Repeat(" ", 300) + "1)",
			"noise that could leave the range":        "noise(999999999, 1)",
			"a number run into a name":                "sum(1a, 2)",
			"on with no comma after its region":       "on(host.power 11, 2)",
			"on of four arguments":                    "on(host.power, 1, 2, 3)",
			"on of a region that is not a name":       "on(1, 2, 3)",
			"on of a region that is a call":           "on(sum(1), 2, 3)",
			"on nested too deep":                      deepOn,
			"on that could leave the range":           "sum(on(host.power, 999999999, 0), 999999999)",
			"two noises across on's branches":         "on(host.power, noise(1, 1), noise(2, 1))",
			"a counter of no rate":                    "counter()",
			"a counter of two rates":                  "counter(1, 2)",
			"a counter inside a sum":                  "sum(counter(1), 1)",
			"a counter inside on":                     "on(host.power, counter(1), 0)",
			"noise of a counter":                      "noise(counter(1), 1)",
			"a counter of a counter":                  "counter(counter(1))",
			"a rate that could leave the range":       "counter(sum(999999999, 999999999))",
		} {
			t.Run(name, func(t *testing.T) {
				defs := map[string]string{"amb": "21", "x.self": def}
				if name != "a reference to itself" {
					defs = map[string]string{"amb": "21", "x.y": def}
				}
				g, err := signal.Compile(defs)
				if !errors.Is(err, signal.ErrDefinition) || g != nil {
					t.Fatalf("Compile = %v, %v; want refused", g, err)
				}
				if got, want := errors.Is(err, signal.ErrExponent), strings.Contains(name, "xponent"); got != want {
					t.Errorf("Compile = %v; want ErrExponent: %v", err, want)
				}
				if strings.Contains(err.Error(), canary) || def != "" && strings.Contains(err.Error(), def) {
					t.Errorf("the refusal %q quotes the definition", err)
				}
			})
		}
	})
	t.Run("of two refusals, the one of the id first in byte order is given, every run", func(t *testing.T) {
		defs := map[string]string{"a.x": "sum(1.5e-254, 1)", "b.x": "sum(1a, 2)"}
		for range 64 {
			if _, err := signal.Compile(defs); !errors.Is(err, signal.ErrExponent) {
				t.Fatalf("Compile = %v; want a.x's refusal, ErrExponent", err)
			}
		}
	})
	t.Run("a cycle through several signals is refused", func(t *testing.T) {
		_, err := signal.Compile(map[string]string{"a.x": "sum(b.x, 1)", "b.x": "sum(c.x, 1)", "c.x": "sum(a.x, 1)",
			"d.x": "1"})
		if !errors.Is(err, signal.ErrDefinition) {
			t.Errorf("Compile of a cycle = %v; want refused", err)
		}
	})
	t.Run("a signal id that is not a plain dotted name is refused", func(t *testing.T) {
		for _, id := range []string{"", "a b", "a(b)", "1a", "a,b"} {
			if _, err := signal.Compile(map[string]string{id: "1"}); !errors.Is(err, signal.ErrDefinition) {
				t.Errorf("Compile with id %q = %v; want refused", id, err)
			}
		}
	})
}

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
	t.Run("no signal may read one, whatever reads it", func(t *testing.T) {
		for _, def := range []string{"a.x", "sum(a.x, 1)", "noise(a.x, 1)", "on(host.power, 1, a.x)", "counter(a.x)"} {
			g, err := signal.Compile(map[string]string{"a.x": "1.5e-254", "a.r": def})
			if !errors.Is(err, signal.ErrExponent) || g != nil {
				t.Errorf("Compile of %s = %v, %v; want ErrExponent", def, g, err)
			}
			compiled(t, map[string]string{"a.x": "1.5", "a.r": def})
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

// FuzzCompile holds a definition to its graph: a fixed one reads its own text, which is a number that is not zero, and
// is read by no other; any other, where it compiles, reads a plain number or nothing.
func FuzzCompile(f *testing.F) {
	for _, def := range []string{"1.5e-254", "-9.99E+400", "1e401", "1e-00", " 2.50e+007\t", "12e3", "0e0", "1e", "1.e3",
		"1e99999999999999999999", "sum(1e3, 1)", "noise(1, 1e3)", "24.50", "noise(40, 2)", "on(host.power, 1, -2.5)",
		"counter(2)", "sum(a.k, 1)", "", "1e3 x", "1.00000000000000001e-9"} {
		f.Add(def)
	}
	f.Fuzz(func(t *testing.T, def string) {
		g, err := signal.Compile(map[string]string{"a.x": def, "a.k": "2"})
		text, fixed := signal.Fixed(def)
		if err != nil {
			if !errors.Is(err, signal.ErrDefinition) || fixed && len(def) <= 256 {
				t.Fatalf("%q, fixed %v: %v", def, fixed, err)
			}
			return
		}
		got := sampled(g, 1, 5, everything, lit, nil)["a.x"]
		if !fixed {
			if got != "" && !decimal.MatchString(got) {
				t.Fatalf("%q reads %q, no plain number", def, got)
			}
			return
		}
		if got != text || text != strings.Trim(def, " \t") || !g.Takes("a.x", text) || g.Shifts("a.x", "1", "") {
			t.Fatalf("%q reads %q; want its own text, which it can be held at, and no offset taken", def, got)
		}
		if n, ok := new(big.Rat).SetString(text); !ok || n.Sign() == 0 {
			t.Fatalf("%q is no number but zero", text)
		}
		if _, err := signal.Compile(map[string]string{"a.x": def, "a.r": "a.x"}); err == nil {
			t.Fatalf("a signal reads %q", def)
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
	t.Run("a region is not a signal: it is no input, and the graph lists it", func(t *testing.T) {
		g := compiled(t, map[string]string{"psu1.load": "on(host.power, sum(gpu1.temp, 1), on(node.power, 2, 0))",
			"gpu1.temp": "40", "psu1.in": "on(host.power, 1, 0)"})
		if got := g.Inputs("psu1.load"); !slices.Equal(got, []string{"gpu1.temp"}) {
			t.Errorf("Inputs = %v, want only the signal it reads", got)
		}
		if got := g.Regions(); !slices.Equal(got, []string{"host.power", "node.power"}) {
			t.Errorf("Regions = %v, want each region named, sorted, once", got)
		}
		if got := compiled(t, map[string]string{"a.x": "1"}).Regions(); len(got) != 0 {
			t.Errorf("a graph naming no region lists %v", got)
		}
	})
	t.Run("a signal reading one left out is left out whichever branch on takes", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "40", "psu1.load": "on(host.power, 0, gpu1.temp)"})
		if got := sampled(g, 1, 5, func(id string) bool { return id != "gpu1.temp" }, lit, nil); len(got) != 0 {
			t.Errorf("Sample = %v; want both left out", got)
		}
	})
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
	t.Run("a sum over a counter is refused: a count may reach the top of the range", func(t *testing.T) {
		if _, err := signal.Compile(map[string]string{"a.c": "counter(1)", "a.s": "sum(a.c, 1)"}); !errors.Is(err,
			signal.ErrDefinition) {
			t.Errorf("Compile = %v; want refused", err)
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
