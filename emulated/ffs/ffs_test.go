// SPDX-License-Identifier: BSD-3-Clause

package ffs

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

const (
	blk     = 4096
	chipLen = 4 * blk
	version = "open-firmware-v2.3"
)

// mem is a chip in memory that counts the bytes read from it.
type mem struct {
	b    []byte
	read int
}

func (m *mem) ReadAt(p []byte, off int64) (int, error) {
	if off > int64(len(m.b)) {
		return 0, io.EOF
	}
	n := copy(p, m.b[off:])
	m.read += n
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m *mem) WriteAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > int64(len(m.b)) {
		return 0, io.ErrShortWrite
	}
	return copy(m.b[off:], p), nil
}

type broken struct{}

func (broken) ReadAt([]byte, int64) (int, error) { return 0, errors.New("gone") }

func built(t testing.TB) []byte {
	t.Helper()
	m := &mem{b: bytes.Repeat([]byte{0xff}, chipLen)}
	if err := Write(m, chipLen, version); err != nil {
		t.Fatal(err)
	}
	return m.b
}

func word(b []byte, at int) uint32   { return binary.BigEndian.Uint32(b[at:]) }
func put(b []byte, at int, v uint32) { binary.BigEndian.PutUint32(b[at:], v) }
func entryAt(i int) int              { return 48 + 128*i }
func setName(b []byte, i int, name string) {
	copy(b[entryAt(i):entryAt(i)+16], append([]byte(name), make([]byte, 16)...))
}

// sum makes the checksum of the n bytes at at right again: the last word of them.
func sum(b []byte, at, n int) {
	put(b, at+n-4, 0)
	var x uint32
	for i := at; i < at+n; i += 4 {
		x ^= word(b, i)
	}
	put(b, at+n-4, x)
}

// table rewrites the checksums of the primary table and remakes the backup from it, as a tool that made the image would:
// the same partitions, but that each table names its own place first and the other's last.
func table(b []byte) {
	sum(b, 0, 48)
	for i := range 3 {
		sum(b, entryAt(i), 128)
	}
	backup(b, chipLen)
}

func backup(b []byte, size int) {
	back := b[size-blk:]
	copy(back, b[:entryAt(3)])
	last := uint32(size/blk - 1)
	put(back, entryAt(0)+16, last)
	put(back, entryAt(2)+16, 0)
	sum(back, entryAt(0), 128)
	sum(back, entryAt(2), 128)
}

// inBackup changes the backup alone, with its checksums right.
func inBackup(at int, v uint32) func([]byte) {
	return func(b []byte) {
		back := b[chipLen-blk:]
		put(back, at, v)
		sum(back, 0, 48)
		for i := range 3 {
			sum(back, entryAt(i), 128)
		}
	}
}

// versionAt puts body, encoded where ecc, into the version partition, flagged as it is encoded.
func versionAt(b, body []byte, ecc bool) {
	if ecc {
		var out []byte
		for chunk := range slices.Chunk(body, 8) {
			w := make([]byte, 8)
			copy(w, chunk)
			out = append(append(out, w...), eccByte(w))
		}
		body = out
		binary.BigEndian.PutUint16(b[entryAt(1)+62:], 0x8000)
		table(b)
	}
	copy(b[blk:2*blk], bytes.Repeat([]byte{0xff}, blk))
	copy(b[blk:2*blk], body)
}

func secured(body string) []byte {
	h := make([]byte, 4096)
	put(h, 0, 0x17082011)
	return append(h, body...)
}

func TestECC(t *testing.T) {
	for data, want := range map[string]byte{
		"0000000000000000": 0x00, "ffffffffffffffff": 0x00, "0000000000000001": 0xc1, "8000000000000000": 0xc4,
		"6f70656e2d706f77": 0x89, "0123456789abcdef": 0xdd,
	} {
		b, _ := hex.DecodeString(data)
		if got := eccByte(b); got != want {
			t.Errorf("the check byte of %s = %#02x, want %#02x", data, got, want)
		}
	}
}

