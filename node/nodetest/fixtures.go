// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"go.yaml.in/yaml/v3"
)

// The machine with two relayed controllers: near waits on the host's boot complete and far answers always. A resource of
// each, one memory module deep, is a path no other controller answers.
const (
	NearPath = "/redfish/v1/Systems/Near_0/Memory/Dimm_0"
	FarPath  = "/redfish/v1/Systems/Far_0/Memory/Dimm_2"
	NearID   = "near"
	FarID    = "far"
)

// The identity values the planted unit holds apart from those its machine file declares.
const (
	PlantedSystemSerial = "RELAY-SYS-0001"
	PlantedUUID         = "00000000-0000-4000-8000-0000000000a1"
)

// The levels machine's BMC rules, as its sets at L1 and at L2 state them, and the reset rule an edit adds to.
const (
	LevelsL1    = "platforms/levels/controllers/bmc/L1.yaml"
	LevelsL2    = "platforms/levels/controllers/bmc/L2.yaml"
	LevelsReset = "  reset: {acts: {\"On\": on, ForceOff: off, ForceRestart: restart}}\n"
)

// PlainLife is a surface life that restarts and holds no trigger.
const PlainLife = "{restart: 45s}"

// SurfaceWait bounds a connection to a surface, so that one that never answers fails the test rather than hangs it.
const SurfaceWait = 10 * time.Second

// HeldState is what a controller holds out of step, as a snapshot keeps it: an entry armed with a window, a boot order
// deferred and believed, and a staged setting counted.
const HeldState = `{"now":"2026-03-04T05:06:07Z","attempts":{"boot-order":1,"settings":1},"dropped":0,"overflow":0,` +
	`"armed":[{"id":1,"effect":"boot-order","count":1,"after":0,"for":0,"added":"2026-03-04T05:06:07Z","applied":1}],` +
	`"deferred":[{"id":2,"effect":"boot-order","until":"dc-cycle","at":"2026-03-04T05:06:07Z",` +
	`"act":{"boot-order":{"computer":"host","entries":["b","a"]}},"targets":["host.boot-order"]}],` +
	`"overlay":[{"key":"host.boot-order","text":"[\"b\",\"a\"]","validity":"valid","gone":false,"entry":2,` +
	`"cause":{"id":1,"effect":"boot-order","outcome":"deferred","by":"act","at":"2026-03-04T05:06:07Z"}}],` +
	`"refused":[{"id":3,"effect":"media","outcome":"invalid","at":"2026-03-04T05:06:07Z"}]}`

// OnlyKey is the one key of a platform's table, which a case that names no computer or feed relies on.
func OnlyKey[V any](t *testing.T, what string, table map[string]V) string {
	t.Helper()
	if len(table) != 1 {
		t.Fatalf("the platform has %d %s, want one", len(table), what)
	}
	return slices.Sorted(maps.Keys(table))[0]
}

// HardwareEdited has edit change the hardware of tree, read as a generic table.
func HardwareEdited(t *testing.T, tree string, edit func(hw map[string]any)) {
	t.Helper()
	at := filepath.Join(tree, "hardware.yaml")
	was, err := os.ReadFile(at)
	testkit.Must(t, err)
	var hw map[string]any
	testkit.Must(t, yaml.Unmarshal(was, &hw))
	edit(hw)
	now, err := yaml.Marshal(hw)
	testkit.Must(t, err)
	testkit.Must(t, os.WriteFile(at, now, 0o600))
}

// AccountsPath is where WithAccounts puts the accounts.
const AccountsPath = "/redfish/v1/AccountService/Accounts"

// WithAccounts gives the machine an account service, whose lockout is of three failures.
func WithAccounts(name string) []machines.Change {
	machine := "machines/" + name + ".yaml"
	const root, resources = "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n", "\nresources:\n"
	return []machines.Change{
		machines.Replace(machine, root, root+"      AccountService: {\"@odata.id\": /redfish/v1/AccountService}\n"),
		machines.Replace(machine, resources, resources+"  - path: /redfish/v1/AccountService\n    style: bmc\n    allow: GET\n"+
			"    build: AccountService\n    version: v1_17_0\n    body: {Name: Account Service, "+
			"AccountLockoutThreshold: 3, AccountLockoutDuration: 30, AccountLockoutCounterResetAfter: 30, "+
			"Accounts: {\"@odata.id\": "+AccountsPath+"}}\n  - path: "+AccountsPath+"\n    style: bmc\n"+
			"    allow: GET, POST\n    collection: {type: ManagerAccountCollection, name: Accounts, members: []}\n"),
	}
}
