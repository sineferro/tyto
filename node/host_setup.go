// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"encoding/json"
	"net"
	"path/filepath"
	"strconv"

	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/blueprint"
)

// hostSetup is the kind of the divergence of a host that is set up by cloud-init's data, which no such machine gives: What says
// how that went, in one of cloudinit's words.
const hostSetup = "host-setup"

// setup is the directory of the seeds of the guests' setup, "" where the settings have none.
func (h *HostVM) setup() string {
	if h == nil {
		return ""
	}
	if h.Network != nil && h.Network.Setup != "" {
		return h.Network.Setup
	}
	for _, n := range h.Cards {
		if n.Setup != "" {
			return n.Setup
		}
	}
	return ""
}

// openSetup reads the node's seed: that in dir/node-i, and in dir/default what is not there. Its instance id stays for as long as
// the node has its number and identity, so that cloud-init sets up a disk once.
func (n *Node) openSetup(dir string, cards []vm.Card) (*cloudinit.Service, error) {
	name := "node-" + strconv.Itoa(n.index)
	m := cloudinit.Machine{ID: cmp.Or(n.hostIdentity().UUID, name), Name: name, Place: map[string]json.RawMessage{}}
	for _, at := range n.places.Shown(n.tree) {
		m.Place[at.Name] = at.Value
	}
	for _, c := range cards {
		m.MACs = append(m.MACs, net.HardwareAddr(c.MAC[:]).String())
	}
	return cloudinit.New(m, filepath.Join(dir, name), filepath.Join(dir, "default"))
}

// tagged is t as a node of cfg serves it: where its host has a setup, the first chassis that the system of bp links shows the
// asset tag by which cloud-init knows such a machine, as the guest's firmware does. One that shows no tag is left so.
func tagged(cfg Config, bp *blueprint.Blueprint, t *recorded.Tree) *recorded.Tree {
	if cfg.Host.setup() == "" {
		return t
	}
	chassis := firstLink(objectAt(t, bp.System())["Links"], "Chassis")
	if chassis == "" {
		return t
	}
	return placement.Written(t, placement.Value{Path: chassis, Pointer: "/AssetTag",
		JSON: []byte(strconv.Quote(cloudinit.AssetTag))})
}
