// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"math"
	"testing"
)

// The data formats and the linearizations, by their codes.
const (
	unsigned, ones, twos, none                                       = 0, 1, 2, 3
	linear, ln, log10, log2, exp, exp10, exp2, inverse, square, cube = 0, 1, 2, 3, 4, 5, 6, 7, 8, 9
	root, cubeRoot                                                   = 10, 11
)

func TestReading(t *testing.T) {
	for _, c := range []struct {
		name string
		f    Factors
		raw  uint8
		want float64
	}{
		{"unsigned", Factors{M: 1}, 0xf6, 246},
		{"two's complement", Factors{Format: twos, M: 1}, 0xf6, -10},
		{"two's complement, the least", Factors{Format: twos, M: 1}, 0x80, -128},
		{"one's complement", Factors{Format: ones, M: 1}, 0xf5, -10},
		{"one's complement, the least", Factors{Format: ones, M: 1}, 0x80, -127},
		{"one's complement, minus zero", Factors{Format: ones, M: 1}, 0xff, 0},
		{"one's complement, the most", Factors{Format: ones, M: 1}, 0x7f, 127},
		{"tenths, as a decimal says them", Factors{M: 1, ResultExponent: -1}, 3, 0.3},
		{"an offset with an exponent", Factors{M: 1, B: -5, BExponent: 1, ResultExponent: -2}, 100, 0.5},
		{"an offset in tenths", Factors{M: 16, B: 225, BExponent: -1, ResultExponent: -2}, 10, 1.825},
		{"a falling line", Factors{M: -3, B: 100, ResultExponent: 1}, 20, 400},
		{"the greatest exponents", Factors{M: 1, B: 511, BExponent: 7, ResultExponent: 7}, 1, 5.110000001e16},
		{"the least exponents", Factors{M: 1, B: 1, BExponent: -8, ResultExponent: -8}, 1, 1.00000001e-8},
		{"ln", Factors{Linearization: ln, M: 1}, 10, 2.302585092994046},
		{"log10", Factors{Linearization: log10, M: 1}, 100, 2},
		{"log2", Factors{Linearization: log2, M: 1}, 8, 3},
		// Of the float64 nearest 1.0003. A logarithm that is summed from a fraction's and a power of two's cancels there.
		{"log10 just above one", Factors{Linearization: log10, M: 1, B: 1, BExponent: 4, ResultExponent: -4}, 3,
			0.00013026880522704667},
		{"log2 just above one", Factors{Linearization: log2, M: 1, B: 1, BExponent: 4, ResultExponent: -4}, 3,
			0.000432743603971136},
		{"e", Factors{Linearization: exp, M: 1}, 1, 2.718281828459045},
		{"exp10", Factors{Linearization: exp10, M: 1}, 2, 100},
		{"exp2", Factors{Linearization: exp2, M: 1}, 5, 32},
		{"the inverse", Factors{Linearization: inverse, M: 1}, 4, 0.25},
		{"the square", Factors{Format: twos, Linearization: square, M: 1}, 0xfd, 9},
		{"the cube", Factors{Format: twos, Linearization: cube, M: 1}, 0xfd, -27},
		{"the square root", Factors{Linearization: root, M: 1}, 81, 9},
		{"the cube root", Factors{Format: twos, Linearization: cubeRoot, M: 1}, 0xe5, -3},
		{"a linearization after the result's exponent", Factors{Linearization: square, M: 5, ResultExponent: -1}, 6, 9},
	} {
		t.Run(c.name, func(t *testing.T) {
			exact := c.f.Linearization == linear
			got, err := c.f.Reading(c.raw)
			if err != nil || exact && got != c.want || math.Abs(got-c.want) > 1e-15*math.Abs(c.want) {
				t.Errorf("%#x reads %v, %v, want %v", c.raw, got, err, c.want)
			}
		})
	}
	for _, c := range []struct {
		name string
		f    Factors
		raw  uint8
	}{
		{"the logarithm of zero", Factors{Linearization: ln, M: 1}, 0},
		{"the logarithm of less", Factors{Format: twos, Linearization: log10, M: 1}, 0xff},
		{"the inverse of zero", Factors{Linearization: inverse, M: 1}, 0},
		{"the square root of less than zero", Factors{Linearization: root, M: 1, B: -5}, 4},
		{"a power beyond any number", Factors{Linearization: exp10, M: 100}, 4},
		{"no analog reading", Factors{Format: none, M: 1}, 1},
		{"a linearization that the specification does not define", Factors{Linearization: 12, M: 1}, 1},
		{"a non-linear sensor", Factors{Linearization: 0x70, M: 1}, 1},
	} {
		t.Run("not "+c.name, func(t *testing.T) {
			_, err := c.f.Reading(c.raw)
			wantRefusal(t, err, ErrConversion)
		})
	}
}

