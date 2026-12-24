// SPDX-License-Identifier: BSD-3-Clause

// Package ffs reads the version of a host firmware image on a flash chip partitioned by an FFS table, and writes the least
// image that holds one.
package ffs

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"math/bits"
	"slices"
)

// The words a chip is refused with, each fixed. All but ErrRead, ErrSize and ErrVersion of Write say the image is not valid.
var (
	ErrRead      = errors.New("ffs: the chip cannot be read")
	ErrSize      = errors.New("ffs: a chip of a size that no image fits")
	ErrNoTable   = errors.New("ffs: no partition table")
	ErrHeader    = errors.New("ffs: the table's header is unsound")
	ErrEntry     = errors.New("ffs: an entry of the table is unsound")
	ErrNoVersion = errors.New("ffs: no version partition")
	ErrECC       = errors.New("ffs: the version partition's check bytes are wrong")
	ErrVersion   = errors.New("ffs: no usable version")
	ErrBackup    = errors.New("ffs: the backup table is unsound or names other partitions")
)

// The layout of the table: its header and entries, and what bounds them.
const (
	magic      = 0x50415254 // "PART"
	headerLen  = 48
	entryLen   = 128
	nameLen    = 16
	maxEntries = 256
	minBlock   = 4 << 10
	maxBlock   = 64 << 10
	eccFlag    = 0x8000
	// maxPartition is the most of the version partition that is read, without its check bytes.
	maxPartition = 64 << 10
	// A secure header, where a partition starts with one, stands before what the partition holds.
	secureMagic = 0x17082011
	secureLen   = 4 << 10
	maxVersion  = 128
)

// The names of the partitions that are looked up.
const (
	tableName   = "part"
	versionName = "VERSION"
	backupName  = "BACKUP_PART"
)

// entry is one partition: its place and size in bytes, and whether check bytes stand between its data.
type entry struct {
	name       string
	base, size int64
	ecc        bool
}

// Read is the version of the image on the chip of size bytes that r reads. It reads no more than the table's entries, as
// many again of the backup table, and the start of the version partition.
func Read(r io.ReaderAt, size int64) (string, error) {
	t, err := readTable(r, 0, size)
	if err != nil {
		return "", err
	}
	v, ok := t.named(versionName)
	if !ok {
		return "", ErrNoVersion
	}
	version, err := readVersion(r, v)
	if err != nil {
		return "", err
	}
	// The backup lies at the chip's end, which an image written in the order of its addresses writes last.
	if b, ok := t.named(backupName); ok {
		if b.size < t.length() {
			return "", ErrBackup
		}
		have, err := readTable(r, b.base, size)
		switch {
		case errors.Is(err, ErrRead):
			return "", err
		case err != nil || have.block != t.block || have.all != t.all || len(have.entries) != len(t.entries) ||
			!slices.Equal(have.places(), t.places()):
			return "", ErrBackup
		}
	}
	return version, nil
}

// toc is what one partition table says: the size of a block, how many the chip has, and the partitions.
type toc struct {
	block, all int64
	entries    []entry
}

func (t toc) named(name string) (entry, bool) {
	i := slices.IndexFunc(t.entries, func(e entry) bool { return e.name == name })
	if i < 0 {
		return entry{}, false
	}
	return t.entries[i], true
}

func (t toc) length() int64 { return headerLen + int64(len(t.entries))*entryLen }

// places is where the partitions of data lie. A table and its backup each name their own place and the other's, so those
// two partitions are left out.
func (t toc) places() []entry {
	var out []entry
	for _, e := range t.entries {
		if e.name != tableName && e.name != backupName {
			out = append(out, entry{name: e.name, base: e.base, size: e.size})
		}
	}
	slices.SortFunc(out, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.base, b.base), cmp.Compare(a.size, b.size), cmp.Compare(a.name, b.name))
	})
	return out
}

func readAt(r io.ReaderAt, b []byte, at int64) error {
	if n, err := r.ReadAt(b, at); n < len(b) || err != nil && !errors.Is(err, io.EOF) {
		return ErrRead
	}
	return nil
}

