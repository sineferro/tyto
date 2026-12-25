// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// The signals a computer's power gates are listed, and signals that cannot be compiled are an error, never an empty
// list.
func TestHostOffSignals(t *testing.T) {
	power := statekey.Region("host", statekey.PowerRegion)
	good := map[string]platform.Signal{"cpu1.temp0": {From: "on(" + power.String() + ", 40, 0)"}, "fan1": {From: "1"}}
	if got, err := hostOff(good, "host"); err != nil || !slices.Equal(got, []string{"cpu1.temp0"}) {
		t.Errorf("hostOff = %v, %v; want the gated signal", got, err)
	}
	if got, err := hostOff(good, ""); err != nil || got != nil {
		t.Errorf("hostOff with no computer = %v, %v; want none", got, err)
	}
	bad := map[string]platform.Signal{"cpu1.temp0": {From: "(((("}}
	if got, err := hostOff(bad, "host"); err == nil || got != nil {
		t.Errorf("hostOff of signals that do not compile = %v, %v; want an error", got, err)
	}
}
