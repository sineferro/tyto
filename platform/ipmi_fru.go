// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/records"
)

// IPMIFRU is a FRU inventory device, by its areas or as bytes.
type IPMIFRU struct {
	ID *uint8 `yaml:"id"`
	// Part is the component that the device is on and is gone with; left out, it is always there.
	Part         string             `yaml:"part,omitempty"`
	Chassis      *IPMIChassisArea   `yaml:"chassis,omitempty"`
	Board        *IPMIBoardArea     `yaml:"board,omitempty"`
	Product      *IPMIProductArea   `yaml:"product,omitempty"`
	MultiRecords []IPMIInventoryRow `yaml:"multiRecords,omitempty"`
	// Raw is the whole contents, in hexadecimal.
	Raw *string `yaml:"raw,omitempty"`
}

// IPMIChassisArea is a chassis info area.
type IPMIChassisArea struct {
	Type         uint8      `yaml:"type,omitempty"`
	PartNumber   *IPMIText  `yaml:"partNumber,omitempty"`
	SerialNumber *IPMIText  `yaml:"serialNumber,omitempty"`
	Custom       []IPMIText `yaml:"custom,omitempty"`
}

// IPMIBoardArea is a board info area.
type IPMIBoardArea struct {
	Language uint8 `yaml:"language,omitempty"`
	// Manufactured is cut to its minute.
	Manufactured *time.Time `yaml:"manufactured,omitempty"`
	Manufacturer *IPMIText  `yaml:"manufacturer,omitempty"`
	ProductName  *IPMIText  `yaml:"productName,omitempty"`
	SerialNumber *IPMIText  `yaml:"serialNumber,omitempty"`
	PartNumber   *IPMIText  `yaml:"partNumber,omitempty"`
	FileID       *IPMIText  `yaml:"fileID,omitempty"`
	Custom       []IPMIText `yaml:"custom,omitempty"`
}

// IPMIProductArea is a product info area.
type IPMIProductArea struct {
	Language     uint8      `yaml:"language,omitempty"`
	Manufacturer *IPMIText  `yaml:"manufacturer,omitempty"`
	Name         *IPMIText  `yaml:"name,omitempty"`
	PartNumber   *IPMIText  `yaml:"partNumber,omitempty"`
	Version      *IPMIText  `yaml:"version,omitempty"`
	SerialNumber *IPMIText  `yaml:"serialNumber,omitempty"`
	AssetTag     *IPMIText  `yaml:"assetTag,omitempty"`
	FileID       *IPMIText  `yaml:"fileID,omitempty"`
	Custom       []IPMIText `yaml:"custom,omitempty"`
}

// IPMIInventoryRow is a record of the multi-record area.
type IPMIInventoryRow struct {
	Type uint8  `yaml:"type,omitempty"`
	Data string `yaml:"data,omitempty"` // in hexadecimal
}

// IPMIText is a text of an area: a source, or a value that never changes.
type IPMIText struct {
	// Source is a key of the machine, as a stated row's is, or a place, `<path>#<pointer>`, in the controller's tree.
	Source string  `yaml:"source,omitempty"`
	Value  *string `yaml:"value,omitempty"`
}

// Device is a FRU inventory device as it is served.
type Device struct {
	ID    uint8
	Part  string      // "" for none
	Bound []BoundText // in the order of the areas
	// Constant are the keys of the texts that never change, in that order too.
	Constant []string
	raw      []byte // nil where the areas are stated
	stated   IPMIFRU
}

// BoundText is a text of a device that has a source, by its key in the device.
type BoundText struct{ At, Source string }

// Raw says whether the device is stated as bytes.
func (d Device) Raw() bool { return d.raw != nil }

const (
	// maxDevice is the most bytes of a device, which Get FRU Inventory Area Info has two bytes to tell.
	maxDevice = 0xffff
	// noDevice is the device id that IPMI reserves.
	noDevice = 0xff
	// partPrefix begins a source that is a part's presence.
	partPrefix = "c:"
	// customAt is the key of an area's further texts.
	customAt = "custom/"
)

