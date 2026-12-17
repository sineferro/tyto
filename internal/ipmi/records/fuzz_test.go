// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
)

// wantDecoded checks what a decoder says of b: it refuses it as broken or as unserved, or gives what writes it again. It
// leaves b as it was.
func wantDecoded(t *testing.T, b []byte, decode func([]byte) ([]byte, error)) {
	t.Helper()
	before := slices.Clone(b)
	again, err := decode(b)
	if !bytes.Equal(b, before) {
		t.Fatal("the input was changed")
	}
	switch {
	case errors.Is(err, ipmi.ErrMalformed):
		wantRefusal(t, err, ipmi.ErrMalformed)
	case err != nil:
		wantRefusal(t, err, ipmi.ErrUnserved)
	case !bytes.Equal(again, b):
		t.Fatalf("%x is written again as %x", b, again)
	}
}

func FuzzDecode(f *testing.F) {
	for _, v := range vectors {
		f.Add(fromHex(v.wire))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) >= 5 && len(b) <= 260 {
			b[4] = byte(len(b) - 5) // or almost every input is refused for its length
		}
		wantDecoded(t, b, func(b []byte) ([]byte, error) {
			id, r, err := Decode(b)
			if err != nil {
				return nil, err
			}
			return Encode(id, r)
		})
	})
}

func FuzzDecodeFRU(f *testing.F) {
	for _, v := range inventories {
		f.Add(fromHex(v.wire), true)
	}
	f.Add(fromHex("01 00 00 00 00 01 00 fe  c0 82 01 ff be 01"), false)
	f.Fuzz(func(t *testing.T, b []byte, mend bool) {
		if mend && len(b) >= unit { // or almost every input is refused for a checksum
			balanced(b[:unit])
			for _, at := range b[chassisAt:multiAt] {
				if at := int(at) * unit; at != 0 && at+1 < len(b) && b[at+1] != 0 && at+int(b[at+1])*unit <= len(b) {
					balanced(b[at:][:int(b[at+1])*unit])
				}
			}
		}
		wantDecoded(t, b, func(b []byte) ([]byte, error) {
			f, err := DecodeFRU(b)
			if err != nil {
				return nil, err
			}
			return EncodeFRU(f)
		})
	})
}

// fill sets the fields of v, a pointer to a struct, from data, and gives the rest of it.
func fill(v reflect.Value, data []byte) []byte {
	next := func() (c byte) {
		if len(data) > 0 {
			c, data = data[0], data[1:]
		}
		return c
	}
	word := func() uint16 { return uint16(next()) | uint16(next())<<8 }
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			if next()&1 == 0 {
				return data
			}
			v.Set(reflect.New(v.Type().Elem()))
		}
		return fill(v.Elem(), data)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			if minutes := int64(word()) | int64(next())<<16 | int64(next()&1)<<24; minutes != 0 {
				v.Set(reflect.ValueOf(time.Unix((epoch+minutes)*60, 0).UTC()))
			}
			return data
		}
		for i := range v.NumField() {
			data = fill(v.Field(i), data)
		}
	case reflect.Bool:
		v.SetBool(next()&1 != 0)
	case reflect.Uint8:
		v.SetUint(uint64(next()))
	case reflect.Uint16:
		v.SetUint(uint64(word()))
	case reflect.Int8:
		v.SetInt(int64(int8(next())))
	case reflect.Int16:
		v.SetInt(int64(int16(word())))
	case reflect.String:
		n := min(int(next()), len(data))
		v.SetString(text(data[:n]))
		return data[n:]
	case reflect.Slice:
		for n := next() % 8; n > 0; n-- {
			e := reflect.New(v.Type().Elem()).Elem()
			data = fill(e, data)
			v.Set(reflect.Append(v, e))
		}
	default:
		panic("a field of kind " + v.Kind().String())
	}
	return data
}

// FuzzEncode writes any fields, those that fit and those that do not: what is written is read as the same fields.
func FuzzEncode(f *testing.F) {
	for kind := range byte(5) {
		f.Add(uint16(1), kind, bytes.Repeat([]byte{0}, 80))
		f.Add(uint16(0x1234), kind, bytes.Repeat([]byte{1}, 80))
		f.Add(uint16(0xfffe), kind, bytes.Repeat([]byte{2, 0}, 40))
	}
	f.Fuzz(func(t *testing.T, id uint16, kind byte, data []byte) {
		r := []Record{&Full{}, &Compact{}, &EventOnly{}, &FRULocator{}, &ControllerLocator{}}[kind%5]
		fill(reflect.ValueOf(r), data)
		b, err := Encode(id, r)
		if err != nil {
			wantRefusal(t, err, ipmi.ErrValue)
			return
		}
		if gotID, got, err := Decode(b); err != nil || gotID != id || !reflect.DeepEqual(got, r) {
			t.Fatalf("%+v is read as %d %+v, %v", r, gotID, got, err)
		}
	})
}

