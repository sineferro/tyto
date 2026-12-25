// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"flag"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/tagdump"
	"github.com/sineferro/tyto/machine"
)

var update = flag.Bool("update", false, "rewrite testdata/roost-schema.txt")

const schemaGolden = "testdata/roost-schema.txt"

// TestRoostSchema holds the words the machine owns to a golden, so a change of one shows as a diff.
func TestRoostSchema(t *testing.T) {
	out, err := tagdump.Dump(tagdump.Layout{Words: map[string][]string{
		"key regions":                              statekey.RegionWords,
		"key mailbox items":                        statekey.ItemWords,
		"key faults":                               statekey.FaultWords,
		"key firmware slots":                       statekey.Slots,
		"key classes that follow a computer":       statekey.ClassWords,
		"node power states":                        statekey.UnitStates,
		"computer and component power states":      statekey.PowerStates,
		"boot request enablements":                 statekey.Enablements,
		"boot progress before the first POST step": {statekey.BootNone},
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