func TestWrite(t *testing.T) {
	b := built(t)
	if string(b[:4]) != "PART" || word(b, 4) != 1 || word(b, 12) != 128 || word(b, 16) != 3 || word(b, 20) != blk ||
		word(b, 24) != 4 {
		t.Errorf("the header is % x", b[:48])
	}
	for i, want := range []struct {
		name       string
		base, size uint32
	}{{"part", 0, 1}, {"VERSION", 1, 1}, {"BACKUP_PART", 3, 1}} {
		e := b[entryAt(i):entryAt(i+1)]
		name, _, _ := strings.Cut(string(e[:16]), "\x00")
		var x uint32
		for j := 0; j < 128; j += 4 {
			x ^= word(e, j)
		}
		if name != want.name || word(e, 16) != want.base || word(e, 20) != want.size || x != 0 {
			t.Errorf("entry %d = %q at %d of %d, checksum %#x", i, name, word(e, 16), word(e, 20), x)
		}
	}
	back := bytes.Clone(b[:entryAt(3)])
	put(back, entryAt(0)+16, 3)
	put(back, entryAt(2)+16, 0)
	sum(back, entryAt(0), 128)
	sum(back, entryAt(2), 128)
	if !bytes.Equal(back, b[3*blk:3*blk+entryAt(3)]) {
		t.Error("the backup table does not name its own place first and the primary's last")
	}
	// the version, a second line that a firmware needs, and a zero byte, all of it counted
	want := version + "\n\tsynthetic\n\x00"
	if !bytes.HasPrefix(b[blk:], []byte(want)) || word(b, entryAt(1)+40) != uint32(len(want)) {
		t.Errorf("the version partition starts %q, of %d bytes", b[blk:blk+64], word(b, entryAt(1)+40))
	}
	for _, c := range []struct {
		size    int64
		version string
		want    error
	}{
		{chipLen, "", ErrVersion}, {chipLen, strings.Repeat("v", 129), ErrVersion}, {chipLen, "a\nb", ErrVersion},
		{chipLen, "caf\xc3\xa9", ErrVersion}, {chipLen + 1, version, ErrSize}, {2 * blk, version, ErrSize},
		{chipLen, strings.Repeat("v", 128), nil}, {3 * blk, version, nil},
	} {
		m := &mem{b: bytes.Repeat([]byte{0xff}, int(c.size))}
		if err := Write(m, c.size, c.version); !errors.Is(err, c.want) {
			t.Errorf("Write of %d bytes, a version of %d = %v, want %v", c.size, len(c.version), err, c.want)
		} else if err == nil {
			if got, err := Read(m, c.size); got != c.version || err != nil {
				t.Errorf("Read back = %q, %v", got, err)
			}
		}
	}
}