func FuzzEncodeFRU(f *testing.F) {
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{1}, 80))
	f.Add(bytes.Repeat([]byte{1, 0}, 80))
	f.Add(bytes.Repeat([]byte{0, 3, 0}, 80))
	f.Fuzz(func(t *testing.T, data []byte) {
		var want FRU
		fill(reflect.ValueOf(&want), data)
		b, err := EncodeFRU(want)
		if err != nil {
			wantRefusal(t, err, ipmi.ErrValue)
			return
		}
		if got, err := DecodeFRU(b); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%+v is read as %+v, %v", want, got, err)
		}
	})
}

// FuzzConvert inverts, under any factors, every reading that a raw value has and one between it and the next: what comes
// back is off by no more than the next raw value is.
func FuzzConvert(f *testing.F) {
	for l := range uint8(12) {
		for format := range uint8(3) {
			f.Add(format, l, int16(1), int16(0), int8(0), int8(0), 0.5)
			f.Add(format, l, int16(-300), int16(257), int8(2), int8(-3), 0.3)
			f.Add(format, l, int16(511), int16(-512), int8(-8), int8(-8), 0.9)
		}
	}
	f.Fuzz(func(t *testing.T, format, linearization uint8, m, b int16, bExponent, resultExponent int8, between float64) {
		r := Factors{Format: format % 3, Linearization: linearization % 12, M: m % 512, B: b % 512,
			BExponent: bExponent % 8, ResultExponent: resultExponent % 8}
		if !(between >= 0 && between <= 1) {
			between = 0.5
		}
		if _, err := r.Raw(0); err != nil {
			wantRefusal(t, err, ErrConversion)
			var seen []float64
			for raw := range 256 {
				if v, err := r.Reading(uint8(raw)); err == nil {
					seen = append(seen, v)
				}
			}
			slices.Sort(seen)
			if seen = slices.Compact(seen); len(seen) > 1 {
				t.Fatalf("%+v has readings from %v to %v and is not inverted", r, seen[0], seen[len(seen)-1])
			}
			return
		}
		for raw := range 256 {
			here, err := r.Reading(uint8(raw))
			if err != nil {
				continue
			}
			// The last raw value of a format is followed by another end of it, or by itself.
			there, err := r.Reading(uint8(min(raw+1, 255)))
			if err != nil {
				there = here
			}
			step := math.Abs(there - here)
			for _, want := range []float64{here, here + between*(there-here)} {
				if !finite(want) {
					continue
				}
				back, err := r.Raw(want)
				if err != nil {
					t.Fatal(err)
				}
				got, err := r.Reading(back)
				if err != nil {
					t.Fatal(err)
				}
				off, slack := math.Abs(got-want), 1e-12*math.Abs(want)
				if off > step+slack || want == here && off > slack {
					t.Fatalf("%+v: %v, at or after raw %#x, comes back as raw %#x, which is %v, of a step of %v",
						r, want, raw, back, got, step)
				}
			}
		}
		for _, end := range []float64{-math.MaxFloat64, math.MaxFloat64} {
			back, err := r.Raw(end)
			if err != nil {
				t.Fatal(err)
			}
			most, err := r.Reading(back)
			if err != nil {
				t.Fatal(err)
			}
			for raw := range 256 {
				if v, err := r.Reading(uint8(raw)); err == nil && (v-most)*math.Copysign(1, end) > 1e-12*math.Abs(most) {
					t.Fatalf("%+v: %v gives raw %#x, which is %v, and raw %#x is %v", r, end, back, most, raw, v)
				}
			}
		}
	})
}

// walked is the rule of Inverse.Raw by its words, a walk over every number: the nearest reading, and of two that are as near
// but for the last bits that of the greater number.
func walked(f *Factors) func(reading float64) uint8 {
	first, last := 0, 255
	if f.Format != 0 {
		first, last = signed(f.Format, 0x80), 127
	}
	raw := func(x int) uint8 {
		if x < 0 && f.Format == ones {
			x--
		}
		return uint8(x & 0xff)
	}
	readings := map[int]float64{}
	least, most := math.Inf(1), math.Inf(-1)
	for x := first; x <= last; x++ {
		if v, err := f.Reading(raw(x)); err == nil {
			readings[x], least, most = v, min(least, v), max(most, v)
		}
	}
	return func(reading float64) uint8 {
		reading = min(max(reading, least), most)
		best, off := 0, math.Inf(1)
		for x := first; x <= last; x++ {
			v, ok := readings[x]
			if d := math.Abs(v - reading); ok && d <= off+float64(1e-13*max(math.Abs(v), math.Abs(reading))) {
				best, off = x, d
			}
		}
		return raw(best)
	}
}

