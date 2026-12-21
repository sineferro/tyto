// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Drive is a drive of a machine's storage as the machine's file states it.
type Drive struct {
	Serial   string // what the drive shows; empty for none
	Absent   bool   // the drive's slot is empty
	Unserved bool   // the storage lists the drive, and the machine has no resource for it
	At       string // another group's drive that the storage lists, which is no resource of its own; empty for none
}

// Storage is the changes that give the machine's file a Storage resource for each group of drives under the system at path
// system, in order, listed by the system's collection, and a Drive resource for each drive, listed by its group's resource
// in order. The system must be the machine's only ComputerSystem, built at v1_29_0.
func Storage(file, system string, groups ...[]Drive) []Change {
	var res strings.Builder
	var members []string
	for g, drives := range groups {
		at := fmt.Sprintf("%s/Storage/%d", system, g+1)
		members = append(members, at)
		var links []string
		for i, d := range drives {
			path := cmp.Or(d.At, fmt.Sprintf("%s/Drives/%d", at, i+1))
			links = append(links, `{"@odata.id": `+path+`}`)
			if d.Unserved || d.At != "" {
				continue
			}
			state := "Enabled"
			if d.Absent {
				state = "Absent"
			}
			serial := ""
			if d.Serial != "" {
				serial = "SerialNumber: " + strconv.Quote(d.Serial) + ", "
			}
			fmt.Fprintf(&res, "  - path: %s\n    style: bmc\n    allow: GET\n    build: Drive\n    version: v1_20_0\n"+
				"    body: {Name: Drive %d, %sStatus: {State: %s}}\n", path, i+1, serial, state)
		}
		fmt.Fprintf(&res, "  - path: %s\n    style: bmc\n    allow: GET\n    build: Storage\n    version: v1_18_0\n"+
			"    body:\n      Name: Storage %d\n      Drives: [%s]\n", at, g+1, strings.Join(links, ", "))
	}
	fmt.Fprintf(&res, "  - path: %s/Storage\n    style: bmc\n    allow: GET\n"+
		"    collection: {type: StorageCollection, name: Storage, members: [%s]}\n", system, strings.Join(members, ", "))
	return []Change{
		Replace(file, "    build: ComputerSystem\n    version: v1_29_0\n    body:\n",
			"    build: ComputerSystem\n    version: v1_29_0\n    body:\n      Storage: {\"@odata.id\": "+system+"/Storage}\n"),
		appended(file, res.String()),
	}
}

// appended is the change that adds text to the end of the file.
func appended(file, text string) Change {
	return func(dir string) error {
		return within(dir, func(root *os.Root) error {
			f, err := root.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			if _, err := f.WriteString(text); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		})
	}
}
