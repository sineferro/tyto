// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
)

// record is what a node's inventory says of it: enough for a tool under test to enrol it.
type record struct {
	Node     int      `json:"node"`
	Redfish  string   `json:"redfish"`
	IPMI     string   `json:"ipmi,omitempty"` // none where the platform serves no IPMI over LAN
	API      string   `json:"api"`            // the operator API's, as --admin-addr takes it
	APITLS   bool     `json:"apiTLS,omitempty"`
	User     string   `json:"user,omitempty"` // none when no account can log in
	Password string   `json:"password,omitempty"`
	Systems  []system `json:"systems"`
	MACs     []nic    `json:"macs"`
	// Places is what the node shows at each place its platform declares, by name; none where it declares none.
	Places map[string]json.RawMessage `json:"places,omitempty"`
}

type system struct {
	Path   string `json:"path"`
	Serial string `json:"serial"`
	UUID   string `json:"uuid"`
}

// nic is one Ethernet interface's MAC, by role: the BMC's own ("bmc") or a host's ("host").
type nic struct {
	Role string `json:"role"`
	Path string `json:"path"`
	MAC  string `json:"mac"`
}

// inventory is the record of node n, by its number in the deployment, whose operator API speaks TLS or not.
func inventory(n *node.Node, index int, a controller.Account, tls bool) record {
	r := record{Node: index, Redfish: n.RedfishAddr().String(), API: adminAddr(n), APITLS: tls, User: a.UserName,
		Password: a.Password, Systems: []system{}, MACs: []nic{}}
	if a := n.IPMIAddr(); a != nil {
		r.IPMI = a.String()
	}
	for _, res := range n.Resources() {
		if res.Defect != "" {
			continue
		}
		f, err := rfbody.Fields(res.Body, "/@odata.type", "/SerialNumber", "/UUID", "/MACAddress")
		if err != nil {
			continue
		}
		typ := f["/@odata.type"].Text
		switch {
		case strings.HasPrefix(typ, "#ComputerSystem."):
			r.Systems = append(r.Systems, system{Path: res.Path, Serial: f["/SerialNumber"].Text, UUID: f["/UUID"].Text})
		case strings.HasPrefix(typ, "#EthernetInterface.") && f["/MACAddress"].Text != "":
			role := "host"
			if strings.HasPrefix(res.Path, "/redfish/v1/Managers/") {
				role = "bmc"
			} else if !strings.HasPrefix(res.Path, "/redfish/v1/Systems/") {
				continue
			}
			r.MACs = append(r.MACs, nic{Role: role, Path: res.Path, MAC: f["/MACAddress"].Text})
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

// writeInventory writes each node's record, in node order from the number first, to path, readable by its owner alone:
// written whole to a file beside it, then renamed over it. A path that is there and is not a regular file of one link is
// refused, so the records go nowhere but the file named.
func writeInventory(path string, nodes []*node.Node, first int, a controller.Account, tls bool) error {
	refused := exit.Usagef("--inventory names no regular file it can write")
	records := make([]record, len(nodes))
	for i, n := range nodes {
		records[i] = inventory(n, first+i, a, tls)
	}
	b, err := json.MarshalIndent(records, "", "  ") //nolint:gosec // the record is for logging in: its file is 0600
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); !fi.Mode().IsRegular() || !ok || st.Nlink != 1 {
			return refused
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return refused
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return refused
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return refused
	}
	return nil
}