// readCases are the chips the reader is judged by: each breaks a built one in one way.
func readCases() []struct {
	name   string
	mutate func(b []byte)
	want   string
	err    error
} {
	header := func(at int, v uint32) func([]byte) {
		return func(b []byte) { put(b, at, v); table(b) }
	}
	entry := func(i, at int, v uint32) func([]byte) {
		return func(b []byte) { put(b, entryAt(i)+at, v); table(b) }
	}
	name := func(i int, s string) func([]byte) {
		return func(b []byte) { setName(b, i, s); table(b) }
	}
	body := func(s []byte, ecc bool) func([]byte) {
		return func(b []byte) { versionAt(b, s, ecc) }
	}
	long := strings.Repeat("v", 128)
	return []struct {
		name   string
		mutate func(b []byte)
		want   string
		err    error
	}{
		{"as built", func([]byte) {}, version, nil},
		{"erased", func(b []byte) { copy(b, bytes.Repeat([]byte{0xff}, len(b))) }, "", ErrNoTable},
		{"zeroed", func(b []byte) { clear(b) }, "", ErrNoTable},
		{"magic", header(0, 0x50415255), "", ErrNoTable},
		{"table version", header(4, 2), "", ErrHeader},
		{"header checksum", func(b []byte) { b[44] ^= 1 }, "", ErrHeader},
		{"entry size", header(12, 64), "", ErrHeader},
		{"no entry", header(16, 0), "", ErrHeader},
		{"too many entries", func(b []byte) { put(b, 8, 4); put(b, 16, 257); table(b) }, "", ErrHeader},
		{"entries past the table", header(16, 32), "", ErrHeader},
		{"table of no block", header(8, 0), "", ErrHeader},
		{"table of more blocks than the chip's", header(8, 5), "", ErrHeader},
		{"block under 4 KiB", header(20, 2048), "", ErrHeader},
		{"block no power of two", header(20, 3*blk), "", ErrHeader},
		{"block over 64 KiB", header(20, 128<<10), "", ErrHeader},
		{"no block", header(24, 0), "", ErrHeader},
		{"blocks past the chip", header(24, 5), "", ErrHeader},
		{"blocks that wrap", header(24, 0xffffffff), "", ErrHeader},
		{"entry checksum", func(b []byte) { b[entryAt(2)+124] ^= 1 }, "", ErrEntry},
		{"name unterminated", name(2, "0123456789abcdef"), "", ErrEntry},
		{"name empty", name(2, ""), "", ErrEntry},
		{"name unprintable", name(2, "a\x01"), "", ErrEntry},
		{"entry past the chip", entry(2, 20, 2), "", ErrEntry},
		{"entry that wraps", entry(2, 16, 0xffffffff), "", ErrEntry},
		{"entries that overlap", entry(2, 16, 1), "", ErrEntry},
		{"no version partition", name(1, "OTHER"), "", ErrNoVersion},
		{"a second table entry of no size", func(b []byte) { put(b, entryAt(0)+20, 0); table(b) }, version, nil},
		{"no backup listed", name(2, "OTHER"), version, nil},
		{"backup checksum", func(b []byte) { b[chipLen-blk+100] ^= 1 }, "", ErrBackup},
		{"backup header checksum", func(b []byte) { b[chipLen-blk+44] ^= 1 }, "", ErrBackup},
		{"backup a copy of the primary", func(b []byte) { copy(b[chipLen-blk:], b[:entryAt(3)]) }, version, nil},
		{"backup of another block count", inBackup(24, 5), "", ErrBackup},
		{"backup of fewer blocks, which hold all that it names", func(b []byte) {
			put(b, chipLen-blk+entryAt(0)+16, 0)
			put(b, chipLen-blk+entryAt(0)+20, 0)
			inBackup(24, 3)(b)
		}, "", ErrBackup},
		{"backup of another block size", inBackup(20, 8192), "", ErrBackup},
		{"backup of fewer entries", inBackup(16, 2), "", ErrBackup},
		{"backup with a partition moved", inBackup(entryAt(1)+16, 2), "", ErrBackup},
		{"backup with a partition resized", inBackup(entryAt(1)+20, 0), "", ErrBackup},
		{"backup with a partition renamed", inBackup(entryAt(1), 0x56455246), "", ErrBackup},
		{"backup never written", func(b []byte) { copy(b[chipLen-blk:], bytes.Repeat([]byte{0xff}, blk)) }, "", ErrBackup},
		{"backup too small", entry(2, 20, 0), "", ErrBackup},
		{"line ended by NUL", body([]byte("v1\x00more"), false), "v1", nil},
		{"the first line only", body([]byte("v1\n\textended\n"), false), "v1", nil},
		{"longest", body([]byte(long+"\n"), false), long, nil},
		{"too long", body([]byte(long+"v\n"), false), "", ErrVersion},
		{"empty line", body([]byte("\nv1\n"), false), "", ErrVersion},
		{"unprintable", body([]byte("v\x1b1\n"), false), "", ErrVersion},
		{"never ended", body([]byte("v1"), false), "", ErrVersion},
		{"secure header", body(secured("v7\n"), false), "", ErrVersion},
		{"secure header in eight KiB", func(b []byte) {
			put(b, entryAt(1)+20, 2)
			put(b, entryAt(2)+16, 3)
			table(b)
			copy(b[blk:], secured("v7\n"))
		}, "v7", nil},
		{"with check bytes", body([]byte("v8\n"), true), "v8", nil},
		{"longest with check bytes", body([]byte(long+"\n"), true), long, nil},
		{"a check bit wrong", func(b []byte) { versionAt(b, []byte("v8\n"), true); b[blk+8] ^= 1 }, "v8", nil},
		{"a data bit wrong", func(b []byte) { versionAt(b, []byte("v8\n"), true); b[blk] ^= 1 }, "v8", nil},
		{"two data bits wrong", func(b []byte) { versionAt(b, []byte("v8\n"), true); b[blk] ^= 3 }, "", ErrECC},
		{"flagged but plain", func(b []byte) { binary.BigEndian.PutUint16(b[entryAt(1)+62:], 0x8000); table(b) }, "", ErrECC},
	}
}

func TestRead(t *testing.T) {
	t.Run("T-EMUC-104", readChips)
}

