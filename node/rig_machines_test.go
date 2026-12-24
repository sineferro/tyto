// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"path/filepath"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// The files of the test roost that tests change.
const (
	levelsFile = "machines/levels.yaml"
)

// The resources that its machines serve.
const (
	accountsPath = nodetest.AccountsPath
)

// What an operator's act names of them.
const (
	theComputer = "host"
	hostBody    = `{"computer":"host"}`
	bmcBody     = `{"controller":"bmc"}`
	feedA       = `{"feed":"feed-a"}`
)

// hostRunnable is the levels machine's settings, its host run by the fake program.
func hostRunnable(t *testing.T) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	cfg := levelsRig(t)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: p.Path, Code: p.Code, Vars: p.Vars, NoSandbox: qemutest.NoSandbox},
		Directory: filepath.Join(p.Root, "vms")}
	return cfg, p
}

// levelsAccounts is the levels machine with an account service, and IPMI served at the levels, L1 of bundle b1 and L2 of b2.
func levelsAccounts(t *testing.T, levels ...string) rig {
	t.Helper()
	return levelRig(t, "levels", levelsServing(levels...)...)
}

// levelsRig is the levels machine modelled on b1, its roost's bundles one act away.
func levelsRig(t *testing.T) rig { return levelRig(t, "levels") }

// pointedRelay is the relay machine with its relayed controller's memory module writable at CapacityMiB, a stored
// setting named by pointer, and the module's path.
func pointedRelay(t *testing.T) (*machines.M, string) {
	t.Helper()
	const dimm = "/redfish/v1/Systems/Board_0/Memory/Dimm_0"
	return craftedRelay(t,
		machines.Replace("platforms/relay/controllers/satellite/L1.yaml", "{resources: ["+dimm+"]}",
			"{pointers: [{pointer: /CapacityMiB, kind: number}]}"),
		machines.Replace("machines/relay.yaml", "    path: "+dimm+"\n    style: relay\n    allow: GET\n",
			"    path: "+dimm+"\n    style: relay\n    allow: GET, PATCH\n")), dimm
}

// replaceable is a node whose BMC is lost with its image, and has a serial, so that it may be replaced.
func replaceable(t *testing.T, more ...machines.Change) *replay {
	t.Helper()
	const set, hardware = "platforms/update/controllers/bmc/L1.yaml", "platforms/update/hardware.yaml"
	power := "  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n"
	cfg := levelRig(t, "update", append(more,
		machines.Replace("machines/update.yaml", "      Name: System\n", "      Name: System\n      SerialNumber: SN-0001\n"),
		machines.Replace(set, power, power+"  - {at: \"/redfish/v1/Systems/1#/SerialNumber\", source: \"q:bmc.serial\"}\n"),
		machines.Replace(set, "stated:", "ipmi: {}\nstated:"),
		machines.Replace(hardware, "  bmc.image: {realisedBy: controller-reset}",
			"  bmc.image: {realisedBy: controller-reset, interrupted: dark}"))...)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	return modelServed(t, cfg)
}

// surfaceAccounts serves the surface machine to more accounts than the replay's.
func surfaceAccounts(t *testing.T, more ...controller.Account) *replay {
	t.Helper()
	cfg := levelRig(t, "surface")
	cfg.Accounts = append(cfg.Accounts, more...)
	return modelServed(t, cfg)
}

// countedThermal is where the counted machine lists its card temperature.

// craftedRelay is the relay machine of a test roost made with changes.
func craftedRelay(t *testing.T, changes ...machines.Change) *machines.M {
	t.Helper()
	return machines.CraftedNamed(t, "relay", changes...)
}
