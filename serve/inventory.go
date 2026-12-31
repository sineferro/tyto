// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/inventory"
	"github.com/sineferro/tyto/node"
)

// recordOf is the record of node n, by its number in the deployment, whose operator API speaks TLS or not.
func recordOf(n *node.Node, index int, a controller.Account, tls bool) inventory.Record {
	r := inventory.Record{Node: index, Redfish: n.RedfishAddr().String(), API: adminAddr(n), APITLS: tls, User: a.UserName,
		Password: a.Password, Systems: []inventory.System{}, MACs: []inventory.NIC{}}
	if a := n.IPMIAddr(); a != nil {
		r.IPMI = a.String()
	}
	for _, res := range n.Resources() {
		if res.Defect != "" {
			continue
		}
		f, err := jsondoc.Fields(res.Body, "/@odata.type", "/SerialNumber", "/UUID", "/MACAddress")
		if err != nil {
			continue
		}
		typ := f["/@odata.type"].Text
		switch {
		case strings.HasPrefix(typ, "#ComputerSystem."):
			r.Systems = append(r.Systems, inventory.System{Path: res.Path, Serial: f["/SerialNumber"].Text,
				UUID: f["/UUID"].Text})
		case strings.HasPrefix(typ, "#EthernetInterface.") && f["/MACAddress"].Text != "":
			role := "host"
			if strings.HasPrefix(res.Path, "/redfish/v1/Managers/") {
				role = "bmc"
			} else if !strings.HasPrefix(res.Path, "/redfish/v1/Systems/") {
				continue
			}
			r.MACs = append(r.MACs, inventory.NIC{Role: role, Path: res.Path, MAC: f["/MACAddress"].Text})
		}
	}
	for _, p := range n.Placement() {
		if r.Places == nil {
			r.Places = map[string]json.RawMessage{}
		}
		r.Places[p.Name] = p.Value
	}
	return r
}

// firstAdministrator is the first account an Administrator holds, else the first account, else none.
func firstAdministrator(as []controller.Account) controller.Account {
	for _, a := range as {
		if a.RoleID == "Administrator" {
			return a
		}
	}
	if len(as) == 0 {
		return controller.Account{}
	}
	return as[0]
}

// writeInventory writes each node's record to path, in node order from the number first.
func writeInventory(path string, nodes []*node.Node, first int, a controller.Account, tls bool) error {
	records := make([]inventory.Record, len(nodes))
	for i, n := range nodes {
		records[i] = recordOf(n, first+i, a, tls)
	}
	err := inventory.Write(path, records)
	if errors.Is(err, inventory.ErrPlace) {
		return exit.Usagef("--inventory names no regular file it can write")
	}
	return err
}
