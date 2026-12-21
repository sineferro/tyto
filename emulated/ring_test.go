// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"testing"
)

func TestRing(t *testing.T) {
	if got := (&ring{}).text(); len(got) != 0 {
		t.Errorf("a ring with no writes holds %d bytes", len(got))
	}
	for _, c := range []struct {
		name   string
		writes []int
	}{
		{"a write of nothing", []int{0}},
		{"writes that do not fill it", []int{10, 20}},
		{"one that fills it exactly", []int{ringSize}},
		{"one larger than it", []int{3 * ringSize}},
		{"the first one just larger than it", []int{ringSize + 5}},
		{"one that spans the boundary of filling", []int{ringSize - 10, 30}},
		{"one that wraps after a fill", []int{ringSize, 7, 40 << 10, 40 << 10}},
		{"a large one after a part fill", []int{100, 2 * ringSize, 7}},
		{"a large one after a wrap, then a small", []int{ringSize + 9, 3, 2 * ringSize, 3, 11}},
		{"a fill, a fill and a byte", []int{ringSize, ringSize, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var r ring
			var all []byte
			for _, n := range c.writes {
				b := make([]byte, n)
				for i := range b {
					b[i] = byte((len(all) + i) % 251) // a period no ring size divides, so a rotation shows
				}
				if got, err := r.Write(b); got != n || err != nil {
					t.Fatalf("Write of %d = %d, %v", n, got, err)
				}
				all = append(all, b...)
				if want := all[max(0, len(all)-ringSize):]; !bytes.Equal(r.text(), want) {
					t.Fatalf("after %d bytes the ring is not the newest %d", len(all), len(want))
				}
			}
		})
	}
}