func TestRaw(t *testing.T) {
	half := Factors{M: 5, ResultExponent: -1}
	for _, c := range []struct {
		name    string
		f       Factors
		reading float64
		want    uint8
	}{
		{"a reading that a raw value has", half, 18, 36},
		{"one hardly nearer the value below", half, 18.249999999998, 36},
		{"one nearer the value above", half, 18.3, 37},
		{"one midway, which the greater value gets", half, 18.25, 37},
		{"more than the most", half, 1e300, 0xff},
		{"endless", half, math.Inf(1), 0xff},
		{"less than the least", half, -3, 0},
		{"a falling line", Factors{M: -3, B: 100, ResultExponent: 1}, 404, 20},
		{"more than a falling line has", Factors{M: -1}, 1e20, 0},
		{"two's complement", Factors{Format: twos, M: 1}, -10.4, 0xf6},
		{"two's complement, less than the least", Factors{Format: twos, M: 1}, -1000, 0x80},
		{"two's complement, more than the most", Factors{Format: twos, M: 1}, 1000, 0x7f},
		{"one's complement", Factors{Format: ones, M: 1}, -10.4, 0xf5},
		{"one's complement, less than the least", Factors{Format: ones, M: 1}, -1000, 0x80},
		{"one's complement, zero without a sign", Factors{Format: ones, M: 1}, -0.1, 0},
		{"a small step on a great offset", Factors{M: 1, B: 511, BExponent: 7}, 5.11e9 + 7, 7},
		{"the inverse", Factors{Linearization: inverse, M: 1}, 0.26, 4},
		{"the inverse of a fan that stands still", Factors{Linearization: inverse, M: 1}, 0, 0xff},
		{"the inverse beyond its pole", Factors{Linearization: inverse, M: 1}, 1e9, 1},
		{"a logarithm below all that have one", Factors{Linearization: ln, M: 1}, -100, 1},
		{"a square, by its root above zero", Factors{Format: twos, Linearization: square, M: 1}, 9, 3},
		// Between ln 0.9 and ln 1, and off midway by as little as another platform's logarithm.
		{"midway to zero but for the last bits", Factors{Linearization: ln, M: 1, ResultExponent: -1}, -0.0526802578289132, 10},
		// Between ln 0.8 and ln 1.25, which as float64 is the farther one by a bit.
		{"zero, midway but for the last bits", Factors{Linearization: ln, M: 45, B: 80, ResultExponent: -2}, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, err := c.f.Raw(c.reading); err != nil || got != c.want {
				t.Errorf("%v is raw %#x, %v, want %#x", c.reading, got, err, c.want)
			}
		})
	}
	for _, c := range []struct {
		name string
		f    Factors
	}{
		{"no multiplier", Factors{B: 5}},
		{"no analog reading", Factors{Format: none, M: 1}},
		{"a linearization that the specification does not define", Factors{Linearization: 12, M: 1}},
		{"a non-linear sensor", Factors{Linearization: 0x70, M: 1}},
		{"a logarithm that no raw value has", Factors{Linearization: ln, M: -1}},
		{"powers that are all nothing", Factors{Linearization: exp, M: 1, B: -5, BExponent: 7}},
	} {
		t.Run("not "+c.name, func(t *testing.T) {
			_, err := c.f.Raw(1)
			wantRefusal(t, err, ErrConversion)
		})
	}
	t.Run("not a reading that is no number", func(t *testing.T) {
		_, err := half.Raw(math.NaN())
		wantMisfit(t, err, "reading")
	})
	for _, f := range []Factors{{M: 1, BExponent: 8}, {M: 1, BExponent: -9}, {M: 1, ResultExponent: 8}, {M: 1,
		ResultExponent: -9}} {
		_, err := f.Raw(1)
		wantRefusal(t, err, ErrConversion)
	}
}

