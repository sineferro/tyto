// SPDX-License-Identifier: BSD-3-Clause

// Package efivars reads and writes the UEFI variable store that edk2 firmware keeps in a flash file, in its authenticated
// layout, and the boot entries and device paths that live in it.
package efivars

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"unicode/utf16"
)

// What a store may be: the sizes are far past what a firmware keeps and far short of what exhausts a run.
const (
	maxImage = 4 << 20
	maxVars  = 2048
	maxName  = 1024 // bytes, terminator included
	header   = 60   // of an authenticated variable
	startID  = 0x55aa
)

var (
	// ErrMalformed is an image that is no volume or no store, or one that a variable runs out of.
	ErrMalformed = errors.New("efivars: malformed")
	// ErrLayout is a store of another layout than the authenticated one.
	ErrLayout = errors.New("efivars: layout not supported")
	// ErrUnhealthy is a store that is not formatted or not healthy.
	ErrUnhealthy = errors.New("efivars: store not healthy")
	// ErrPending is a store whose firmware has a write of its own pending.
	ErrPending = errors.New("efivars: write pending")
	// ErrFull is a store with no room for its variables.
	ErrFull = errors.New("efivars: store full")
)

// GUID is a namespace as its bytes lie on disk.
type GUID [16]byte

// Global is the namespace of the boot variables.
var Global = GUID{0x61, 0xdf, 0xe4, 0x8b, 0xca, 0x93, 0xd2, 0x11, 0xaa, 0x0d, 0x00, 0xe0, 0x98, 0x03, 0x2b, 0x8c}

var (
	le        = binary.LittleEndian
	volumeID  = []byte{0x8d, 0x2b, 0xf1, 0xff, 0x96, 0x76, 0x8b, 0x4c, 0xa9, 0x85, 0x27, 0x47, 0x07, 0x5b, 0x4f, 0x50}
	authStore = []byte{0x78, 0x2c, 0xf3, 0xaa, 0x7b, 0x94, 0x9a, 0x43, 0xa1, 0x80, 0x2e, 0x14, 0x4e, 0xc3, 0x77, 0x92}
)

// variable keeps its bytes whole, so that what a store does not change is written as it was.
type variable struct {
	raw  []byte
	guid GUID
	name []byte // as on disk, terminator included, a view of raw
}

func newVariable(raw []byte) variable {
	n := le.Uint32(raw[36:])
	return variable{raw: raw, guid: GUID(raw[44:60]), name: raw[header : header+n]}
}

// Store is the variables of an image.
type Store struct {
	img        []byte
	first, end int
	vars       []variable
}

func align(n int) int { return (n + 3) &^ 3 }

func diskName(name string) []byte {
	var b []byte
	for _, c := range append(utf16.Encode([]rune(name)), 0) {
		b = le.AppendUint16(b, c)
	}
	return b
}

// Open reads the store of the volume that img begins with. Nothing of img is kept, and what is behind the volume, as in a flash
// larger than it, is no part of the store.
func Open(img []byte) (*Store, error) {
	if len(img) < 0x40 || string(img[0x28:0x2c]) != "_FVH" || !bytes.Equal(img[0x10:0x20], volumeID) {
		return nil, ErrMalformed
	}
	if n := le.Uint64(img[0x20:]); n < 0x40 || n > maxImage || n > uint64(len(img)) {
		return nil, ErrMalformed
	} else {
		img = img[:n]
	}
	hl := int(le.Uint16(img[0x30:]))
	if hl < 0x40 || hl%2 != 0 || hl+28 > len(img) {
		return nil, ErrMalformed
	}
	var sum uint16
	for i := 0; i < hl; i += 2 {
		sum += le.Uint16(img[i:])
	}
	block := int(le.Uint32(img[0x3c:]))
	if sum != 0 || block == 0 {
		return nil, ErrMalformed
	}
	h := img[hl:]
	if !bytes.Equal(h[:16], authStore) {
		return nil, ErrLayout
	}
	size := int(le.Uint32(h[16:]))
	if size < 28 || size > len(h) {
		return nil, ErrMalformed
	}
	if h[20] != 0x5a || h[21] != 0xfe {
		return nil, ErrUnhealthy
	}
	s := &Store{img: slices.Clone(img), first: align(hl + 28), end: hl + size}
	if s.first > s.end {
		return nil, ErrMalformed
	}
	if err := s.read(); err != nil {
		return nil, err
	}
	if pending(img, align(s.end), block) {
		return nil, ErrPending
	}
	return s, nil
}

