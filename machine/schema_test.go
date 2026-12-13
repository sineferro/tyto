// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"flag"
	"testing"

	"github.com/sineferro/tyto/internal/dev/tagdump"
	"github.com/sineferro/tyto/machine"
)

var update = flag.Bool("update", false, "rewrite testdata/roost-schema.txt")

const schemaGolden = "testdata/roost-schema.txt"

// TestRoostSchema holds the words the machine owns to a golden, so a change of one shows as a diff.
func TestRoostSchema(t *testing.T) {
	out, err := tagdump.Dump(tagdump.Layout{Words: map[string][]string{
		"key regions":                              machine.Regions,
		"key mailbox items":                        machine.Items,
		"key faults":                               machine.Faults,
		"key firmware slots":                       machine.Slots,
		"key classes that follow a computer":       machine.Classes,
		"node power states":                        machine.UnitStates,
		"computer and component power states":      machine.PowerStates,
		"boot request enablements":                 machine.Enablements,
		"boot progress before the first POST step": {machine.BootNone},
		"hardware parent events and guard events":  machine.Events,
		"hardware parent actions":                  append([]string{machine.Propagate}, machine.Events...),
		"hardware constraint requests":             machine.Requests,
		"hardware firmwareRules realisedBy":        machine.ResetClasses,
		"hardware statechart regions":              machine.ChartRegions,
		"snapshot members":                         machine.SnapshotMembers,
		"snapshot format":                          {machine.SnapshotFormat},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tagdump.Golden(schemaGolden, out, *update); err != nil {
		t.Error(err)
	}
}