// checksum is the exclusive or of the words of b, its own checksum among them: zero where that is right.
func checksum(b []byte) uint32 {
	var x uint32
	for i := 0; i+4 <= len(b); i += 4 {
		x ^= binary.BigEndian.Uint32(b[i:])
	}
	return x
}

// readTable is the table that starts at at.
func readTable(r io.ReaderAt, at, size int64) (toc, error) {
	if size < headerLen {
		return toc{}, ErrNoTable
	}
	head := make([]byte, headerLen)
	if err := readAt(r, head, at); err != nil {
		return toc{}, err
	}
	word := func(b []byte, at int) int64 { return int64(binary.BigEndian.Uint32(b[at:])) }
	if word(head, 0) != magic {
		return toc{}, ErrNoTable
	}
	blocks, each, count, block, all := word(head, 8), word(head, 12), word(head, 16), word(head, 20), word(head, 24)
	if word(head, 4) != 1 || checksum(head) != 0 || each != entryLen || count < 1 || count > maxEntries ||
		block < minBlock || block > maxBlock || bits.OnesCount64(uint64(block)) != 1 || all < 1 || all > size/block ||
		blocks < 1 || blocks > all || headerLen+count*entryLen > blocks*block {
		return toc{}, ErrHeader
	}
	raw := make([]byte, headerLen+count*entryLen)
	if err := readAt(r, raw, at); err != nil {
		return toc{}, err
	}
	entries := make([]entry, 0, count)
	for b := range slices.Chunk(raw[headerLen:], entryLen) {
		name, _, ended := bytes.Cut(b[:nameLen], []byte{0})
		base, n := word(b, 16), word(b, 20)
		if checksum(b) != 0 || !ended || len(name) == 0 || !printable(name) || base+n > all {
			return toc{}, ErrEntry
		}
		entries = append(entries, entry{name: string(name), base: base * block, size: n * block,
			ecc: binary.BigEndian.Uint16(b[62:])&eccFlag != 0})
	}
	if overlapping(entries) {
		return toc{}, ErrEntry
	}
	return toc{block: block, all: all, entries: entries}, nil
}

func overlapping(entries []entry) bool {
	held := slices.DeleteFunc(slices.Clone(entries), func(e entry) bool { return e.size == 0 })
	slices.SortFunc(held, func(a, b entry) int { return int(a.base - b.base) })
	for i := 1; i < len(held); i++ {
		if held[i].base < held[i-1].base+held[i-1].size {
			return true
		}
	}
	return false
}

func printable(b []byte) bool {
	return !slices.ContainsFunc(b, func(c byte) bool { return c < 0x20 || c > 0x7e })
}

// readVersion is the first line of the partition e, past a secure header. Check bytes are applied as far as it is read.
func readVersion(r io.ReaderAt, e entry) (string, error) {
	most, step := int64(maxPartition), 0
	if e.ecc {
		most, step = maxPartition/8*9, 9
	}
	raw := make([]byte, min(e.size, most))
	if err := readAt(r, raw, e.base); err != nil {
		return "", err
	}
	if step == 0 {
		if v, done := line(raw); done && v != "" {
			return v, nil
		}
		return "", ErrVersion
	}
	data := make([]byte, 0, len(raw)/step*8)
	for group := range slices.Chunk(raw, step) {
		if len(group) < step {
			break
		}
		if !correct(group) {
			return "", ErrECC
		}
		data = append(data, group[:8]...)
		if v, done := line(data); done {
			if v == "" {
				return "", ErrVersion
			}
			return v, nil
		}
	}
	return "", ErrVersion
}

// line is the version that the data of a partition starts with, and whether enough of it was there to say: an empty
// version is none that can be used.
func line(data []byte) (string, bool) {
	if len(data) >= 4 && binary.BigEndian.Uint32(data) == secureMagic {
		if len(data) <= secureLen {
			return "", false
		}
		data = data[secureLen:]
	}
	head := data[:min(len(data), maxVersion+1)]
	end := bytes.IndexAny(head, "\n\x00")
	switch {
	case end < 0:
		return "", len(head) > maxVersion
	case !printable(head[:end]):
		return "", true
	}
	return string(head[:end]), true
}

