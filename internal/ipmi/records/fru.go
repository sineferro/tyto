// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"bytes"
	"time"
)

// FRU is the contents of a FRU inventory device, each area nil where there is none. A text in it is empty or of 2 to 63
// characters. There is no internal use area.
type FRU struct {
	Chassis      *Chassis
	Board        *Board
	Product      *Product
	MultiRecords []MultiRecord
}

// Chassis is the chassis info area.
type Chassis struct {
	Type                     uint8 // as SMBIOS counts them
	PartNumber, SerialNumber string
	Custom                   []string
}

// Board is the board info area.
type Board struct {
	Language uint8 // 0 or 25, which are both English
	// Manufactured is cut to its minute, from 00:01 on 1 January 1996 to 20:15 on 24 November 2027, in UTC. Zero is not
	// stated, and is written as the minute before.
	Manufactured                                                time.Time
	Manufacturer, ProductName, SerialNumber, PartNumber, FileID string
	Custom                                                      []string
}

// Product is the product info area.
type Product struct {
	Language                                                                uint8 // as of a Board
	Manufacturer, Name, PartNumber, Version, SerialNumber, AssetTag, FileID string
	Custom                                                                  []string
}

// MultiRecord is a record of the multi-record area, in the format of version 2.
type MultiRecord struct {
	Type uint8
	Data []byte // at most 255 bytes
}

const (
	unit          = 8 // what the offsets and the lengths of areas count
	maxUnits      = 0xff
	maxFRU        = 0xffff // Get FRU Inventory Area Info has two bytes for the size
	formatVersion = 1
	endOfFields   = latin1 | 1

	recordHeader = 5
	multiVersion = 2
	lastRecord   = 0x80
	maxRecord    = 0xff

	otherEnglish = 25
	epoch        = 820454400 / 60 // the minute that 1996 began in, since 1970
	maxMinute    = 1<<24 - 1
)

// MaxText is the most characters of a text of an area.
const MaxText = 0x3f

// Holds says whether an area can hold a text.
func Holds(text string) bool {
	_, fits := appendText(nil, text, MaxText)
	return fits
}

// The places of the areas' offsets in the header.
const (
	internalAt = 1 + iota
	chassisAt
	boardAt
	productAt
	multiAt
)

func (c *Chassis) fields() []*string { return []*string{&c.PartNumber, &c.SerialNumber} }

func (c *Board) fields() []*string {
	return []*string{&c.Manufacturer, &c.ProductName, &c.SerialNumber, &c.PartNumber, &c.FileID}
}

func (c *Product) fields() []*string {
	return []*string{&c.Manufacturer, &c.Name, &c.PartNumber, &c.Version, &c.SerialNumber, &c.AssetTag, &c.FileID}
}

// EncodeFRU writes a device's contents, the areas one after the other as the specification orders them.
func EncodeFRU(f FRU) ([]byte, error) {
	w := inventory{b: []byte{formatVersion, 0, 0, 0, 0, 0, 0, 0}}
	if c := f.Chassis; c != nil {
		w.area(chassisAt, []byte{c.Type}, c.fields(), c.Custom)
	}
	if c := f.Board; c != nil {
		w.english(c.Language)
		var minute int64
		if !c.Manufactured.IsZero() {
			minute = c.Manufactured.Unix()/60 - epoch
			w.fit("manufacturing date", minute > 0 && minute <= maxMinute)
		}
		w.area(boardAt, []byte{c.Language, uint8(minute & 0xff), uint8(minute >> 8 & 0xff), uint8(minute >> 16 & 0xff)},
			c.fields(), c.Custom)
	}
	if c := f.Product; c != nil {
		w.english(c.Language)
		w.area(productAt, []byte{c.Language}, c.fields(), c.Custom)
	}
	if len(f.MultiRecords) > 0 {
		w.start(multiAt)
	}
	for i, r := range f.MultiRecords {
		w.fit("record data", len(r.Data) <= maxRecord)
		head := []byte{r.Type, multiVersion, uint8(len(r.Data) & 0xff), -sum(r.Data)}
		if i == len(f.MultiRecords)-1 {
			head[1] |= lastRecord
		}
		w.b = append(append(append(w.b, head...), -sum(head)), r.Data...)
	}
	w.fit("size of the device", len(w.b) <= maxFRU)
	if w.misfit != "" {
		return nil, misfit(w.misfit)
	}
	w.b[unit-1] = -sum(w.b[:unit])
	return w.b, nil
}

// inventory is a device's contents as they are written.
type inventory struct {
	b      []byte
	misfit string // the first value that does not fit
}

func (w *inventory) fit(name string, fits bool) {
	if !fits && w.misfit == "" {
		w.misfit = name
	}
}

// english refuses the languages whose text is of two bytes to a character.
func (w *inventory) english(language uint8) {
	w.fit("language code", language == 0 || language == otherEnglish)
}