func readChips(t *testing.T) {
	t.Run("no further than the bounds", readBounds)
	t.Run("one wrong bit is put right and two are not", correctBits)
	for _, c := range readCases() {
		t.Run(c.name, func(t *testing.T) {
			b := built(t)
			c.mutate(b)
			got, err := Read(&mem{b: b}, int64(len(b)))
			if got != c.want || !errors.Is(err, c.err) {
				t.Errorf("Read = %q, %v, want %q, %v", got, err, c.want, c.err)
			}
		})
	}
	if _, err := Read(&mem{b: []byte("PART")}, 4); !errors.Is(err, ErrNoTable) {
		t.Errorf("a chip shorter than a header = %v", err)
	}
	if _, err := Read(broken{}, chipLen); !errors.Is(err, ErrRead) {
		t.Errorf("a chip that cannot be read = %v", err)
	}
	b := built(t)
	if _, err := Read(&mem{b: b[:blk]}, chipLen); !errors.Is(err, ErrRead) {
		t.Errorf("a chip shorter than it was said to be = %v", err)
	}
}

// correctBits holds that each wrong bit of a group of data and its check byte is put right, and no two are taken for one.
func correctBits(t *testing.T) {
	data, _ := hex.DecodeString("0123456789abcdef")
	whole := append(bytes.Clone(data), eccByte(data))
	flipped := func(bits ...int) []byte {
		g := bytes.Clone(whole)
		for _, i := range bits {
			g[i/8] ^= 1 << (i % 8)
		}
		return g
	}
	for i := range 72 {
		if g := flipped(i); !correct(g) || !bytes.Equal(g[:8], whole[:8]) {
			t.Errorf("bit %d wrong gives %x", i, g)
		}
		for j := range i {
			if g := flipped(i, j); correct(g) {
				t.Errorf("bits %d and %d wrong were taken, as %x", i, j, g)
			}
		}
	}
}

// readBounds holds that a table and a version partition as large as they may claim to be are read no further than the
// bounds.
func readBounds(t *testing.T) {
	const size = 1 << 20
	m := &mem{b: bytes.Repeat([]byte{0xff}, size)}
	if err := Write(m, size, version); err != nil {
		t.Fatal(err)
	}
	b := m.b
	put(b, 8, 100)             // a table of 100 blocks
	put(b, entryAt(0)+20, 100) //
	put(b, entryAt(1)+16, 100) // then a version partition of 100
	put(b, entryAt(1)+20, 100)
	sum(b, 0, 48)
	for i := range 3 {
		sum(b, entryAt(i), 128)
	}
	backup(b, size)
	copy(b[100*blk:], bytes.Repeat([]byte("v"), 100*blk))
	if _, err := Read(m, size); !errors.Is(err, ErrVersion) {
		t.Fatalf("Read = %v", err)
	}
	if most := 2*(48+48+3*128) + 64<<10; m.read > most {
		t.Errorf("%d bytes were read, more than %d", m.read, most)
	}
}

func FuzzRead(f *testing.F) {
	for _, c := range readCases() {
		b := built(f)
		c.mutate(b)
		f.Add(b, false)
		f.Add(b, true)
	}
	f.Fuzz(func(t *testing.T, b []byte, fix bool) {
		if len(b) > 1<<20 {
			return
		}
		if fix && len(b) >= entryAt(3) {
			sum(b, 0, 48)
			for i := range 3 {
				sum(b, entryAt(i), 128)
			}
			if len(b) >= chipLen {
				sum(b, len(b)-blk, 48)
				for i := range 3 {
					sum(b, len(b)-blk+entryAt(i), 128)
				}
			}
		}
		m := &mem{b: b}
		v, err := Read(m, int64(len(b)))
		if (err == nil) != (v != "") || err == nil && (len(v) > 128 || strings.ContainsFunc(v, func(r rune) bool {
			return r < 0x20 || r > 0x7e
		})) {
			t.Errorf("Read = %q, %v", v, err)
		}
		if m.read > 2*(48+48+256*128)+72<<10 {
			t.Errorf("%d bytes were read", m.read)
		}
	})
}

func FuzzWrite(f *testing.F) {
	for _, v := range []string{version, "", strings.Repeat("v", 129), "a\nb", "v1"} {
		f.Add(v, uint16(4))
		f.Add(v, uint16(2))
	}
	f.Fuzz(func(t *testing.T, v string, blocks uint16) {
		size := int64(blocks%64) * blk
		m := &mem{b: bytes.Repeat([]byte{0xff}, int(size))}
		if err := Write(m, size, v); err != nil {
			if !errors.Is(err, ErrVersion) && !errors.Is(err, ErrSize) {
				t.Errorf("Write = %v", err)
			}
			return
		}
		if got, err := Read(m, size); got != v || err != nil {
			t.Errorf("Read = %q, %v, after Write of %q", got, err, v)
		}
	})
}
