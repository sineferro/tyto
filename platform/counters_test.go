// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// countedTree is the base hardware with three counters and the reset table rows given, and signals a machine runs.
func countedTree(rows string) string {
	return with("hardware.yaml", `  gpu1.temp: {from: "thermal(gpu1.power, ambient)"}
`, `  gpu1.temp: {from: "40"}
  gpu1.errors: {from: "counter(1)"}
  gpu1.lifetime: {from: "counter(1)"}
  psu1.uptime: {from: "counter(1)"}
counters:
`+rows)
}

func TestCounterTable(t *testing.T) {
	t.Run("the rows are read as written", func(t *testing.T) {
		hw := countedTree("  volatile: {signals: [\"gpu*.errors\"], lives: machine, resetOn: [perst, ac-loss]}\n" +
			"  kept: {signals: [gpu1.lifetime], lives: machine}\n  uptime: {signals: [psu1.uptime], lives: rly}\n")
		p, err := platform.Load(tree(map[string]string{"hardware.yaml": hw}), b1)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]platform.CounterRow{
			"volatile": {Signals: []string{"gpu*.errors"}, Lives: platform.InMachine, ResetOn: []string{"perst", "ac-loss"}},
			"kept":     {Signals: []string{"gpu1.lifetime"}, Lives: platform.InMachine},
			"uptime":   {Signals: []string{"psu1.uptime"}, Lives: "rly"},
		}
		if got := p.Hardware.Counters; !reflect.DeepEqual(got, want) {
			t.Errorf("Counters = %+v, want %+v", got, want)
		}
	})
	t.Run("a tree with no table loads with none", func(t *testing.T) {
		if p := load(t, tree(nil), b1); len(p.Hardware.Counters) != 0 {
			t.Errorf("Counters = %+v, want none", p.Hardware.Counters)
		}
	})
	for _, c := range []struct {
		name, rows string
		want       error
	}{
		{"a pattern that is not one", "  x: {signals: [\"gpu1.[\"], lives: machine}\n", platform.ErrMalformed},
		{"a row of no signals", "  x: {signals: [], lives: machine}\n", platform.ErrMalformed},
		{"a pattern that matches no signal", "  x: {signals: [\"fan*.errors\"], lives: machine}\n", platform.ErrReference},
		{"a signal two rows hold", "  x: {signals: [gpu1.errors], lives: machine}\n" +
			"  y: {signals: [\"gpu1.*\"], lives: machine}\n", platform.ErrMalformed},
		{"a place to live that is neither the machine nor a controller", "  x: {signals: [gpu1.errors], lives: gpu1}\n",
			platform.ErrReference},
		{"no place to live", "  x: {signals: [gpu1.errors]}\n", platform.ErrReference},
		{"an event that is not a plain name", "  x: {signals: [gpu1.errors], lives: machine, resetOn: [\"a b\"]}\n",
			platform.ErrMalformed},
		{"an event no part goes through", "  x: {signals: [gpu1.errors], lives: machine, resetOn: [brownout]}\n",
			platform.ErrMalformed},
		{"a pattern matching a signal that is not a counter", "  x: {signals: [\"gpu1.*\"], lives: machine}\n",
			platform.ErrMalformed},
		{"an event named twice", "  x: {signals: [gpu1.errors], lives: machine, resetOn: [perst, perst]}\n",
			platform.ErrMalformed},
		{"a key the row does not take", "  x: {signals: [gpu1.errors], lives: machine, resets: [perst]}\n",
			platform.ErrMalformed},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			_, err := platform.Load(tree(map[string]string{"hardware.yaml": countedTree(c.rows)}), b1)
			if !errors.Is(err, c.want) {
				t.Errorf("Load = %v, want %v", err, c.want)
			}
		})
	}
	t.Run("a counter living in the machine where a controller is named machine is refused", func(t *testing.T) {
		topo := with("topology.yaml", "  rly:\n",
			"  machine:\n    family: alpha\n    exposed: [oob]\n    levels: [REL-1.0]\n  rly:\n")
		rows := "  x: {signals: [gpu1.errors], lives: machine}\n"
		bundle := with("bundles/b1.yaml", "rly: REL-1.0}", "rly: REL-1.0, machine: REL-1.0}")
		hw := strings.Replace(countedTree(rows), "  rly: {sensors", "  machine: {}\n  rly: {sensors", 1)
		_, err := platform.Load(tree(map[string]string{"hardware.yaml": hw, "topology.yaml": topo,
			"bundles/b1.yaml": bundle}), b1)
		if !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("Load = %v, want ErrMalformed", err)
		}
	})
}
