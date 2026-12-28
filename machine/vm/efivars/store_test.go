// SPDX-License-Identifier: BSD-3-Clause

package efivars_test

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// recorded are stores that two firmwares left after three boots of a guest, the one built with the program and a
// distribution's.
func recorded(t testing.TB) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range []string{"qemu", "distribution"} {
		f, err := os.Open(filepath.Join("testdata", name+".fd.gz"))
		must(t, err)
		zr, err := gzip.NewReader(f)
		must(t, err)
		b, err := io.ReadAll(zr)
		must(t, err)
		f.Close()
		out[name] = b
	}
	return out
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var otherGUID = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}

// standing are the variables of img that stand, each as all of its bytes, but those of the boot namespace named.
func standing(img []byte, but ...string) []string {
	var out []string
	for _, v := range qemutest.ReadNVRAM(img) {
		if v.State == qemutest.NVLive && (v.GUID != qemutest.GlobalGUID || !slices.Contains(but, v.Name)) {
			out = append(out, string(v.Raw))
		}
	}
	return out
}

// around is what of img is not its variables: the headers before them and the firmware's work area after.
func around(img []byte) string {
	return string(img[:qemutest.NVFirst]) + string(img[qemutest.NVAreaEnd(img):])
}

// erased says whether img holds nothing behind its last variable.
func erased(img []byte) bool {
	at := qemutest.NVFirst
	for _, v := range qemutest.ReadNVRAM(img) {
		at = (at + len(v.Raw) + 3) &^ 3
	}
	return len(bytes.Trim(img[at:qemutest.NVAreaEnd(img)], "\xff")) == 0
}

