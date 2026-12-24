// SPDX-License-Identifier: BSD-3-Clause

package efivars_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

func known(err error) bool {
	return errors.Is(err, efivars.ErrMalformed) || errors.Is(err, efivars.ErrLayout) || errors.Is(err, efivars.ErrUnhealthy) ||
		errors.Is(err, efivars.ErrPending)
}

// laid is an image whose variables' area begins with b and whose queue of the firmware's writes begins with queue, which
// spares the fuzzer the half megabyte of it that says nothing.
func laid(b, queue []byte) []byte {
	img := qemutest.NVRAM()
	copy(img[qemutest.NVFirst:qemutest.NVEnd], b)
	copy(img[qemutest.NVWork:], queue)
	return img
}

// used is what of img the two arguments of laid hold.
func used(img []byte) (vars, queue []byte) {
	end := qemutest.NVEnd
	for end > qemutest.NVFirst && img[end-1] == 0xff {
		end--
	}
	return img[qemutest.NVFirst:end], img[qemutest.NVWork : qemutest.NVWork+0x80]
}

// seeds are stores of the table's cases and the recorded ones.
func seeds(f *testing.F) [][]byte {
	dead := qemutest.Global("Key0000", []byte{1})
	dead.State = qemutest.NVDeleted
	twin := qemutest.Global("Timeout", []byte{1})
	twin.State = qemutest.NVReplaced
	small := qemutest.NVRAM(dead, twin, qemutest.Global("Timeout", []byte{2}), qemutest.Global("BootOrder",
		qemutest.NVOrder(1, 2)),
		qemutest.Global("Boot0001", qemutest.LoadOption("a disk", qemutest.DiskPath(0x11, 0, 0))),
		qemutest.Global("Boot0002", qemutest.LoadOption("an OS", qemutest.OSPath(), 1, 2)))
	out := [][]byte{small, qemutest.NVPending(small, false), qemutest.NVPending(small, true), qemutest.NVRAM()}
	for _, img := range recorded(f) {
		out = append(out, img)
	}
	return out
}

// Any image of a firmware's volume is a store or one of the package's errors, and a store that nothing changed writes one
// that reads the same and is written the same.
func FuzzOpen(f *testing.F) {
	for _, img := range seeds(f) {
		head := slices.Clone(img[:qemutest.NVFirst])
		vars, queue := used(img)
		f.Add(head, vars, queue, 0)
	}
	f.Add([]byte{}, []byte{}, []byte{}, 1000)
	f.Fuzz(func(t *testing.T, head, vars, queue []byte, cut int) {
		img := laid(vars, queue)
		copy(img[:qemutest.NVFirst], head)
		if len(head) >= 0x48 {
			qemutest.NVSum(img)
		}
		if cut > 0 {
			img = img[:len(img)-min(cut, len(img))]
		}
		s, err := efivars.Open(img)
		if err != nil {
			if !known(err) || s != nil {
				t.Fatalf("Open: %v", err)
			}
			return
		}
		s.Options()
		out, err := s.Bytes()
		if err != nil {
			t.Fatalf("a store as it was has no room: %v", err)
		}
		again, err := efivars.Open(out)
		if err != nil {
			t.Fatalf("what was written is no store: %v", err)
		}
		if b, err := again.Bytes(); err != nil || !bytes.Equal(b, out) {
			t.Fatalf("written again it is another: %v", err)
		}
	})
}

func FuzzOption(f *testing.F) {
	f.Add(qemutest.LoadOption("a disk", qemutest.DiskPath(0x11, 0, 0), 1))
	f.Add(qemutest.LoadOption("", qemutest.OSPath()))
	f.Add(qemutest.LoadOption("cut", qemutest.FilePath(true))[:20])
	f.Add([]byte{1, 0, 0, 0, 0xff, 0xff, 0, 0xd8, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		o, err := efivars.ParseOption(b)
		if err != nil {
			if !known(err) {
				t.Fatalf("ParseOption: %v", err)
			}
			return
		}
		again, err := efivars.ParseOption(o.Bytes())
		if err != nil || again.Title != o.Title || again.Attributes != o.Attributes || !bytes.Equal(again.Path, o.Path) ||
			!bytes.Equal(again.Data, o.Data) {
			t.Fatalf("%+v was written as %+v, %v", o, again, err)
		}
	})
}

func FuzzPath(f *testing.F) {
	mac := [6]byte{2, 0, 0, 0, 0, 1}
	for _, p := range [][]byte{qemutest.DiskPath(0x11, 7, 1), qemutest.PXEPath(0x10, mac), qemutest.PXE6Path(0x10, mac),
		qemutest.HTTPPath(0x10, mac), qemutest.USBPath(0x1d), qemutest.FilePath(true), qemutest.OSPath(),
		{1, 1, 0, 0}, {0x7f, 1, 4, 0}} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		nodes, err := efivars.Path(b).Nodes()
		if err != nil {
			if !known(err) {
				t.Fatalf("Nodes: %v", err)
			}
			return
		}
		if got := efivars.PathOf(nodes...); !bytes.Equal(got, b) {
			t.Fatalf("% x was made of the nodes of % x", got, b)
		}
	})
}

// What was not asked to change stays, byte for byte, whatever else the store holds and however little room it has.
func FuzzWriteThenRead(f *testing.F) {
	for _, img := range seeds(f) {
		vars, _ := used(img)
		f.Add(vars, uint16(0x1000), uint16(3), []byte{1, 0, 2, 0}, "Boot0001")
		f.Add(vars, uint16(0), uint16(3), []byte{1, 0, 2, 0}, "none")
	}
	whole := qemutest.NVRAM()
	f.Fuzz(func(t *testing.T, vars []byte, room, next uint16, order []byte, gone string) {
		img := qemutest.NVWithin(whole, len(vars)+int(room))
		copy(img[qemutest.NVFirst:qemutest.NVAreaEnd(img)], vars)
		s, err := efivars.Open(img)
		if err != nil {
			return
		}
		still, err := s.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		s.Set(efivars.Global, "BootNext", 7, qemutest.NVOrder(next))
		s.SetOrder(qemutest.Numbers(order))
		s.Delete(efivars.Global, gone)
		out, err := s.Bytes()
		if err != nil {
			if !errors.Is(err, efivars.ErrFull) {
				t.Fatal(err)
			}
			return
		}
		rest := func(img []byte) []string {
			var all []string
			for _, v := range qemutest.ReadNVRAM(img) {
				if v.GUID != qemutest.GlobalGUID || v.Name != "BootNext" && v.Name != "BootOrder" && v.Name != gone {
					all = append(all, string(v.Raw))
				}
			}
			return all
		}
		if !slices.Equal(rest(out), rest(still)) {
			t.Fatal("a variable that was not asked to change did")
		}
		if around(out) != around(img) || !erased(out) {
			t.Fatal("something that is no variable changed")
		}
		if got := qemutest.NVStanding(out, "BootNext"); gone != "BootNext" && !bytes.Equal(got, qemutest.NVOrder(next)) {
			t.Fatalf("BootNext is % x", got)
		}
		again, err := efivars.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		if gone != "BootOrder" && !slices.Equal(again.Order(), qemutest.Numbers(order)) {
			t.Fatalf("the order is %v", again.Order())
		}
	})
}
