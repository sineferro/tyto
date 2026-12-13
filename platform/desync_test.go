// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// effectsOf is a YAML flow list of n rules, each for a word of the vocabulary taken round, the first n of 8 distinct.
func effectsOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("{effect: %s, outcome: dropped}", platform.DesyncEffects[i%len(platform.DesyncEffects)])
	}
	return "[" + strings.Join(vs, ", ") + "]"
}

func TestDesyncParameters(t *testing.T) {
	t.Run("T-MODEL-383", func(t *testing.T) {
		for _, c := range []struct {
			name, effects string
			loads         bool
		}{
			{"a dropped effect", "[{effect: power-on, outcome: dropped}]", true},
			{"a deferred effect to a power cycle", "[{effect: boot-order, outcome: deferred, until: dc-cycle}]", true},
			{"each effect word", effectsOf(8), true},
			{"each event a deferred effect waits for", "[{effect: boot-order, outcome: deferred, until: host-reset}, " +
				"{effect: settings, outcome: deferred, until: ac-cycle}, " +
				"{effect: media, outcome: deferred, until: controller-reset}, " +
				"{effect: boot-override, outcome: deferred, until: power-on}]", true},
			{"a stored value that reports the one asked", "[{effect: boot-order, outcome: dropped, reports: asked}]", true},
			{"a value that reports the truth", "[{effect: power-on, outcome: dropped, reports: truth}]", true},
			{"every second attempt from the first", "[{effect: power-on, outcome: dropped, pattern: {every: 2, offset: 1}}]",
				true},
			{"a draw at one in four", "[{effect: power-on, outcome: dropped, pattern: {probability: 0.25}}]", true},
			{"a draw at certainty", "[{effect: power-on, outcome: dropped, pattern: {probability: 1}}]", true},
			{"a power-on that waits for a power cycle", "[{effect: power-on, outcome: deferred, until: dc-cycle}]", true},

			{"no effects", "[]", false},
			{"an effect no machine has", "[{effect: boot-menu, outcome: dropped}]", false},
			{"the old word for settings", "[{effect: stage, outcome: dropped}]", false},
			{"the old word for a firmware write", "[{effect: firmware-stage, outcome: dropped}]", false},
			{"the old word for a controller's reset", "[{effect: media, outcome: deferred, until: bmc-reset}]", false},
			{"an effect of no name", "[{outcome: dropped}]", false},
			{"an effect named twice",
				"[{effect: power-on, outcome: dropped}, {effect: power-on, outcome: deferred, until: dc-cycle}]",
				false},
			{"an outcome that is neither", "[{effect: power-on, outcome: lost}]", false},
			{"no outcome", "[{effect: power-on}]", false},
			{"a deferred effect that waits for nothing", "[{effect: boot-order, outcome: deferred}]", false},
			{"a deferred effect waiting for an event no machine has", "[{effect: boot-order, outcome: deferred, until: noon}]",
				false},
			{"a dropped effect that waits", "[{effect: boot-order, outcome: dropped, until: dc-cycle}]", false},
			{"a power-on that waits for a power-on", "[{effect: power-on, outcome: deferred, until: power-on}]", false},
			{"a report of neither", "[{effect: boot-order, outcome: dropped, reports: told}]", false},
			{"an asked power-on", "[{effect: power-on, outcome: dropped, reports: asked}]", false},
			{"an asked power-off", "[{effect: power-off, outcome: dropped, reports: asked}]", false},
			{"an asked power cycle", "[{effect: power-cycle, outcome: deferred, until: dc-cycle, reports: asked}]", false},
			{"a pattern of nothing", "[{effect: power-on, outcome: dropped, pattern: {}}]", false},
			{"a pattern of both", "[{effect: power-on, outcome: dropped, pattern: {every: 2, probability: 0.5}}]", false},
			{"an offset past the period", "[{effect: power-on, outcome: dropped, pattern: {every: 2, offset: 2}}]", false},
			{"an offset below zero", "[{effect: power-on, outcome: dropped, pattern: {every: 2, offset: -1}}]", false},
			{"an offset with a draw", "[{effect: power-on, outcome: dropped, pattern: {probability: 0.5, offset: 1}}]", false},
			{"a period below one", "[{effect: power-on, outcome: dropped, pattern: {every: -1}}]", false},
			{"a probability above one", "[{effect: power-on, outcome: dropped, pattern: {probability: 1.5}}]", false},
			{"a probability below zero", "[{effect: power-on, outcome: dropped, pattern: {probability: -0.5}}]", false},
			{"an unknown parameter", "[{effect: power-on, outcome: dropped, after: 1s}]", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				fsys := tree(map[string]string{bmcSet: bmcWith("{desync: {effects: " + c.effects + "}}")})
				p, err := platform.Load(fsys, b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil && (!errors.Is(err, platform.ErrMalformed) || strings.Contains(err.Error(), "boot-menu")) {
					t.Errorf("refused as %v, want malformed in fixed words", err)
				}
				if c.loads {
					if got := p.Sets["bmc"].Capabilities.Desync; got == nil || len(got.Effects) == 0 {
						t.Errorf("loaded with no rules: %+v", got)
					}
				}
			})
		}
		t.Run("the parameters are read as written", func(t *testing.T) {
			fsys := tree(map[string]string{bmcSet: bmcWith("{desync: {effects: [{effect: boot-order, outcome: deferred, " +
				"until: dc-cycle, reports: asked, pattern: {every: 3, offset: 2}}, {effect: media, outcome: dropped, " +
				"pattern: {probability: 0.25}}]}}")})
			p, err := platform.Load(fsys, b1)
			if err != nil {
				t.Fatal(err)
			}
			got := p.Sets["bmc"].Capabilities.Desync.Effects
			want := []platform.DesyncEffect{{Effect: "boot-order", Outcome: "deferred", Until: "dc-cycle", Reports: "asked",
				Pattern: &platform.DesyncPattern{Every: 3, Offset: 2}}, {Effect: "media", Outcome: "dropped",
				Pattern: &platform.DesyncPattern{Probability: 0.25}}}
			if len(got) != 2 || got[0].Pattern == nil || got[1].Pattern == nil || *got[0].Pattern != *want[0].Pattern ||
				*got[1].Pattern != *want[1].Pattern || got[0].Effect != want[0].Effect || got[0].Until != want[0].Until ||
				got[0].Reports != want[0].Reports || got[1].Outcome != want[1].Outcome {
				t.Errorf("rules %+v, want %+v", got, want)
			}
		})
	})
}

// A rule that waits for an event of the controller's computer is refused on a controller that powers none.
func TestDesyncNeedsAComputer(t *testing.T) {
	unpowered := with("hardware.yaml", "bmc: {sensors: [\"psu*.*\"], power: host,", "bmc: {sensors: [\"psu*.*\"],")
	for _, c := range []struct {
		until string
		loads bool
	}{{"host-reset", false}, {"dc-cycle", false}, {"power-on", false}, {"ac-cycle", true}, {"controller-reset", true}} {
		t.Run(c.until, func(t *testing.T) {
			set := bmcWith("{desync: {effects: [{effect: boot-order, outcome: deferred, until: " + c.until + "}]}}")
			_, err := platform.Load(tree(map[string]string{"hardware.yaml": unpowered, bmcSet: set}), b1)
			if c.loads != (err == nil) || err != nil && !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("Load = %v; want it to load: %v", err, c.loads)
			}
			if _, err := platform.Load(tree(map[string]string{bmcSet: set}), b1); err != nil {
				t.Errorf("Load of a controller that powers a computer = %v", err)
			}
		})
	}
}
