// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

// ErrConversion refuses to convert between a raw value and a reading by factors that do not say how.
var ErrConversion = errors.New("ipmi: no conversion")

func noConversion(why string) error { return fmt.Errorf("%w: %s", ErrConversion, why) }

// Factors turn a raw value into a reading: L[(M*raw + B*10^BExponent) * 10^ResultExponent].
type Factors struct {
	// Format is how a raw value is signed: 0 not at all, 1 in one's and 2 in two's complement. With 3 there is no reading.
	Format uint8 `yaml:"format,omitempty"`
	// Linearization is L, by its code: 0 for none, then ln, log10, log2, e, exp10, exp2, 1/x, square, cube, square root
	// and cube root. Any other has no formula.
	Linearization  uint8 `yaml:"linearization,omitempty"`
	M              int16 `yaml:"m,omitempty"`
	B              int16 `yaml:"b,omitempty"`
	BExponent      int8  `yaml:"bExponent,omitempty"`
	ResultExponent int8  `yaml:"resultExponent,omitempty"`
	// How exact a reading is. No conversion uses it.
	Tolerance        uint8  `yaml:"tolerance,omitempty"`
	Accuracy         uint16 `yaml:"accuracy,omitempty"`
	AccuracyExponent uint8  `yaml:"accuracyExponent,omitempty"`
}

var linearizations = [...]func(float64) float64{
	func(v float64) float64 { return v }, math.Log, math.Log10,
	// math.Log2 cancels just above one, so that a platform that fuses its addition is far off another there.
	func(v float64) float64 { return math.Log(v) / math.Ln2 },
	math.Exp, func(v float64) float64 { return math.Pow(10, v) }, math.Exp2,
	func(v float64) float64 { return 1 / v }, func(v float64) float64 { return v * v },
	func(v float64) float64 { return v * v * v },
	math.Sqrt, math.Cbrt,
}

const (
	onesComplement = 1
	twosComplement = 2
)

// signed is the number that a raw value stands for.
func signed(format, raw uint8) int {
	switch {
	case format == onesComplement && raw > 0x7f:
		return int(raw) - 0xff
	case format == twosComplement && raw > 0x7f:
		return int(raw) - 0x100
	}
	return int(raw)
}

// conversion is the formula, by the numbers that raw values stand for, and the least and the greatest of those. A number
// that has no reading gives one that is not finite.
//
// All but the linearization is a sum of whole numbers and one multiplication or division, so that no platform rounds it
// otherwise.
func (f *Factors) conversion() (reading func(x int) float64, least, most int, err error) {
	switch {
	case f.Format > twosComplement:
		return nil, 0, 0, noConversion("no analog reading")
	case int(f.Linearization) >= len(linearizations):
		return nil, 0, 0, noConversion("linearization without a formula")
	case f.BExponent < -8 || f.BExponent > 7 || f.ResultExponent < -8 || f.ResultExponent > 7:
		return nil, 0, 0, noConversion("exponent")
	}
	m, b, exponent := int64(f.M), int64(f.B), int(f.ResultExponent)
	for range f.BExponent {
		b *= 10
	}
	for range -f.BExponent {
		m *= 10
		exponent--
	}
	reading = func(x int) float64 {
		v := float64(m*int64(x) + b)
		if exponent < 0 {
			v /= math.Pow10(-exponent)
		} else {
			v *= math.Pow10(exponent)
		}
		return linearizations[f.Linearization](v)
	}
	if f.Format == 0 {
		return reading, 0, 0xff, nil
	}
	return reading, signed(f.Format, 0x80), 0x7f, nil
}

func finite(v float64) bool { return !math.IsInf(v, 0) && !math.IsNaN(v) }

// Reading is the reading of a raw value. It is refused with ErrConversion where the factors say none, such as the logarithm
// of zero. Between platforms a logarithm, a power or a cube root may differ by about one part in 10^15. At the ends of
// what a float64 holds, above 10^308 and below 10^-307, a power may differ by more, be zero, or be refused on one alone.
func (f *Factors) Reading(raw uint8) (float64, error) {
	reading, _, _, err := f.conversion()
	if err != nil {
		return 0, err
	}
	v := reading(signed(f.Format, raw))
	if !finite(v) {
		return 0, noConversion("no reading of the raw value")
	}
	return v, nil
}

// tie is how near to equal, for their size, two distances count as equal, so that the bits in which platforms differ do not
// choose between two raw values that a reading is midway of. It does not cover the powers at the ends of a float64.
const tie = 1e-13

// Raw is what Inverse gives for one reading.
func (f *Factors) Raw(reading float64) (uint8, error) {
	v, err := f.Inverse()
	if err != nil {
		return 0, err
	}
	return v.Raw(reading)
}

