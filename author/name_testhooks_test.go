// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"testing"

	"github.com/sineferro/tyto/testing/hooks"
)

// The search for a free name ends by the bound on signals in force, as the scaffold's count of them does.
func TestSignalNameBound(t *testing.T) {
	hooks.OnScaffoldSignals(3)
	t.Cleanup(func() { hooks.OnScaffoldSignals(0) })
	tried := 0
	_, ok := signalName("/redfish/v1/Chassis/1#/A", func(string) bool { tried++; return true })
	if ok || tried != 4 {
		t.Errorf("with every name taken %d were tried (found %v), want the 3 allowed and the one past them", tried, ok)
	}
}
