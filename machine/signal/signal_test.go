// SPDX-License-Identifier: BSD-3-Clause

package signal_test

import (
	"errors"
	"maps"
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
			v, err := strconv.ParseFloat(g.Tick(1, tick, everything, dark, nil)["a.x"], 64)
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
			"an exponent":                             "1e3",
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
				if strings.Contains(err.Error(), canary) || def != "" && strings.Contains(err.Error(), def) {
					t.Errorf("the refusal %q quotes the definition", err)
				}
			})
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

func TestOn(t *testing.T) {
	t.Run("on takes its first value while the region is on and its second while it is off", func(t *testing.T) {
		g := compiled(t, map[string]string{"psu1.in": "on(host.power, 300, 40.5)", "gpu1.temp": "noise(47, 2)",
			"psu1.load": "on( host.power , sum(gpu1.temp, 200), 0 )", "fan1.rpm": "on(node.power, 9000, 0)"})
		if got := g.Tick(1, 5, everything, lit, nil); got["psu1.in"] != "300.0" || got["fan1.rpm"] != "9000" {
			t.Errorf("with every region on, Tick = %v; want 300.0 and 9000", got)
		}
		on := func(r string) bool { return r == "node.power" }
		got := g.Tick(1, 5, everything, on, nil)
		if got["psu1.in"] != "40.5" || got["psu1.load"] != "0" || got["fan1.rpm"] != "9000" {
			t.Errorf("with the host off, Tick = %v; want 40.5, 0 and 9000", got)
		}
		temp, _ := strconv.Atoi(got["gpu1.temp"])
		if lit := g.Tick(1, 5, everything, lit, nil); lit["psu1.load"] != strconv.Itoa(temp+200) {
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
		if got := g.Tick(1, 5, func(id string) bool { return id != "gpu1.temp" }, lit, nil); len(got) != 0 {
			t.Errorf("Tick = %v; want both left out", got)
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

func TestTick(t *testing.T) {
	t.Run("constants and sums keep the decimals they are written with", func(t *testing.T) {
		g := compiled(t, map[string]string{"a.x": "40", "a.y": "-3.25", "a.z": "0.50", "a.s": "sum(a.x, a.y, 2.5)",
			"a.n": "sum(a.y, -0.75)", "a.r": "a.z"})
		got := g.Tick(1, 100, everything, dark, nil)
		want := map[string]string{"a.x": "40", "a.y": "-3.25", "a.z": "0.50", "a.s": "39.25", "a.n": "-4.00", "a.r": "0.50"}
		if !maps.Equal(got, want) {
			t.Errorf("Tick = %v, want %v", got, want)
		}
	})
	t.Run("noise stays within its amplitude, in steps of its finest decimal, and moves", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "noise(47, 2)", "psu1.out": "noise(12.0, 0.25)"})
		whole, cents := regexp.MustCompile(`^-?[0-9]+$`), regexp.MustCompile(`^-?[0-9]+\.[0-9]{2}$`)
		temps, outs := map[string]int{}, map[string]int{}
		for tick := range int64(1000) {
			v := g.Tick(7, tick, everything, dark, nil)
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
			if got := g.Tick(3, tick, everything, dark, nil)["a.x"]; got != "33.5" {
				t.Fatalf("tick %d: %q, want 33.5", tick, got)
			}
		}
	})
	t.Run("a draw depends on seed, quantity and tick alone", func(t *testing.T) {
		defs := map[string]string{"gpu1.temp": "noise(40, 1000)", "gpu2.temp": "noise(40, 1000)"}
		g, again := compiled(t, defs), compiled(t, defs)
		forward := map[int64]map[string]string{}
		for tick := range int64(40) {
			forward[tick] = g.Tick(9, tick, everything, dark, nil)
		}
		sameAcross, sameSeed := 0, 0
		for tick := int64(39); tick >= 0; tick-- {
			back := again.Tick(9, tick, everything, dark, nil)
			back2 := again.Tick(9, tick, func(id string) bool { return id == "gpu1.temp" }, dark, nil)
			if !maps.Equal(back, forward[tick]) || back2["gpu1.temp"] != back["gpu1.temp"] {
				t.Fatalf("tick %d evaluated again, backwards or alone, = %v / %v, want %v", tick, back, back2,
					forward[tick])
			}
			if back["gpu1.temp"] == back["gpu2.temp"] {
				sameAcross++
			}
			if g.Tick(10, tick, everything, dark, nil)["gpu1.temp"] == back["gpu1.temp"] {
				sameSeed++
			}
		}
		if sameAcross > 2 || sameSeed > 2 {
			t.Errorf("of 40 ticks, %d drew the same for two quantities and %d the same under two seeds; want draws "+
				"keyed by quantity and seed", sameAcross, sameSeed)
		}
		if a, b := g.Tick(9, 1, everything, dark, nil)["gpu1.temp"], g.Tick(9, 2, everything, dark, nil)["gpu1.temp"]; a == b &&
			g.Tick(9, 3, everything, dark, nil)["gpu1.temp"] == a {
			t.Error("three ticks drew the same value; want draws keyed by tick")
		}
	})
	t.Run("a signal not live, and every signal reading it, is left out", func(t *testing.T) {
		g := compiled(t, map[string]string{"gpu1.temp": "noise(47, 2)", "gpu1.margin": "sum(gpu1.temp, -85)",
			"psu1.out": "12"})
		got := g.Tick(1, 5, func(id string) bool { return id != "gpu1.temp" }, dark, nil)
		if _, ok := got["gpu1.temp"]; ok || len(got) != 1 || got["psu1.out"] != "12" {
			t.Errorf("Tick with gpu1.temp not live = %v; want only psu1.out", got)
		}
		all := g.Tick(1, 5, everything, dark, nil)
		temp, _ := strconv.Atoi(all["gpu1.temp"])
		if all["gpu1.margin"] != strconv.Itoa(temp-85) {
			t.Errorf("Tick = %v; want gpu1.margin to read gpu1.temp's draw of the same tick", all)
		}
	})
}

var epochish = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