// Readings in order are searched in halves, which is what the cost of so many sensors rests on.
func TestInverseOrder(t *testing.T) {
	for _, c := range []struct {
		name string
		f    Factors
		want int
	}{
		{"a rising line", Factors{M: 5, ResultExponent: -1}, 1},
		{"a falling line", Factors{Format: twos, M: -5}, -1},
		{"a logarithm, which the first has none of", Factors{Linearization: ln, M: 1}, 1},
		{"a power that the last has none of", Factors{Linearization: exp10, M: 5}, 1},
		{"a power that is nothing at first", Factors{Format: twos, Linearization: exp10, M: 5}, 1},
		{"a power that is nothing at last", Factors{Format: twos, Linearization: exp10, M: -5}, -1},
		{"a square, which falls and rises", Factors{Format: twos, Linearization: square, M: 1}, 0},
		{"an inverse with its pole within", Factors{Format: twos, Linearization: inverse, M: 1}, 0},
	} {
		if v, err := c.f.Inverse(); err != nil || v.order != c.want {
			t.Errorf("%s: %+v, %v, want the order %d", c.name, v, err, c.want)
		}
	}
}

// The bits of Compare.
const (
	lowerNonCritical = 1 << iota
	lowerCritical
	lowerNonRecoverable
	upperNonCritical
	upperCritical
	upperNonRecoverable
)

