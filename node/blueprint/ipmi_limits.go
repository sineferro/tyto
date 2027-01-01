// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"slices"

	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/machine"
)

// recordLimits are the limits of one signal that a record of the BMC's gives it.
type recordLimits struct {
	record  *records.Full
	derived *machine.Derived
}

// recordLimits are, for each signal that has no limits in the hardware and that a record of the BMC's at the model's level
// compares with thresholds, those of the first such record that can be limits. A record that cannot give them is judged by the
// controller alone, and so is one that compares the signal otherwise than the first.
func (bp *Blueprint) recordLimits() map[string]recordLimits {
	var set *platform.IPMI
	if s := bp.pl.Sets[string(answerer.BMC)]; s != nil {
		set = s.IPMI
	}
	if set == nil {
		return nil
	}
	sdr, _ := set.Records() // whose error the composition of the node's controllers gives
	hw := &bp.pl.Hardware
	out := map[string]recordLimits{}
next:
	for _, r := range sdr {
		full, is := r.Record.(*records.Full)
		if r.Reading == nil || !is || full.Compared() == 0 {
			continue
		}
		k, ok := quantity.Source(r.Reading.Source).Key()
		if !ok || k.Class() != statekey.QuantityKey {
			continue
		}
		id := k.Name()
		_, limited := hw.LimitsOf(id)
		if _, signal := hw.Signals[id]; !signal || limited || fixed(hw, k) {
			continue
		}
		if _, given := out[id]; given {
			continue
		}
		for _, word := range append([]string{statekey.UpperHysteresis, statekey.LowerHysteresis}, statekey.Limits...) {
			if _, taken := hw.Signals[id+"."+word]; taken { // the name that the limit or its hysteresis would have
				continue next
			}
		}
		inverse, err := full.Inverse()
		if err != nil {
			continue
		}
		if derived, ok := limitsOf(full, inverse); ok {
			out[id] = recordLimits{full, derived}
		}
	}
	return out
}

// sameRecord says whether two records compare a reading in the same way.
func sameRecord(a, b *records.Full) bool {
	compared := func(f *records.Full) [3]uint8 {
		if f.Capabilities.HysteresisSupport == 0 {
			return [3]uint8{f.Compared()}
		}
		return [3]uint8{f.Compared(), f.PositiveHysteresis, f.NegativeHysteresis}
	}
	return a.Factors == b.Factors && a.Thresholds == b.Thresholds && compared(a) == compared(b)
}

// limitsOf are the limits of the record f, one for each threshold that it compares its reading with, and false where one of
// those is no number of a limit. They are judged on the raw values of the record, so that a reading that rounds to a threshold
// has reached it.
func limitsOf(f *records.Full, inverse *records.Inverse) (*machine.Derived, bool) {
	one, first := f.Reading(1)
	two, second := f.Reading(2)
	_, even := platform.RawHysteresis(f, 0)
	band := func(raw uint8) string {
		if text, ok := platform.HysteresisText(f, raw); ok && f.Capabilities.HysteresisSupport != 0 {
			return text
		}
		return "0"
	}
	d := &machine.Derived{Upper: band(f.PositiveHysteresis), Lower: band(f.NegativeHysteresis), Uneven: !even,
		Falls: first == nil && second == nil && two < one}
	numbers := map[string]int64{}
	for _, word := range statekey.Limits {
		if f.Compared()>>platform.ThresholdBit(word)&1 == 0 {
			continue
		}
		raw, number := thresholdOf(&f.Thresholds, &d.Rule, word)
		text, ok := platform.ThresholdText(f, *raw)
		if !ok {
			return nil, false
		}
		number.Text = text
		numbers[word] = number.Value()
	}
	d.Passed = func(limit string, reading, at, hysteresis int64, stood bool) bool {
		as := *f
		bit := platform.ThresholdBit(limit)
		upper := slices.Index(statekey.Limits, limit) >= len(statekey.Limits)/2
		if at != numbers[limit] {
			raw, _ := thresholdOf(&as.Thresholds, &platform.LimitRule{}, limit)
			*raw, _ = inverse.Raw(float64(at) / signal.Unit)
		}
		first, into := d.Lower, &as.NegativeHysteresis
		if upper {
			first, into = d.Upper, &as.PositiveHysteresis
		}
		if was, _, _ := signal.Number(first); hysteresis != was {
			as.Capabilities.HysteresisSupport = 1
			*into, _ = platform.RawHysteresis(f, hysteresis)
		}
		x, err := inverse.Raw(float64(reading) / signal.Unit)
		var before uint8
		if stood {
			before = 1 << bit
		}
		return err == nil && as.Compare(x, before)&(1<<bit) != 0
	}
	return d, true
}

// thresholdOf is the byte of the threshold of a limit in t, and the limit's number in r.
func thresholdOf(t *records.Thresholds, r *platform.LimitRule, word string) (*uint8, *platform.LimitNumber) {
	bit := platform.ThresholdBit(word)
	return []*uint8{&t.LowerNonCritical, &t.LowerCritical, &t.LowerNonRecoverable, &t.UpperNonCritical, &t.UpperCritical,
			&t.UpperNonRecoverable}[bit], []*platform.LimitNumber{&r.LowerCaution, &r.LowerCritical, &r.LowerFatal,
			&r.UpperCaution, &r.UpperCritical, &r.UpperFatal}[bit]
}
