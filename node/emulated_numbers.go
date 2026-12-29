// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// portOf is the interface that a port of the recipe of controller id is: of those that the controller's first manager has in the
// capture, the one whose Id is the port's name. Of several it is the last that shows an address.
func portOf(t *recorded.Tree, id answerer.ID, port string) (at string) {
	members, _ := objectAt(t, "/redfish/v1/Managers")["Members"].([]any)
	i := slices.IndexFunc(members, func(m any) bool { return t.Owner(linkOf(m)) == id })
	if i < 0 {
		return ""
	}
	manager := objectAt(t, linkOf(members[i]))
	nics, _ := objectAt(t, linkOf(manager["EthernetInterfaces"]))["Members"].([]any)
	shown := false
	for _, m := range nics[:min(len(nics), maxLinks)] {
		path := linkOf(m)
		nic := objectAt(t, path)
		if nic == nil || idOf(nic, path) != port {
			continue
		}
		if _, ok := addressOf(nic); ok || !shown {
			at, shown = path, ok
		}
	}
	return at
}

// portAddresses are the addresses that the ports of the recipe of controller id have now: those of the interfaces that they are,
// as the machine holds them, with the MACAddress or else the PermanentMACAddress; or, for a port that has none, a locally
// administered one made of the node's number and the port's place, so that no two nodes share one, and of the serial number of a
// controller that is not the first.
func (n *Node) portAddresses(id answerer.ID, ports []platform.RecipePort) map[string][6]byte {
	kind := byte(0xb0)
	if id != answerer.BMC {
		kind = 0xb1
	}
	other := uint32(0)
	if e := n.emulatedOf(id); e != nil {
		other = e.other.Load()
	}
	out, t := make(map[string][6]byte, len(ports)), n.treeNow()
	for i, p := range ports {
		out[p.Port] = localMAC(kind, other, n.index, i)
		if at := portOf(t, id, p.Port); at != "" {
			nic := objectAt(t, at)
			n.layHeld(at, nic)
			if mac, ok := addressOf(nic); ok {
				out[p.Port] = mac
			}
		}
	}
	return out
}

// firmwares says whether the number that the resource at path, in its kept form, shows by the name is one that the controller id,
// which is emulated by the recipe r, brings with it and that its firmware alone has. A number of a part, of the mainboard or of
// anything else in the machine is none.
func firmwares(mo *model, id answerer.ID, r *platform.Recipe, path, name string) bool {
	x, has := mo.made.Numbered(path)[name]
	return has && mo.made.Owns(id, x.Key) && !givesNumber(mo, id, r, x)
}

// givesNumber says whether the board of the emulated controller id, whose recipe is r, has a place from which the firmware reads
// the number: a network port, whose address the boot environment may have too, or a FRU inventory device in an EEPROM.
func givesNumber(mo *model, id answerer.ID, r *platform.Recipe, number blueprint.Number) bool {
	made, t := mo.made, mo.made.Capture()
	for _, p := range r.Network {
		if mac, has := made.Numbered(t.Kept(portOf(t, id, p.Port)))["mac"]; has && mac.Whose() == number.Whose() {
			return true
		}
	}
	return slices.ContainsFunc(r.I2C, func(x platform.RecipeI2C) bool {
		return x.Kind == platform.PartEEPROM && x.FRU != nil && made.InFRU(*x.FRU, number)
	})
}

// waiting are the names of the numbers that the emulated controllers get at their next start, by the controller and the path of
// the resource, nil for none.
func (n *Node) waiting(mo *model) map[string]map[string][]string {
	var out map[string]map[string][]string
	for _, id := range []answerer.ID{answerer.BMC, hmcID} {
		e := n.emulatedOf(id)
		if e == nil {
			continue
		}
		for _, port := range e.Waiting() {
			at := portOf(mo.made.Capture(), id, port)
			if at == "" {
				continue // an address made up, which no resource shows
			}
			if out == nil {
				out = map[string]map[string][]string{}
			}
			if out[string(id)] == nil {
				out[string(id)] = map[string][]string{}
			}
			out[string(id)][at] = []string{"mac"}
		}
	}
	return out
}

// ownStated is the refusal of the first number stated of a resource that the firmware of an emulated controller has of its own.
func (n *Node) ownStated(recipes map[answerer.ID]*platform.Recipe) error {
	t := n.treeNow()
	for _, at := range n.cfg.resources {
		path := t.Kept(at.Resource)
		if id := t.Owner(path); recipes[id] != nil && firmwares(n.model, id, recipes[id], path, at.Name) {
			return &StatedError{n.index, at.Resource, at.Name, ErrOwn}
		}
	}
	return nil
}

// resourcesOf are the numbers that given states of resources, in their order.
func resourcesOf(given map[string]map[string]string) (out []operator.NumberAt) {
	for of, numbers := range given {
		for name := range numbers {
			if strings.HasPrefix(of, "/") {
				out = append(out, operator.NumberAt{Resource: of, Name: name})
			}
		}
	}
	slices.SortFunc(out, func(a, b operator.NumberAt) int {
		return strings.Compare(a.Resource+" "+a.Name, b.Resource+" "+b.Name)
	})
	return out
}