func TestStore(t *testing.T) {
	t.Run("T-HOST-040", func(t *testing.T) {
		for name, img := range recorded(t) {
			t.Run("a store of the firmware "+name+" is read, changed and written with the rest as it was", func(t *testing.T) {
				was := slices.Clone(img)
				s, err := efivars.Open(img)
				must(t, err)
				want := qemutest.Numbers(qemutest.NVStanding(img, "BootOrder"))
				if got := s.Order(); !slices.Equal(got, want) || len(got) < 8 {
					t.Errorf("the order reads %v, want %v", got, want)
				}
				s.Set(efivars.Global, "BootNext", 7, []byte{3, 0})
				s.SetOrder([]uint16{2, 1})
				s.Delete(efivars.Global, "Boot0000")
				out, err := s.Bytes()
				must(t, err)
				changed := []string{"BootNext", "BootOrder", "Boot0000"}
				if got, want := standing(out, changed...), standing(was, changed...); len(want) < 10 || !slices.Equal(got, want) {
					t.Errorf("%d other variables stand of %d, or not the same bytes", len(got), len(want))
				}
				if around(out) != around(was) || !erased(out) || len(out) != len(was) {
					t.Error("something that is no variable changed")
				}
				if next := qemutest.NVStanding(out, "BootNext"); !bytes.Equal(next, []byte{3, 0}) {
					t.Errorf("BootNext is % x", next)
				}
				if order := qemutest.NVStanding(out, "BootOrder"); !bytes.Equal(order, qemutest.NVOrder(2, 1)) {
					t.Errorf("BootOrder is % x", order)
				}
				if qemutest.NVStanding(out, "Boot0000") != nil {
					t.Error("an entry that was deleted stands")
				}
				if !bytes.Equal(img, was) {
					t.Error("the image that was opened changed")
				}
				again, err := efivars.Open(out)
				must(t, err)
				if b, err := again.Bytes(); err != nil || !bytes.Equal(b, out) {
					t.Errorf("what was written reads back as another store: %v", err)
				}
			})
		}
		t.Run("a store at the start of a flash larger than its volume is the volume's", func(t *testing.T) {
			img := qemutest.NVRAM(qemutest.Global("Timeout", []byte{5, 0}))
			s, err := efivars.Open(append(slices.Clone(img), 1, 2, 3))
			must(t, err)
			if out, err := s.Bytes(); err != nil || !bytes.Equal(out, img) {
				t.Errorf("another volume is written: %v", err)
			}
		})
		t.Run("a store is no store", func(t *testing.T) {
			good := qemutest.NVRAM(qemutest.Global("Timeout", []byte{0, 0}))
			edit := func(f func(b []byte)) []byte {
				b := slices.Clone(good)
				f(b)
				return b
			}
			// work is a store with a pending write, its work area changed.
			work := func(f func(b []byte)) []byte {
				b := qemutest.NVPending(good, false)
				f(b[qemutest.NVWork:])
				return b
			}
			le := binary.LittleEndian
			var many, dead []qemutest.NVVar
			for i := range 2049 {
				many = append(many, qemutest.Global(fmt.Sprintf("V%04X", i), nil))
				dead = append(dead, qemutest.NVVar{State: qemutest.NVDeleted, Name: "x"})
			}
			for name, c := range map[string]struct {
				img  []byte
				want error
			}{
				"empty":                    {nil, efivars.ErrMalformed},
				"cut in its header":        {good[:0x50], efivars.ErrMalformed},
				"cut in its variables":     {good[:0x20000], efivars.ErrMalformed},
				"cut in its work area":     {good[:0x41010], efivars.ErrMalformed},
				"shorter than a volume":    {edit(func(b []byte) { le.PutUint64(b[0x20:], 0x30) }), efivars.ErrMalformed},
				"a volume larger than any": {edit(func(b []byte) { le.PutUint64(b[0x20:], 5<<20) }), efivars.ErrMalformed},
				"no volume":                {edit(func(b []byte) { b[0x28] = 'x' }), efivars.ErrMalformed},
				"a volume of another use":  {edit(func(b []byte) { b[0x10]++; qemutest.NVSum(b) }), efivars.ErrMalformed},
				"a volume's bad checksum":  {edit(func(b []byte) { b[0x3c]++ }), efivars.ErrMalformed},
				"a header past the end": {edit(func(b []byte) {
					le.PutUint16(b[0x30:], 0xfff0)
					qemutest.NVSum(b)
				}), efivars.ErrMalformed},
				"a layout not signed":     {edit(func(b []byte) { copy(b[0x48:], unsigned) }), efivars.ErrLayout},
				"a store past the volume": {edit(func(b []byte) { le.PutUint32(b[0x58:], 0xffffffff) }), efivars.ErrMalformed},
				"a store of no size":      {edit(func(b []byte) { le.PutUint32(b[0x58:], 4) }), efivars.ErrMalformed},
				"not formatted":           {edit(func(b []byte) { b[0x5c] = 0xff }), efivars.ErrUnhealthy},
				"not healthy":             {edit(func(b []byte) { b[0x5d] = 0xfc }), efivars.ErrUnhealthy},
				"a name past the store":   {edit(func(b []byte) { le.PutUint32(b[0x64+36:], 0x3fff0) }), efivars.ErrMalformed},
				"data past the store":     {edit(func(b []byte) { le.PutUint32(b[0x64+40:], 0x7fffffff) }), efivars.ErrMalformed},
				"sizes that overflow": {edit(func(b []byte) {
					le.PutUint32(b[0x64+36:], 0xfffffffe)
					le.PutUint32(b[0x64+40:], 0xfffffffe)
				}), efivars.ErrMalformed},
				"a name with no end":   {edit(func(b []byte) { le.PutUint16(b[0x64+60+14:], 'x') }), efivars.ErrMalformed},
				"a name of odd bytes":  {edit(func(b []byte) { le.PutUint32(b[0x64+36:], 15) }), efivars.ErrMalformed},
				"a name too long":      {qemutest.NVRAM(qemutest.Global(strings.Repeat("n", 2000), nil)), efivars.ErrMalformed},
				"as many as may stand": {qemutest.NVRAM(append(dead[:1000:1000], many[:2048]...)...), nil},
				"one more":             {qemutest.NVRAM(many...), efivars.ErrMalformed},
				"longer than any, as it says itself": {func() []byte {
					b := append(slices.Clone(good), make([]byte, 4<<20+0x1000-len(good))...)
					le.PutUint64(b[0x20:], uint64(len(b)))
					qemutest.NVSum(b)
					return b
				}(), efivars.ErrMalformed},
				"a volume of no blocks": {edit(func(b []byte) {
					le.PutUint32(b[0x3c:], 0)
					qemutest.NVSum(b)
				}), efivars.ErrMalformed},
				"data a byte past the store": {edit(func(b []byte) {
					le.PutUint32(b[0x64+40:], qemutest.NVEnd-qemutest.NVFirst-60-16+1) //nolint:gosec // of the test's own
				}), efivars.ErrMalformed},
				"a write pending":                {qemutest.NVPending(good, false), efivars.ErrPending},
				"a write that was only prepared": {work(func(b []byte) { b[32] = 0xfe }), nil},
				"a queue past the volume":        {work(func(b []byte) { le.PutUint64(b[24:], 1<<40) }), efivars.ErrPending},
				"a write of records without end": {work(func(b []byte) { le.PutUint64(b[64:], 1<<64-40) }), efivars.ErrPending},
				"a write of more than the queue": {work(func(b []byte) { le.PutUint64(b[56:], 1000) }), efivars.ErrPending},
				"a write after one that was done": {work(func(b []byte) {
					copy(b[32+80:], b[32:])
					b[32], b[72] = 0xf8, 0xf9
				}), efivars.ErrPending},
				"a write that was done": {qemutest.NVPending(good, true), nil},
			} {
				if s, err := efivars.Open(c.img); !errors.Is(err, c.want) || (s == nil) != (c.want != nil) {
					t.Errorf("%s: %v, want %v", name, err, c.want)
				}
			}
		})
		t.Run("a store that is full takes no more, and one that a change fits takes it", func(t *testing.T) {
			room := qemutest.NVEnd - qemutest.NVFirst
			img := qemutest.NVRAM(qemutest.NVVar{GUID: otherGUID, Name: "big", Data: make([]byte, room-60-8-200)})
			s, err := efivars.Open(img)
			must(t, err)
			s.Set(efivars.Global, "Boot0001", 7, make([]byte, 200-60-18))
			if _, err := s.Bytes(); err != nil {
				t.Fatalf("one that fits to the byte: %v", err)
			}
			s.Set(efivars.Global, "Boot0001", 7, make([]byte, 200-60-18+1))
			if b, err := s.Bytes(); !errors.Is(err, efivars.ErrFull) || b != nil {
				t.Errorf("one byte more: %d bytes, %v", len(b), err)
			}
		})
	})
	t.Run("what is not alive makes room, and what firmware would still find is kept", func(t *testing.T) {
		signed := qemutest.NVVar{Attrs: 0x27, GUID: otherGUID, Name: "db", Data: []byte("keys"),
			Extra: bytes.Repeat([]byte{9}, 28)}
		lone := qemutest.Global("Lang", []byte("eng"))
		lone.State = qemutest.NVReplaced
		replaced, dead := qemutest.Global("Timeout", []byte{1}), qemutest.Global("Key0000", []byte{1})
		held := qemutest.Global("Key0001", []byte{2})
		replaced.State, dead.State, held.State = qemutest.NVReplaced, qemutest.NVDeleted, qemutest.NVHeld
		img := qemutest.NVRAM(dead, replaced, signed, lone, qemutest.Global("Timeout", []byte{2}), held)
		s, err := efivars.Open(img)
		must(t, err)
		if got, ok := s.Get(efivars.Global, "Timeout"); !ok || !bytes.Equal(got, []byte{2}) {
			t.Errorf("Timeout is % x, %v", got, ok)
		}
		for _, name := range []string{"Key0000", "Key0001", "db"} {
			if got, ok := s.Get(efivars.Global, name); ok {
				t.Errorf("%s of the boot namespace is % x", name, got)
			}
		}
		out, err := s.Bytes()
		must(t, err)
		var names []string
		for _, v := range qemutest.ReadNVRAM(out) {
			names = append(names, v.Name)
			if v.Name == "db" && !bytes.Equal(v.Raw, qemutest.ReadNVRAM(img)[2].Raw) {
				t.Error("a signed variable changed")
			}
		}
		if !slices.Equal(names, []string{"db", "Lang", "Timeout"}) {
			t.Errorf("the store holds %q", names)
		}
	})
	t.Run("a variable whose header was never finished has no size, and the next one stands", func(t *testing.T) {
		img := qemutest.NVRAM(qemutest.Global("Timeout", []byte{2, 0}), qemutest.Global("Lang", []byte("eng")))
		lang := slices.Clone(qemutest.ReadNVRAM(img)[1].Raw)
		at := qemutest.NVFirst + (60+16+2+3)&^3
		for i := range 60 {
			img[at+i] = 0xff
		}
		copy(img[at:], []byte{0xaa, 0x55})
		copy(img[at+60:], lang)
		s, err := efivars.Open(img)
		must(t, err)
		out, err := s.Bytes()
		must(t, err)
		got := qemutest.ReadNVRAM(out)
		if len(got) != 2 || got[0].Name != "Timeout" || !bytes.Equal(got[1].Raw, lang) || !erased(out) {
			t.Errorf("the store holds %+v", got)
		}
	})
	t.Run("a variable that is replaced keeps its place and its namesake elsewhere, and takes new attributes", func(t *testing.T) {
		theirs := qemutest.NVVar{Attrs: 3, GUID: otherGUID, Name: "BootNext", Data: []byte("theirs")}
		last := qemutest.Global("Lang", []byte("eng"))
		s, err := efivars.Open(qemutest.NVRAM(theirs, qemutest.Global("BootNext", []byte{1, 0}), last))
		must(t, err)
		s.Set(efivars.Global, "BootNext", 3, []byte{2, 0})
		out, err := s.Bytes()
		must(t, err)
		got := qemutest.ReadNVRAM(out)
		if len(got) != 3 || string(got[0].Data) != "theirs" || got[1].Attrs != 3 || !bytes.Equal(got[1].Data, []byte{2, 0}) {
			t.Errorf("the store holds %+v", got)
		}
	})
}