// Inverse turns readings back into raw values, with what it needs of the factors worked out once.
type Inverse struct {
	readings    []float64 // of the numbers that raw values stand for, from first on; not finite for one without a reading
	first       int
	least, most float64
	order       int  // 1 where every one of readings is there and none is below the one before it, -1 for above, and else 0
	complement  bool // one's complement, which has two zeros
}

// Inverse is refused with ErrConversion where the factors cannot be inverted, as they give every raw value the same reading
// or none.
func (f *Factors) Inverse() (*Inverse, error) {
	reading, first, last, err := f.conversion()
	if err != nil {
		return nil, err
	}
	for first < last && !finite(reading(first)) {
		first++
	}
	for first < last && !finite(reading(last)) {
		last--
	}
	v := &Inverse{first: first, least: math.Inf(1), most: math.Inf(-1), complement: f.Format == onesComplement}
	rises, falls := true, true
	for x := first; x <= last; x++ {
		r := reading(x)
		if finite(r) { // one within that is not is out of order beside those that are
			v.least, v.most = min(v.least, r), max(v.most, r)
		}
		if n := x - first; n > 0 {
			rises, falls = rises && r >= v.readings[n-1], falls && r <= v.readings[n-1]
		}
		v.readings = append(v.readings, r)
	}
	switch {
	case v.least >= v.most:
		return nil, noConversion("no two readings")
	case rises:
		v.order = 1
	case falls:
		v.order = -1
	}
	return v, nil
}

// Raw is the raw value whose reading is nearest. Midway it is the one that stands for the greater number, and beyond the
// readings it is that of the last one. Platforms agree on it, except at the ends of what a float64 holds. A reading that is
// not a number is refused with ipmi.ErrValue.
func (v *Inverse) Raw(reading float64) (uint8, error) {
	if math.IsNaN(reading) {
		return 0, misfit("reading")
	}
	reading = min(max(reading, v.least), v.most)
	// Readings in order come ever nearer up to the last that is not past this one, so that the search may begin there.
	from := 0
	if v.order != 0 {
		from = sort.Search(len(v.readings), func(n int) bool { return float64(v.order)*(v.readings[n]-reading) > 0 }) - 1
	}
	best, off := 0, math.Inf(1)
	for n, r := range v.readings[from:] {
		if !finite(r) {
			continue
		}
		slack := float64(tie * max(math.Abs(r), math.Abs(reading))) // converted, to keep it out of a fused addition
		d := math.Abs(r - reading)
		if d <= off+slack {
			best, off = v.first+from+n, d
		} else if v.order != 0 { // each after it is as far or farther
			break
		}
	}
	if best < 0 && v.complement {
		best-- // past minus zero
	}
	return uint8(best & 0xff), nil
}

// Compared are the thresholds that the record says a reading is compared with, by the bits of Compare.
func (r *Full) Compared() uint8 {
	if !r.HasThresholds() {
		return 0
	}
	return uint8((r.AssertionMask>>12&7 | r.DeassertionMask>>12&7<<3) & 0xff)
}

// Compare compares a raw value with the thresholds that the record says a reading is compared with. The bits of the result
// are, from the least significant, the lower non-critical, critical and non-recoverable threshold, and the same of the
// upper ones. Upper and lower are of the raw values, whatever becomes of them in conversion.
//
// A bit is set at its threshold and beyond. One that is set in before stays set until the raw value is back past the
// threshold by more than its hysteresis, which is none where HysteresisSupport is 0. So with the bits that the last call
// gave it is the comparison status with hysteresis factored in, and with none it is that of the present reading alone. It
// is not the event status, which has a going-low and a going-high event for a threshold and goes by the events supported.
func (r *Full) Compare(raw, before uint8) uint8 {
	if !r.HasThresholds() {
		return 0
	}
	t := &r.Thresholds
	x, compared := signed(r.Format, raw), r.Compared()
	up, down := r.PositiveHysteresis, r.NegativeHysteresis
	if r.Capabilities.HysteresisSupport == 0 {
		up, down = 0, 0
	}
	var bits uint8
	for i, threshold := range []uint8{t.LowerNonCritical, t.LowerCritical, t.LowerNonRecoverable,
		t.UpperNonCritical, t.UpperCritical, t.UpperNonRecoverable} {
		beyond, hysteresis := signed(r.Format, threshold)-x, down
		if i >= 3 {
			beyond, hysteresis = -beyond, up
		}
		if before>>i&1 != 0 {
			beyond += int(hysteresis)
		}
		if compared>>i&1 != 0 && beyond >= 0 {
			bits |= 1 << i
		}
	}
	return bits
}