func TestCompare(t *testing.T) {
	// watched is a sensor that compares with every threshold.
	watched := func(format uint8, th Thresholds, up, down uint8) Full {
		return Full{Sensor: Sensor{EventType: 1, Capabilities: Capabilities{HysteresisSupport: 1}, AssertionMask: 0x7000,
			DeassertionMask: 0x7000, PositiveHysteresis: up, NegativeHysteresis: down}, Factors: Factors{Format: format},
			Thresholds: th}
	}
	apart := Thresholds{LowerNonRecoverable: 10, LowerCritical: 20, LowerNonCritical: 30, UpperNonCritical: 200,
		UpperCritical: 210, UpperNonRecoverable: 220}
	// The specification's own example: a threshold of 98h and a hysteresis of 2 re-arm at 95h.
	example := apart
	example.UpperNonRecoverable = 0x98
	example.UpperCritical, example.UpperNonCritical = 0xff, 0xff
	low := apart
	low.LowerNonCritical, low.LowerCritical, low.LowerNonRecoverable = 40, 0, 0
	negative := Thresholds{LowerNonRecoverable: 0x80, LowerCritical: 0xec, LowerNonCritical: 0xf6, UpperNonCritical: 0xfe,
		UpperCritical: 10, UpperNonRecoverable: 20} // -128, -20, -10, -2, 10 and 20
	minus := Thresholds{LowerNonRecoverable: 0x80, LowerCritical: 0x80, LowerNonCritical: 0xff, UpperNonCritical: 0xff,
		UpperCritical: 0x7f, UpperNonRecoverable: 0x7f} // one's complement: -127, -127, -0, -0, 127 and 127
	some := watched(unsigned, apart, 0, 0)
	some.AssertionMask, some.DeassertionMask, some.ReadingMask = 0x2fff, 0x5fff, 0x3f3f
	specific := watched(unsigned, apart, 0, 0)
	specific.EventType = 0x6f
	generic := specific
	generic.EventType = 3
	unsupported := watched(unsigned, apart, 5, 5)
	unsupported.Capabilities.HysteresisSupport = 0
	for _, c := range []struct {
		name        string
		r           Full
		raw, before uint8
		want        uint8
	}{
		{"between the thresholds", watched(unsigned, apart, 0, 0), 100, 0, 0},
		{"at the upper non-critical", watched(unsigned, apart, 0, 0), 200, 0, upperNonCritical},
		{"at the upper critical", watched(unsigned, apart, 0, 0), 210, 0, upperNonCritical | upperCritical},
		{"at the upper non-recoverable", watched(unsigned, apart, 0, 0), 220, 0,
			upperNonCritical | upperCritical | upperNonRecoverable},
		{"at the lower non-critical", watched(unsigned, apart, 0, 0), 30, 0, lowerNonCritical},
		{"at the lower critical", watched(unsigned, apart, 0, 0), 20, 0, lowerNonCritical | lowerCritical},
		{"at the lower non-recoverable", watched(unsigned, apart, 0, 0), 10, 0,
			lowerNonCritical | lowerCritical | lowerNonRecoverable},
		{"one below an upper", watched(unsigned, apart, 0, 0), 199, 0, 0},
		{"one above a lower", watched(unsigned, apart, 0, 0), 31, 0, 0},
		{"going up, short of the threshold", watched(unsigned, example, 2, 0), 0x97, 0, 0},
		{"back down within the hysteresis", watched(unsigned, example, 2, 0), 0x96, upperNonRecoverable, upperNonRecoverable},
		{"back down past it", watched(unsigned, example, 2, 0), 0x95, upperNonRecoverable, 0},
		{"back down with none", watched(unsigned, example, 0, 2), 0x97, upperNonRecoverable, 0},
		{"back up within the hysteresis", watched(unsigned, low, 0, 2), 42, lowerNonCritical, lowerNonCritical},
		{"back up past it", watched(unsigned, low, 0, 2), 43, lowerNonCritical, 0},
		{"back up with none", watched(unsigned, low, 2, 0), 41, lowerNonCritical, 0},
		{"a bit before holds no other", watched(unsigned, apart, 5, 5), 208, upperCritical, upperNonCritical | upperCritical},
		{"a hysteresis that reaches below zero", watched(unsigned, Thresholds{UpperNonCritical: 1, UpperCritical: 0xff,
			UpperNonRecoverable: 0xff}, 5, 0), 0, upperNonCritical, 0x07 | upperNonCritical},
		{"two's complement", watched(twos, negative, 0, 0), 0, 0, upperNonCritical},
		{"two's complement, below", watched(twos, negative, 0, 0), 0xf0, 0, lowerNonCritical},
		{"two's complement, held across zero", watched(twos, negative, 12, 0), 0xfe, upperCritical,
			upperNonCritical | upperCritical},
		{"one's complement, where minus zero is zero", watched(ones, minus, 0, 0), 0, 0, lowerNonCritical | upperNonCritical},
		{"the thresholds whose comparison is returned, not all that are readable", some, 220, 0,
			upperNonCritical | upperNonRecoverable},
		{"the lower of them, whatever the bits before", some, 10, 0xff, lowerCritical},
		{"a discrete sensor, whose masks mean states", specific, 255, 0xff, 0},
		{"a discrete sensor of a generic type", generic, 255, 0xff, 0},
		{"a hysteresis that the sensor does not have", unsupported, 199, 0xff, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.r.Compare(c.raw, c.before); got != c.want {
				t.Errorf("%#x after %06b compares as %06b, want %06b", c.raw, c.before, got, c.want)
			}
		})
	}
}