// read takes the variables that stand. An unfinished header has no size and is stepped over on its own.
func (s *Store) read() error {
	area := s.img[s.first:s.end]
	var found []variable
	for at := 0; at+header <= len(area) && le.Uint16(area[at:]) == startID; {
		h := area[at:]
		state, attrs, n, d := h[2], le.Uint32(h[4:]), le.Uint32(h[36:]), le.Uint32(h[40:])
		if state == 0xff || attrs == ^uint32(0) || n == ^uint32(0) || d == ^uint32(0) {
			at = align(at + header)
			continue
		}
		size := header + int(n) + int(d)
		if size > len(area)-at {
			return ErrMalformed
		}
		if state == 0x3f || state == 0x3e {
			if n == 0 || n%2 != 0 || n > maxName || le.Uint16(h[header+n-2:]) != 0 || len(found) == maxVars {
				return ErrMalformed
			}
			found = append(found, newVariable(h[:size:size]))
		}
		at = align(at + size)
	}
	stands := map[string]bool{}
	for _, v := range found {
		if v.raw[2] == 0x3f {
			stands[string(v.guid[:])+string(v.name)] = true
		}
	}
	for _, v := range found {
		if v.raw[2] == 0x3f || !stands[string(v.guid[:])+string(v.name)] {
			s.vars = append(s.vars, v)
		}
	}
	return nil
}

func (s *Store) find(g GUID, name []byte) int {
	return slices.IndexFunc(s.vars, func(v variable) bool { return v.guid == g && bytes.Equal(v.name, name) })
}

// Get is the data of the variable that stands.
func (s *Store) Get(g GUID, name string) ([]byte, bool) {
	i := s.find(g, diskName(name))
	if i < 0 {
		return nil, false
	}
	v := s.vars[i]
	return slices.Clone(v.raw[header+len(v.name):]), true
}

// Set puts a variable with a fresh header in the place of the one that stands, or last.
func (s *Store) Set(g GUID, name string, attrs uint32, data []byte) {
	nm := diskName(name)
	raw := le.AppendUint16(nil, startID)
	raw = append(raw, 0x3f, 0)
	raw = le.AppendUint32(raw, attrs)
	raw = append(raw, make([]byte, 28)...)
	raw = le.AppendUint32(raw, uint32(len(nm)))   //nolint:gosec // a name of a caller's
	raw = le.AppendUint32(raw, uint32(len(data))) //nolint:gosec // data of a caller's
	raw = append(append(append(raw, g[:]...), nm...), data...)
	v := newVariable(raw)
	i := s.find(g, nm)
	if i < 0 {
		s.vars = append(s.vars, v)
		return
	}
	s.Delete(g, name)
	s.vars = slices.Insert(s.vars, i, v)
}

// Delete removes the variable.
func (s *Store) Delete(g GUID, name string) {
	nm := diskName(name)
	s.vars = slices.DeleteFunc(s.vars, func(v variable) bool { return v.guid == g && bytes.Equal(v.name, nm) })
}

// Bytes is the volume with its variables laid one after another and the rest of their area erased.
func (s *Store) Bytes() ([]byte, error) {
	at := s.first
	for _, v := range s.vars {
		if at+len(v.raw) > s.end {
			return nil, ErrFull
		}
		at = align(at + len(v.raw))
	}
	out := slices.Clone(s.img)
	area := out[s.first:s.end]
	for i := range area {
		area[i] = 0xff
	}
	at = 0
	for _, v := range s.vars {
		copy(area[at:], v.raw)
		at = align(at + len(v.raw))
	}
	return out, nil
}

// Order is the boot order, as far as it goes.
func (s *Store) Order() []uint16 {
	data, _ := s.Get(Global, "BootOrder")
	var out []uint16
	for ; len(data) >= 2; data = data[2:] {
		out = append(out, le.Uint16(data))
	}
	return out
}

// SetOrder replaces the boot order.
func (s *Store) SetOrder(order []uint16) {
	var b []byte
	for _, n := range order {
		b = le.AppendUint16(b, n)
	}
	s.Set(Global, "BootOrder", 7, b)
}
