// SPDX-License-Identifier: BSD-3-Clause

package draw_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"testing"

	"github.com/sineferro/tyto/internal/draw"
)

// The draw is keyed by the seed over the words joined by a zero byte, as the protocol fault table has always drawn.
func TestUnitIsTheKeyedDraw(t *testing.T) {
	h := hmac.New(sha256.New, []byte("seed"))
	h.Write([]byte("fault-draw\x003\x007"))
	want := float64(binary.BigEndian.Uint64(h.Sum(nil))>>11) / (1 << 53)
	if got := draw.Unit([]byte("seed"), "fault-draw", "3", "7"); got != want {
		t.Errorf("Unit = %v, want %v", got, want)
	}
}

func TestUnit(t *testing.T) {
	if draw.Unit([]byte("s"), "a", "b") != draw.Unit([]byte("s"), "a", "b") {
		t.Error("one seed and words drew two numbers")
	}
	for name, other := range map[string]float64{"seed": draw.Unit([]byte("t"), "a", "b"), "word": draw.Unit([]byte("s"), "a",
		"c"),
		"split": draw.Unit([]byte("s"), "ab"), "order": draw.Unit([]byte("s"), "b", "a")} {
		if other == draw.Unit([]byte("s"), "a", "b") {
			t.Errorf("a changed %s drew the same number", name)
		}
	}
	var sum float64
	for i := range 2000 {
		u := draw.Unit([]byte("s"), "n", string(rune('a'+i%26)), string(rune('A'+i/26)))
		if u < 0 || u >= 1 || math.IsNaN(u) {
			t.Fatalf("draw %d = %v, outside [0, 1)", i, u)
		}
		sum += u
	}
	if mean := sum / 2000; mean < 0.45 || mean > 0.55 {
		t.Errorf("mean %v of 2000 draws, want it near a half", mean)
	}
}