// unsigned is the id of the layout whose variables have no place for a signature.
var unsigned = []byte{0x16, 0x36, 0xcf, 0xdd, 0x75, 0x32, 0x64, 0x41, 0x98, 0xb6, 0xfe, 0x85, 0x70, 0x7f, 0xfe, 0x7d}

func TestOptions(t *testing.T) {
	disk := qemutest.DiskPath(0x11, 0, 0)
	t.Run("the entries of a store are those whose names and data are ones", func(t *testing.T) {
		long := qemutest.LoadOption("cut", disk)
		img := qemutest.NVRAM(
			qemutest.Global("Boot000A", qemutest.LoadOption("a disk", disk, 'd', 'a')),
			qemutest.Global("BootOrder", qemutest.NVOrder(10)),
			qemutest.Global("Boot000b", qemutest.LoadOption("lower case", disk)),
			qemutest.Global("Boot00010", qemutest.LoadOption("long", disk)),
			qemutest.Global("BootXXXX", qemutest.LoadOption("no number", disk)), qemutest.Global("Boot0003", long[:len(long)-1]),
			qemutest.NVVar{Attrs: 7, GUID: otherGUID, Name: "Boot0004", Data: qemutest.LoadOption("another's", disk)},
			qemutest.Global("BootFFFF", qemutest.LoadOption("", qemutest.OSPath())))
		s, err := efivars.Open(img)
		must(t, err)
		got := s.Options()
		if len(got) != 2 || got[0].Number != 0x000a || got[0].Title != "a disk" || got[0].Attributes != 1 ||
			!bytes.Equal(got[0].Path, disk) || string(got[0].Data) != "da" || got[1].Number != 0xffff ||
			!bytes.Equal(got[1].Path, qemutest.OSPath()) {
			t.Errorf("the entries are %+v", got)
		}
	})
	t.Run("an entry is written as a firmware writes one", func(t *testing.T) {
		o := efivars.Option{Attributes: 1, Title: "a disk", Path: disk, Data: []byte("da")}
		if got := o.Bytes(); !bytes.Equal(got, qemutest.LoadOption("a disk", disk, 'd', 'a')) {
			t.Errorf("written % x", got)
		}
	})
	t.Run("what is no entry is refused", func(t *testing.T) {
		good := qemutest.LoadOption("a", disk)
		for name, b := range map[string][]byte{
			"empty": nil, "cut before its title": good[:6], "a title with no end": good[:8], "a path cut": good[:len(good)-1],
			"a title too long": qemutest.LoadOption(strings.Repeat("t", 513), disk),
		} {
			if o, err := efivars.ParseOption(b); !errors.Is(err, efivars.ErrMalformed) {
				t.Errorf("%s: %+v, %v", name, o, err)
			}
		}
	})
	t.Run("an order of an odd number of bytes is read as far as it goes", func(t *testing.T) {
		s, err := efivars.Open(qemutest.NVRAM(qemutest.Global("BootOrder", []byte{1, 0, 2, 0, 3})))
		must(t, err)
		if got := s.Order(); !slices.Equal(got, []uint16{1, 2}) {
			t.Errorf("the order is %v", got)
		}
	})
}