// FuzzInverse holds Inverse.Raw to the walk: at each reading there is, midway of two, beside both, beyond the last of them and
// at any other.
func FuzzInverse(f *testing.F) {
	for l := range uint8(12) {
		for format := range uint8(3) {
			f.Add(format, l, int16(1), int16(0), int8(0), int8(0), 0.5)
			f.Add(format, l, int16(-300), int16(257), int8(2), int8(-3), -1e9)
			f.Add(format, l, int16(511), int16(-512), int8(-8), int8(-8), 1e-9)
			// So much of an offset that neighbours are as near as a tie.
			f.Add(format, l, int16(1), int16(511), int8(7), int8(0), 22.4)
			f.Add(format, l, int16(-1), int16(-512), int8(7), int8(-8), 51.1)
			f.Add(format, l, int16(45), int16(80), int8(0), int8(-2), 0.0)
			f.Add(format, l, int16(5), int16(-512), int8(0), int8(1), 700.0) // powers from nothing to beyond any number
		}
	}
	f.Fuzz(func(t *testing.T, format, linearization uint8, m, b int16, bExponent, resultExponent int8, reading float64) {
		r := Factors{Format: format % 3, Linearization: linearization % 12, M: m % 513, B: b % 513,
			BExponent: bExponent % 9, ResultExponent: resultExponent % 9}
		v, err := r.Inverse()
		if err != nil || math.IsNaN(reading) {
			return
		}
		nearest := walked(&r)
		check := func(reading float64) {
			got, err := v.Raw(reading)
			if want := nearest(reading); err != nil || got != want {
				t.Fatalf("%+v: %v is raw %#x, %v, want %#x", r, reading, got, err, want)
			}
		}
		for _, at := range []float64{reading, -math.MaxFloat64, math.MaxFloat64, math.Inf(1), math.Inf(-1)} {
			check(at)
		}
		was := reading
		for raw := range 256 {
			here, err := r.Reading(uint8(raw))
			if err != nil {
				continue
			}
			for _, at := range []float64{here, here/2 + was/2} {
				check(at)
				check(math.Nextafter(at, math.Inf(1)))
				check(math.Nextafter(at, math.Inf(-1)))
			}
			was = here
		}
	})
}

// FuzzCompare holds Compare to a slow reading of the rule: a status bit changes only where the raw value has crossed.
func FuzzCompare(f *testing.F) {
	for support := range uint8(4) {
		f.Add(uint8(0), support, uint8(0x98), uint8(2), uint8(0x98), uint8(0x96))
		f.Add(uint8(1), support, uint8(0xff), uint8(0), uint8(0), uint8(1))
		f.Add(uint8(2), support, uint8(0x80), uint8(255), uint8(0x7f), uint8(0x80))
	}
	f.Fuzz(func(t *testing.T, format, support, threshold, hysteresis, up, down uint8) {
		r := Full{Sensor: Sensor{EventType: 1, Capabilities: Capabilities{HysteresisSupport: support % 4},
			AssertionMask: 0x1000, DeassertionMask: 0x1000, PositiveHysteresis: hysteresis, NegativeHysteresis: hysteresis},
			Factors:    Factors{Format: format % 3, M: 1},
			Thresholds: Thresholds{LowerNonCritical: threshold, UpperNonCritical: threshold}}
		number := func(raw uint8) float64 {
			v, err := r.Reading(raw)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		at, h := number(threshold), float64(hysteresis)
		if support%4 == 0 {
			h = 0
		}
		var want uint8
		for _, raw := range []uint8{up, down, up, down} {
			got := r.Compare(raw, want)
			x := number(raw)
			if x <= at {
				want |= lowerNonCritical
			} else if x >= at+h+1 {
				want &^= lowerNonCritical
			}
			if x >= at {
				want |= upperNonCritical
			} else if x <= at-h-1 {
				want &^= upperNonCritical
			}
			if got != want {
				t.Fatalf("raw %#x against %#x compares as %06b, want %06b", raw, threshold, got, want)
			}
		}
	})
}
