// SPDX-License-Identifier: BSD-3-Clause

package guestfile

import (
	"fmt"
	"slices"

	"github.com/sineferro/roost/pci"
	"github.com/sineferro/roost/platform/statekey"
)

// device is a file of cuckoo's kind ListedDevice, as far as a roost can say it.
type device struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Name       string `yaml:"name"`
	PCI        struct {
		ID        string `yaml:"id"`
		Class     string `yaml:"class"`
		Subsystem string `yaml:"subsystem,omitempty"`
		Revision  string `yaml:"revision,omitempty"`
		MaxLink   *lanes `yaml:"maxLink,omitempty"`
		Link      *lanes `yaml:"link,omitempty"`
	} `yaml:"pci"`
	Unit *unit `yaml:"unit,omitempty"`
}

type lanes struct {
	Width int       `yaml:"width,omitempty"`
	Speed pci.Speed `yaml:"speed,omitempty"`
}

type unit struct {
	SerialNumber string `yaml:"serialNumber"`
}

// The links that the format has, the lowest first.
var (
	widths = []int{1, 2, 4, 8, 16}
	speeds = []pci.Speed{"2.5GT/s", "5GT/s", "8GT/s", "16GT/s", "32GT/s", "64GT/s"}
)

// lanesOf is l in the file: nil where the layout does not say it, or where the link was down when it was listed, which tells
// nothing of the link when nothing is broken.
func lanesOf(l *pci.Link) (*lanes, error) {
	if l == nil || l.Width == 0 {
		return nil, nil
	}
	if !slices.Contains(widths, l.Width) || l.Speed != "" && !slices.Contains(speeds, l.Speed) {
		return nil, fmt.Errorf("%w: the format has no link of %d lanes at %q", ErrRoost, l.Width, string(l.Speed))
	}
	return &lanes{l.Width, l.Speed}, nil
}

// Device is cuckoo's file of the part, with what given has besides. Such a device has one function: the part's lowest that is
// no bridge. The part's serial number is in the file where serial asks for it.
func Device(m *Machine, part string, serial bool, given []byte) ([]byte, error) {
	if _, ok := m.Hardware.Components[part]; !ok {
		return nil, ErrPart
	}
	fs := m.functions(part)
	if len(fs) == 0 {
		return nil, fmt.Errorf("%w: no PCI layout of the computer at this bundle has a function of the part, other than a bridge",
			ErrRoost)
	}
	f := fs[0]
	d := device{APIVersion: "cuckoo/v0", Kind: "ListedDevice", Name: part}
	d.PCI.ID, d.PCI.Class = f.ID.String(), f.Class.String()
	if f.Subsystem != nil {
		d.PCI.Subsystem = f.Subsystem.String()
	}
	if f.Revision != nil {
		d.PCI.Revision = f.Revision.String()
	}
	var err error
	if d.PCI.MaxLink, err = lanesOf(f.MaxLink); err != nil {
		return nil, err
	}
	if d.PCI.Link, err = lanesOf(f.Link); err != nil {
		return nil, err
	}
	if serial {
		text := m.Text(statekey.Serial(part))
		if text == "" {
			return nil, fmt.Errorf("%w: the machine has no serial number of the part", ErrRoost)
		}
		d.Unit = &unit{text}
	}
	root, err := with(d, given)
	if err != nil {
		return nil, err
	}
	for _, of := range []string{"width", "speed"} {
		if err := needs(root, "the layout does not say it of "+f.Address.String(), "pci", "maxLink", of); err != nil {
			return nil, err
		}
	}
	notes := []string{m.from("device")}
	if n := len(fs) - 1; n > 0 {
		notes = append(notes, fmt.Sprintf("This is the function %s. Such a device has one, so others of the part are left "+
			"out: %d.", f.Address, n))
	}
	return text(root, notes...)
}