var (
	errNoID    = errors.New("left out")
	errNoText  = errors.New("not one of a source and a value")
	errNoBytes = errors.New("no bytes in hexadecimal")
	// ErrUnfit is a text that no area can hold.
	ErrUnfit = errors.New("a text of one character, of over 63, or outside Latin-1")
)

// Devices are the FRU inventory devices in order. They are refused where one cannot be served as it is stated, whatever text
// its sources come to have, or not beside the others, by its place in the set.
func (i *IPMI) Devices() ([]Device, error) {
	var out []Device
	ids := map[uint8]bool{}
	for n, f := range i.FRU {
		at := fmt.Sprintf("/ipmi/fru/%d", n)
		switch {
		case f.ID == nil:
			return nil, fmt.Errorf("%s/id: %w", at, errNoID)
		case *f.ID == noDevice:
			return nil, fmt.Errorf("%s/id: a device id of FFh, which is reserved", at)
		case ids[*f.ID]:
			return nil, fmt.Errorf("%s/id: the id of another device", at)
		}
		ids[*f.ID] = true
		d, key, err := f.device()
		if err != nil {
			return nil, fmt.Errorf("%s%s: %w", at, key, err)
		}
		out = append(out, d)
	}
	return out, nil
}

// device is f as it is served, or why it cannot be, with the key at fault.
func (f IPMIFRU) device() (d Device, key string, err error) {
	d = Device{ID: *f.ID, Part: f.Part, stated: f}
	areas := f.Chassis != nil || f.Board != nil || f.Product != nil || f.MultiRecords != nil
	if f.Raw != nil {
		if areas {
			return d, "/raw", errors.New("bytes beside an area")
		}
		d.raw, err = rawDevice(*f.Raw)
		return d, "/raw", err
	}
	if !areas {
		return d, "", errors.New("neither an area nor bytes")
	}
	for _, t := range f.texts() {
		if t.IPMIText == nil {
			continue
		}
		if err := t.check(); err != nil {
			return d, "/" + t.at, err
		}
		if t.Source != "" {
			d.Bound = append(d.Bound, BoundText{t.at, t.Source})
		} else {
			d.Constant = append(d.Constant, t.at)
		}
	}
	for n, r := range f.MultiRecords {
		switch b, err := hex.DecodeString(r.Data); {
		case err != nil:
			return d, fmt.Sprintf("/multiRecords/%d/data", n), errNoBytes
		case len(b) > 0xff:
			return d, fmt.Sprintf("/multiRecords/%d/data", n), errors.New("over 255 bytes")
		}
	}
	if b := f.Board; b != nil && b.Manufactured != nil && b.Manufactured.IsZero() {
		return d, "/board/manufactured", errors.New("a date that reads as left out")
	}
	longest := strings.Repeat("x", records.MaxText)
	whole := f.contents(func(string) string { return longest })
	for _, a := range []struct {
		key  string
		area records.FRU
	}{{"/chassis", records.FRU{Chassis: whole.Chassis}}, {"/board", records.FRU{Board: whole.Board}},
		{"/product", records.FRU{Product: whole.Product}}, {"", whole}} {
		if _, err := records.EncodeFRU(a.area); err != nil {
			return d, a.key, err
		}
	}
	return d, "", nil
}

func rawDevice(text string) ([]byte, error) {
	if len(text) > 2*maxDevice {
		return nil, errors.New("longer than a device can be")
	}
	b, err := hex.DecodeString(text)
	if err != nil {
		return nil, errNoBytes
	}
	if _, err = records.DecodeFRU(b); errors.Is(err, ipmi.ErrUnserved) {
		err = nil
	}
	return b, err
}

// keyed is a text by its key in the device, nil where it is left out.
type keyed struct {
	at string
	*IPMIText
}

