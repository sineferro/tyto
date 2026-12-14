// SPDX-License-Identifier: BSD-3-Clause

package signal

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
)

// rounded is v, in millionths, written as a BMC prints a reading: rounded half away from zero to scale decimals, by
// the digits of its decimal text, and with no sign when every digit printed is zero.
func rounded(v int64, scale int) string {
	neg := v < 0
	digits := strconv.FormatInt(v, 10)
	digits = strings.TrimPrefix(digits, "-")
	digits = strings.Repeat("0", max(0, 7-len(digits))) + digits
	whole, frac := digits[:len(digits)-6], digits[len(digits)-6:]
	kept := []byte(whole + frac[:scale])
	if scale < 6 && frac[scale] >= '5' {
		i := len(kept) - 1
		for ; i >= 0 && kept[i] == '9'; i-- {
			kept[i] = '0'
		}
		if i < 0 {
			kept = append([]byte{'1'}, kept...)
		} else {
			kept[i]++
		}
	}
	s := string(kept[:len(kept)-scale])
	if scale > 0 {
		s += "." + string(kept[len(kept)-scale:])
	}
	if neg && strings.Trim(string(kept), "0") != "" {
		s = "-" + s
	}
	return s
}

func TestFormat(t *testing.T) {
	for _, c := range []struct {
		v     int64
		scale int
		want  string
	}{
		{-400_000, 0, "0"},
		{-500_000, 0, "-1"},
		{500_000, 0, "1"},
		{-499_999, 0, "0"},
		{1_250_000, 1, "1.3"},
		{-1_250_000, 1, "-1.3"},
		{1_249_999, 1, "1.2"},
		{9_960_000, 1, "10.0"},
		{-9_960_000, 1, "-10.0"},
		{-99_995_000, 2, "-100.00"},
		{-40_000, 1, "0.0"},
		{-50_000, 1, "-0.1"},
		{-1, 6, "-0.000001"},
		{-1, 5, "0.00000"},
		{0, 3, "0.000"},
		{-3_250_000, 2, "-3.25"},
		{maxValue, 0, "1000000000"},
		{-maxValue, 6, "-999999999.999999"},
	} {
		if got := format(c.v, c.scale); got != c.want {
			t.Errorf("format(%d, %d) = %q, want %q", c.v, c.scale, got, c.want)
		}
	}
	r := rand.New(rand.NewPCG(3, 4))
	for range 20000 {
		v, scale := r.Int64N(2*maxValue+1)-maxValue, r.IntN(7)
		if r.IntN(4) == 0 {
			v %= 10 * unit
		}
		if got, want := format(v, scale), rounded(v, scale); got != want {
			t.Fatalf("format(%d, %d) = %q, want %q", v, scale, got, want)
		}
	}
	if n := testing.AllocsPerRun(100, func() { _ = format(-123456789, 3) }); n > 1 {
		t.Errorf("formatting allocates %v times, want at most once", n)
	}
}

func FuzzFormat(f *testing.F) {
	for _, c := range []struct {
		v     int64
		scale int
	}{{0, 0}, {-1, 6}, {-400_000, 0}, {-500_000, 0}, {9_960_000, 1}, {-9_960_000, 1}, {maxValue, 0}, {-maxValue, 6}} {
		f.Add(c.v, c.scale)
	}
	f.Fuzz(func(t *testing.T, v int64, scale int) {
		if v < -maxValue || v > maxValue || scale < 0 || scale > 6 {
			return
		}
		if got, want := format(v, scale), rounded(v, scale); got != want {
			t.Fatalf("format(%d, %d) = %q, want %q", v, scale, got, want)
		}
	})
}