// writeBlock is the block size of an image that is written, and the size of each of its partitions.
const writeBlock = 4 << 10

// Holds says whether an image can hold version.
func Holds(version string) bool {
	return len(version) >= 1 && len(version) <= maxVersion && printable([]byte(version))
}

// Fits says whether an image can be written onto a chip of size bytes.
func Fits(size int64) bool {
	return size >= 3*writeBlock && size%writeBlock == 0 && size/writeBlock < 1<<31
}

// extended is what follows the version's line, as an image's build writes it: a firmware that finds no second line takes
// the image for an invalid one.
const extended = "\n\tsynthetic\n\x00"

// Write writes onto the blank chip of size bytes an image that holds version: the table, the version partition and the
// backup table at the chip's end. Each table names its own place as its first partition and the other's as its last.
func Write(w io.WriterAt, size int64, version string) error {
	switch {
	case !Fits(size):
		return ErrSize
	case !Holds(version):
		return ErrVersion
	}
	all := uint32(size / writeBlock) //nolint:gosec // bounded by fits
	body := version + extended
	build := func(own, other uint32) []byte {
		parts := []struct {
			name               string
			base, kind, actual uint32
		}{
			{tableName, own, 3, writeBlock},
			{versionName, 1, 1, uint32(len(body))}, //nolint:gosec // bounded by Holds
			{backupName, other, 1, writeBlock},
		}
		b := make([]byte, headerLen+len(parts)*entryLen)
		put := func(b []byte, at int, v uint32) { binary.BigEndian.PutUint32(b[at:], v) }
		sum := func(b []byte) { put(b, len(b)-4, checksum(b)) }
		for at, v := range []uint32{magic, 1, 1, entryLen, uint32(len(parts)), writeBlock, all} { //nolint:gosec // three parts
			put(b, 4*at, v)
		}
		sum(b[:headerLen])
		for i, p := range parts {
			e := b[headerLen+i*entryLen:][:entryLen]
			copy(e, p.name)
			for at, v := range []uint32{p.base, 1, 1<<32 - 1, uint32(i + 1), p.kind, 0, p.actual} { //nolint:gosec // three parts
				put(e, nameLen+4*at, v)
			}
			sum(e)
		}
		return b
	}
	for _, at := range []struct {
		b  []byte
		at int64
	}{{build(0, all-1), 0}, {[]byte(body), writeBlock}, {build(all-1, 0), size - writeBlock}} {
		if _, err := w.WriteAt(at.b, at.at); err != nil {
			return err
		}
	}
	return nil
}

// eccRows are the bits of a data word that each bit of its check byte is the parity of, the lowest first.
var eccRows = [8]uint64{
	0x0000e8423c0f99ff, 0x00e8423c0f99ff00, 0xe8423c0f99ff0000, 0x423c0f99ff0000e8,
	0x3c0f99ff0000e842, 0x0f99ff0000e8423c, 0x99ff0000e8423c0f, 0xff0000e8423c0f99,
}

// eccByte is the check byte of eight bytes of data.
func eccByte(data []byte) byte {
	word := binary.BigEndian.Uint64(data)
	var out byte
	for i, row := range eccRows {
		out |= byte(bits.OnesCount64(word&row)&1) << i
	}
	return out
}

// correct applies the check byte of a group of eight bytes and it: one wrong bit is put right, or was the check byte's
// own, and it is false where more than one is wrong.
func correct(group []byte) bool {
	syndrome := eccByte(group[:8]) ^ group[8]
	if bits.OnesCount8(syndrome) <= 1 {
		return true
	}
	word := binary.BigEndian.Uint64(group)
	for i := range 64 {
		var one [8]byte
		binary.BigEndian.PutUint64(one[:], 1<<i)
		if eccByte(one[:]) == syndrome {
			binary.BigEndian.PutUint64(group, word^1<<i)
			return true
		}
	}
	return false
}