// texts are the texts of every area, in the order that they stand in.
func (f *IPMIFRU) texts() []keyed {
	var out []keyed
	area := func(name string, custom []IPMIText, texts ...keyed) {
		for n := range custom {
			texts = append(texts, keyed{customAt + strconv.Itoa(n), &custom[n]})
		}
		for _, t := range texts {
			out = append(out, keyed{name + "/" + t.at, t.IPMIText})
		}
	}
	if c := f.Chassis; c != nil {
		area("chassis", c.Custom, keyed{"partNumber", c.PartNumber}, keyed{"serialNumber", c.SerialNumber})
	}
	if c := f.Board; c != nil {
		area("board", c.Custom, keyed{"manufacturer", c.Manufacturer}, keyed{"productName", c.ProductName},
			keyed{"serialNumber", c.SerialNumber}, keyed{"partNumber", c.PartNumber}, keyed{"fileID", c.FileID})
	}
	if c := f.Product; c != nil {
		area("product", c.Custom, keyed{"manufacturer", c.Manufacturer}, keyed{"name", c.Name},
			keyed{"partNumber", c.PartNumber}, keyed{"version", c.Version}, keyed{"serialNumber", c.SerialNumber},
			keyed{"assetTag", c.AssetTag}, keyed{"fileID", c.FileID})
	}
	return out
}

func (t *IPMIText) check() error {
	switch {
	case (t.Source == "") == (t.Value == nil):
		return errNoText
	case t.Value != nil && !records.Holds(*t.Value):
		return ErrUnfit
	case strings.HasPrefix(t.Source, partPrefix):
		return errors.New("a part's presence, which is no text")
	case t.ByPlace() && !isPlace(t.Source):
		return errNoPlace
	}
	return nil
}

// ByPlace says whether the source is a place in the controller's tree, and no key of the machine.
func (t *IPMIText) ByPlace() bool { return strings.HasPrefix(t.Source, "/") }

// Image is the contents of the device, with each of its sources read by read. A text that the areas cannot hold, as a part may
// bring that replaced another, is an empty field, which says that nothing is told. What it gives is not to be changed.
func (d Device) Image(read func(source string) string) []byte {
	if d.raw != nil {
		return d.raw
	}
	b, _ := records.EncodeFRU(d.stated.contents(func(source string) string {
		if text := read(source); records.Holds(text) {
			return text
		}
		return ""
	})) // which device saw fit with the longest texts there are
	return b
}

// contents is the device with each source read by read. The record data are in hexadecimal.
func (f *IPMIFRU) contents(read func(source string) string) records.FRU {
	text := func(t *IPMIText) string {
		switch {
		case t == nil:
			return ""
		case t.Value != nil:
			return *t.Value
		}
		return read(t.Source)
	}
	texts := func(list []IPMIText) (out []string) {
		for n := range list {
			out = append(out, text(&list[n]))
		}
		return out
	}
	var out records.FRU
	if c := f.Chassis; c != nil {
		out.Chassis = &records.Chassis{Type: c.Type, PartNumber: text(c.PartNumber), SerialNumber: text(c.SerialNumber),
			Custom: texts(c.Custom)}
	}
	if c := f.Board; c != nil {
		out.Board = &records.Board{Language: c.Language, Manufacturer: text(c.Manufacturer), ProductName: text(c.ProductName),
			SerialNumber: text(c.SerialNumber), PartNumber: text(c.PartNumber), FileID: text(c.FileID), Custom: texts(c.Custom)}
		if c.Manufactured != nil {
			out.Board.Manufactured = *c.Manufactured
		}
	}
	if c := f.Product; c != nil {
		out.Product = &records.Product{Language: c.Language, Manufacturer: text(c.Manufacturer), Name: text(c.Name),
			PartNumber: text(c.PartNumber), Version: text(c.Version), SerialNumber: text(c.SerialNumber),
			AssetTag: text(c.AssetTag), FileID: text(c.FileID), Custom: texts(c.Custom)}
	}
	for _, r := range f.MultiRecords {
		data, _ := hex.DecodeString(r.Data)
		out.MultiRecords = append(out.MultiRecords, records.MultiRecord{Type: r.Type, Data: data})
	}
	return out
}
