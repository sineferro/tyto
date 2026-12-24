// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"maps"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
)

// TestChipsAreThePlatformsOwn holds the chips that are played to those a recipe may name: a name only one of the two
// knows is either refused by the check or passes it and fails the start.
func TestChipsAreThePlatformsOwn(t *testing.T) {
	for kind, played := range map[string][]string{
		platform.PartPMBus: slices.Sorted(maps.Keys(powerChips)), platform.PartCPLDConfig: slices.Sorted(maps.Keys(cpldChips)),
	} {
		if named := platform.EmulatedChips(kind); !slices.Equal(played, named) {
			t.Errorf("%s: plays %q, and a recipe may name %q", kind, played, named)
		}
	}
}
