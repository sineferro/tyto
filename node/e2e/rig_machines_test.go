// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// The files of the test roost that these tests change, and the resources that its machines serve.
const (
	countedFile   = nodetest.CountedFile
	countedFamily = "families/counted.yaml"
	countedSet    = nodetest.CountedL1
	plainFamily   = "families/plain.yaml"
	surfaceFile   = nodetest.SurfaceFile
	surfaceSet    = nodetest.SurfaceL1
	updateSet     = "platforms/update/controllers/bmc/L1.yaml"
	capturedDate  = nodetest.CapturedDate
	offsetForm    = nodetest.OffsetForm

	accountsPath   = nodetest.AccountsPath
	countedCard    = nodetest.CountedCard
	countedChassis = "/redfish/v1/Chassis/1"
	countedThermal = nodetest.CountedThermal
	countersAt     = nodetest.CountersAt
	eventLog       = nodetest.EventLog
	eventsAt       = nodetest.EventsAt
	protocolsPath  = nodetest.ProtocolsPath
	systemReset    = nodetest.SystemReset
	theManager     = nodetest.TheManager
	theOnlyLAN     = nodetest.TheOnlyLAN
	theSystem      = nodetest.TheSystem
)

var (
	countedApart   = nodetest.CountedApart
	ipmiSwitchable = nodetest.IPMISwitchable
	ipmiWithLife   = nodetest.IPMIWithLife
	levelsServing  = nodetest.LevelsServing
	serialOf       = nodetest.SerialOf
	ticking        = nodetest.Ticking
)

// identifiable is the surface machine with a place for the identify state and one for the restore policy, which Redfish
// can write where stored says so.
func identifiable(stored bool, more ...machines.Change) []machines.Change {
	out := append(slices.Clone(more), machines.Replace(surfaceFile, "      PowerState: \"On\"\n",
		"      PowerState: \"On\"\n      LocationIndicatorActive: false\n      PowerRestorePolicy: LastState\n"),
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {restorePolicyAt: \""+theSystem+"#/PowerRestorePolicy\", "+
			"identify: {at: \""+theSystem+"#/LocationIndicatorActive\", lit: true, off: false}}"),
		machines.Replace(surfaceFile, "/Systems/1\n    style: bmc\n    allow: GET\n",
			"/Systems/1\n    style: bmc\n    allow: GET, PATCH\n"))
	if stored {
		out = append(out, machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: {pointers: ["+
			"{pointer: /LocationIndicatorActive, kind: boolean}, {pointer: /PowerRestorePolicy, kind: string}]}\n"+
			"  surface-life:"))
	}
	return out
}

// levelsAccounts is the levels machine with an account service, and IPMI served at the levels, L1 of bundle b1 and L2 of b2.
func levelsAccounts(t *testing.T, levels ...string) rig {
	t.Helper()
	return levelRig(t, "levels", levelsServing(levels...)...)
}

// splitUsers has a family of the test roost keep IPMI's users in a table of their own.
func splitUsers(family string) machines.Change {
	return machines.Replace("families/"+family+".yaml", "\ndefaults:\n",
		"\ndefaults:\n  ipmi: {users: {value: split, from: manual}}\n")
}

// surfaceAccounts serves the surface machine to more accounts than the replay's.
func surfaceAccounts(t *testing.T, more ...controller.Account) *replay {
	t.Helper()
	cfg := levelRig(t, "surface")
	cfg.Accounts = append(cfg.Accounts, more...)
	return modelServed(t, cfg)
}

// updating is the machine whose controller has an image of its own, with what its family says of IPMI.
func updating(t *testing.T, ipmi string, more ...machines.Change) *replay {
	t.Helper()
	more = append([]machines.Change{machines.Replace(updateSet, "stated:\n",
		"ipmi: {}\nstated:\n  - {at: \""+bmcImage+"#/Version\", source: bmc.image.active}\n")}, more...)
	if ipmi != "" {
		more = append(more, machines.Replace(plainFamily, "defaults:\n", "defaults:\n  ipmi: "+ipmi+"\n"))
	}
	return modelServed(t, levelRig(t, "update", more...))
}
