// SPDX-License-Identifier: BSD-3-Clause

// Package inventory is the file in which tyto serve says of each of its nodes where it answers and who may log in, for a tool
// under test and for a program that runs nodes. It imports nothing of what a node is made of.
package inventory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"syscall"

	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/libhootl/files/wholefile"
)

var (
	// ErrPlace is a path that names something else than a regular file of one link, or one that cannot be written.
	ErrPlace = errors.New("inventory: the path names no regular file that can be written")
	// ErrFile is a file that is no inventory, or is too long, or cannot be read.
	ErrFile = errors.New("inventory: the file is no inventory that can be read")
)

// Record is what the inventory says of a node: enough for a tool under test to enrol it.
type Record struct {
	Node     int      `json:"node"` // its number in the deployment
	Redfish  string   `json:"redfish"`
	IPMI     string   `json:"ipmi,omitempty"` // none where the platform serves no IPMI over LAN
	API      string   `json:"api"`            // the operator API's, as --admin-addr takes it
	APITLS   bool     `json:"apiTLS,omitempty"`
	User     string   `json:"user,omitempty"` // none when no account can log in
	Password string   `json:"password,omitempty"`
	Systems  []System `json:"systems"`
	MACs     []NIC    `json:"macs"`
	// Places is what the node shows at each place its platform declares, by name; none where it declares none.
	Places map[string]json.RawMessage `json:"places,omitempty"`
}

// System is a ComputerSystem that the node shows.
type System struct {
	Path   string `json:"path"`
	Serial string `json:"serial"`
	UUID   string `json:"uuid"`
}

// NIC is one Ethernet interface's MAC, by role: the BMC's own ("bmc") or a host's ("host").
type NIC struct {
	Role string `json:"role"`
	Path string `json:"path"`
	MAC  string `json:"mac"`
}

// Write writes the records to path, readable by its owner alone and never there in part. What is there and is no regular file of
// one link is refused, so that the logins go nowhere but to the file named.
func Write(path string, records []Record) error {
	b, err := json.MarshalIndent(records, "", "  ") //nolint:gosec // the records are for logging in: their file is 0600
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); !fi.Mode().IsRegular() || !ok || st.Nlink != 1 {
			return ErrPlace
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ErrPlace
	}
	if err := wholefile.Replace(path, func(f *os.File) error {
		_, err := f.Write(append(b, '\n'))
		return err
	}); err != nil {
		return ErrPlace
	}
	return nil
}

// Read is the records of the file at path, which may have limit bytes. It says nothing of what is in them.
func Read(path string, limit int64) ([]Record, error) {
	b, err := bounded.File(path, limit)
	if err != nil {
		return nil, ErrFile
	}
	var records []Record
	if json.Unmarshal(b, &records) != nil {
		return nil, ErrFile
	}
	return records, nil
}