// start has the next area begin here.
func (w *inventory) start(at int) {
	w.fit("offset of an area", len(w.b)/unit <= maxUnits)
	w.b[at] = uint8(len(w.b) / unit & 0xff)
}

func (w *inventory) area(at int, head []byte, fields []*string, custom []string) {
	w.start(at)
	a := append([]byte{formatVersion, 0}, head...)
	field := func(s string) {
		var fits bool
		a, fits = appendText(a, s, MaxText)
		w.fit("text of an area", fits)
	}
	for _, s := range fields {
		field(*s)
	}
	for _, s := range custom {
		field(s)
	}
	a = append(a, endOfFields)
	for len(a)%unit != unit-1 {
		a = append(a, 0)
	}
	units := (len(a) + 1) / unit
	w.fit("length of an area", units <= maxUnits)
	a[1] = uint8(units & 0xff)
	w.b = append(append(w.b, a...), -sum(a))
}

// sum adds up bytes. Over bytes that end in their checksum it is zero.
func sum(b []byte) (s uint8) {
	for _, c := range b {
		s += c
	}
	return s
}

// DecodeFRU reads a device's contents. Bytes after them, as a device that is larger than its contents has, are refused with
// ipmi.ErrUnserved.
func DecodeFRU(b []byte) (FRU, error) {
	if len(b) < unit || len(b) > maxFRU {
		return FRU{}, malformed("size of the device")
	}
	if sum(b[:unit]) != 0 {
		return FRU{}, malformed("checksum of the header")
	}
	for _, at := range b[internalAt : multiAt+1] {
		if int(at)*unit >= len(b) {
			return FRU{}, malformed("offset of an area")
		}
	}
	var f FRU
	if b[chassisAt] != 0 {
		c := &Chassis{}
		head, err := readArea(b, chassisAt, 1, c.fields(), &c.Custom)
		if err != nil {
			return FRU{}, err
		}
		c.Type = head[0]
		f.Chassis = c
	}
	if b[boardAt] != 0 {
		c := &Board{}
		head, err := readArea(b, boardAt, 4, c.fields(), &c.Custom)
		if err != nil {
			return FRU{}, err
		}
		c.Language = head[0]
		if minute := int64(head[1]) | int64(head[2])<<8 | int64(head[3])<<16; minute != 0 {
			c.Manufactured = time.Unix((epoch+minute)*60, 0).UTC()
		}
		f.Board = c
	}
	if b[productAt] != 0 {
		c := &Product{}
		head, err := readArea(b, productAt, 1, c.fields(), &c.Custom)
		if err != nil {
			return FRU{}, err
		}
		c.Language = head[0]
		f.Product = c
	}
	if b[multiAt] != 0 {
		var err error
		if f.MultiRecords, err = readRecords(b[int(b[multiAt])*unit:]); err != nil {
			return FRU{}, err
		}
	}
	if again, err := EncodeFRU(f); err != nil || !bytes.Equal(again, b) {
		return FRU{}, errForm
	}
	return f, nil
}

// readArea reads the area whose offset is at at: its fixed bytes, which it gives, and its texts, whatever their type.
func readArea(b []byte, at, fixed int, fields []*string, custom *[]string) ([]byte, error) {
	const start = 2
	b = b[int(b[at])*unit:]
	if len(b) < unit || b[1] == 0 || int(b[1])*unit > len(b) {
		return nil, malformed("length of an area")
	}
	b = b[:int(b[1])*unit]
	if sum(b) != 0 {
		return nil, malformed("checksum of an area")
	}
	head, rest := b[start:][:fixed], b[start+fixed:len(b)-1]
	for i := 0; ; i++ {
		if len(rest) == 0 {
			return nil, malformed("fields without an end")
		}
		if rest[0] == endOfFields {
			if i < len(fields) {
				return nil, malformed("missing fields")
			}
			return head, nil
		}
		n := int(rest[0] & MaxText)
		if n >= len(rest) {
			return nil, malformed("field beyond its area")
		}
		if s := text(rest[1:][:n]); i < len(fields) {
			*fields[i] = s
		} else {
			*custom = append(*custom, s)
		}
		rest = rest[1+n:]
	}
}

func readRecords(b []byte) (all []MultiRecord, err error) {
	for {
		if len(b) < recordHeader || len(b) < recordHeader+int(b[2]) {
			return nil, malformed("length of a record")
		}
		head, data := b[:recordHeader], b[recordHeader:][:b[2]]
		if sum(head) != 0 || sum(data)+head[3] != 0 {
			return nil, malformed("checksum of a record")
		}
		r := MultiRecord{Type: head[0]}
		if len(data) > 0 {
			r.Data = bytes.Clone(data)
		}
		all = append(all, r)
		if head[1]&lastRecord != 0 {
			return all, nil
		}
		b = b[recordHeader+len(data):]
	}
}