func TestPath(t *testing.T) {
	t.Run("a path is its nodes to the end", func(t *testing.T) {
		got, err := efivars.Path(qemutest.DiskPath(0x12, 3, 7)).Nodes()
		must(t, err)
		if len(got) != 3 || got[0].Type != 2 || got[0].Sub != 1 || got[1].Type != 1 || got[1].Sub != 1 ||
			!bytes.Equal(got[1].Data, []byte{3, 0x12}) || got[2].Type != 3 || got[2].Sub != 23 || len(got[2].Data) != 12 {
			t.Errorf("the nodes are %+v", got)
		}
	})
	t.Run("nodes make the path they came of", func(t *testing.T) {
		want := qemutest.HTTPPath(0x10, [6]byte{2, 0, 0, 0, 0, 1})
		nodes, err := efivars.Path(want).Nodes()
		must(t, err)
		if got := efivars.PathOf(nodes...); !bytes.Equal(got, want) {
			t.Errorf("made % x", got)
		}
	})
	t.Run("what is no path is refused", func(t *testing.T) {
		disk := qemutest.DiskPath(0x11, 0, 0)
		end := []byte{0x7f, 0xff, 4, 0}
		for name, b := range map[string][]byte{
			"empty": nil, "no end": disk[:len(disk)-4], "a node cut": disk[:len(disk)-5],
			"a node of no length":   {1, 1, 0, 0, 0x7f, 0xff, 4, 0},
			"a node of three bytes": {1, 1, 3, 0x7f, 0xff, 4, 0}, "two paths in one": append([]byte{0x7f, 1, 4, 0}, end...),
			"something behind its end": append(slices.Clone(disk), 1),
			"more nodes than any":      append(bytes.Repeat([]byte{1, 1, 4, 0}, 100), end...),
		} {
			if nodes, err := efivars.Path(b).Nodes(); !errors.Is(err, efivars.ErrMalformed) {
				t.Errorf("%s: %+v, %v", name, nodes, err)
			}
		}
	})
}
