// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"encoding/binary"
	"runtime"
	"testing"
)

// against adds each of ns to a set and to a map, and fails at the first answer where they differ.
func against(t *testing.T, ns []int) *seqs {
	t.Helper()
	var s seqs
	want := map[int]bool{}
	for i, n := range ns {
		if got := s.has(n); got != want[n] {
			t.Fatalf("step %d: has(%d) = %v, want %v", i, n, got, want[n])
		}
		if got := s.add(n); got != !want[n] {
			t.Fatalf("step %d: add(%d) = %v, want %v", i, n, got, !want[n])
		}
		want[n] = true
		if !s.has(n) {
			t.Fatalf("step %d: %d added and not held", i, n)
		}
	}
	for n := range want {
		if !s.has(n) || s.add(n) {
			t.Fatalf("%d added and then not held", n)
		}
	}
	return &s
}

func TestSeqs(t *testing.T) {
	t.Run("every order holds what was added and nothing else; a repeat is refused", func(t *testing.T) {
		var ns []int
		for i := 1; i <= 300; i++ {
			ns = append(ns, 2*i)
		}
		for i := 300; i >= 1; i-- {
			ns = append(ns, 2*i-1, 2*i)
		}
		for i := 900; i > 600; i -= 3 {
			ns = append(ns, i, i-2, i+1)
		}
		s := against(t, ns)
		for _, n := range []int{0, -1, 902, 903, 1 << 40} {
			if s.has(n) {
				t.Errorf("%d held, never added", n)
			}
		}
	})
	t.Run("numbers nearly in order cost the set no memory per number", func(t *testing.T) {
		var s seqs
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := 1; i <= 1_000_000; i += 2 {
			s.add(i + 1)
			s.add(i)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if grew := int64(after.HeapInuse) - int64(before.HeapInuse); grew > 1536<<10 {
			t.Errorf("the set's heap grew %d KiB over a million numbers", grew>>10)
		}
		if !s.has(1_000_000) || s.has(1_000_001) {
			t.Error("the set does not hold 1..1000000 alone")
		}
	})
	// At this size the work of a sorted insert per number is quadratic, hours of copying, against a fraction of a
	// second for a set whose cost per number does not grow with the set.
	t.Run("numbers descending, then each gap filled from the bottom, do not cost a copy of the set each", func(t *testing.T) {
		const n = 1 << 20
		var s seqs
		for i := n; i >= 1; i-- {
			if !s.add(2 * i) {
				t.Fatalf("add(%d) refused", 2*i)
			}
		}
		for i := 1; i <= n; i++ {
			if !s.add(2*i - 1) {
				t.Fatalf("add(%d) refused", 2*i-1)
			}
		}
		if s.add(n) || !s.has(2*n) || s.has(2*n+1) {
			t.Error("the set does not hold 1..2n alone")
		}
	})
}

// FuzzSeqs holds the set to a map over any order of numbers, repeats among them.
func FuzzSeqs(f *testing.F) {
	enc := func(ns ...int) []byte {
		var b []byte
		for _, n := range ns {
			b = binary.BigEndian.AppendUint16(b, uint16(n))
		}
		return b
	}
	f.Add(enc(5, 4, 3, 2, 1))
	f.Add(enc(2, 4, 6, 1, 3, 5, 5))
	f.Add(enc(1, 2, 3, 10, 9, 11, 7, 8))
	f.Fuzz(func(t *testing.T, b []byte) {
		var ns []int
		for len(b) >= 2 {
			ns = append(ns, int(binary.BigEndian.Uint16(b)))
			b = b[2:]
		}
		against(t, ns)
	})
}
