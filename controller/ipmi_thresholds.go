// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"strconv"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// limitedSensor is the sensor of id whose thresholds are limits of the machine, and false for one that has none.
func (i IPMITable) limitedSensor(id ipmi.SensorID) (converted, bool) {
	if i.s.ipmi.sensors == nil {
		return converted{}, false
	}
	s, ok := i.s.ipmi.sensors.limits[id]
	return s, ok
}

// Thresholds are those of a sensor of which somebody changed one, and false where they are what its record says.
func (i IPMITable) Thresholds(id ipmi.SensorID) (out ipmitable.SensorThresholds, changed bool) {
	s, ok := i.limitedSensor(id)
	if !ok {
		return out, false
	}
	snap := i.view().Machine
	out.Positive, out.Negative = s.Full.PositiveHysteresis, s.Full.NegativeHysteresis
	t := &s.Full.Thresholds
	stated := [6]uint8{t.LowerNonCritical, t.LowerCritical, t.LowerNonRecoverable, t.UpperNonCritical, t.UpperCritical,
		t.UpperNonRecoverable}
	if s.Recorded { // what it compares with none of its masks stays as it reads
		out.Raw = stated
		for bit, k := range s.Limits {
			if k == "" {
				out.Has |= 1 << bit
			}
		}
	}
	for bit, k := range s.Limits {
		if k == "" {
			continue
		}
		if _, other := snap.Value(statekey.MetalLimit(k.Owner(), k.Name())); other {
			changed = true
		}
		v, _ := snap.Value(statekey.LimitNumber(k.Owner(), k.Name()))
		n, err := strconv.ParseFloat(v.Text, 64)
		if err != nil {
			continue // it is taken out
		}
		raw, err := s.raw.Raw(n)
		if text, ok := platform.ThresholdText(s.Full, stated[bit]); ok && text == v.Text {
			raw = stated[bit] // which another raw value may stand for too
		}
		if err == nil {
			out.Raw[bit], out.Has = raw, out.Has|1<<bit
		}
	}
	for side, raw := range map[string]*uint8{statekey.UpperHysteresis: &out.Positive, statekey.LowerHysteresis: &out.Negative} {
		if v, given := snap.Value(statekey.LimitHysteresis(s.Key.Name(), side)); given {
			n, _, _ := signal.Number(v.Text)
			*raw, _ = platform.RawHysteresis(s.Full, n)
		}
	}
	return out, changed
}

// SetThresholds has the thresholds of set, by their bits, be what these raw values stand for.
func (i IPMITable) SetThresholds(id ipmi.SensorID, set uint8, raw [6]uint8) error {
	s, ok := i.limitedSensor(id)
	if !ok {
		return ipmitable.ErrField
	}
	numbers := map[string]string{}
	for bit, k := range s.Limits {
		if set>>bit&1 == 0 {
			continue
		}
		text, ok := platform.ThresholdText(s.Full, raw[bit])
		if k == "" || !ok {
			return ipmitable.ErrField
		}
		numbers[k.Name()] = text
	}
	return i.setThresholds(s.Key.Name(), numbers)
}

// SetHysteresis has the hysteresis of the upper thresholds, the positive one, and of the lower ones be what these raw values
// stand for. A side with no threshold has none to set.
func (i IPMITable) SetHysteresis(id ipmi.SensorID, positive, negative uint8) error {
	s, ok := i.limitedSensor(id)
	if !ok {
		return ipmitable.ErrField
	}
	numbers := map[string]string{}
	for _, k := range s.Limits {
		if k == "" {
			continue
		}
		side, raw := statekey.HysteresisOf(k.Name()), positive
		if side == statekey.LowerHysteresis {
			raw = negative
		}
		text, ok := platform.HysteresisText(s.Full, raw)
		if !ok {
			return ipmitable.ErrField
		}
		numbers[side] = text
	}
	return i.setThresholds(s.Key.Name(), numbers)
}

func (i IPMITable) setThresholds(of string, numbers map[string]string) error {
	return i.writeIdle(false, func() error {
		if len(numbers) > 0 &&
			i.s.actFor(machine.SetThresholds{Signal: of, Numbers: numbers}).Outcome != machine.Applied {
			return ipmitable.ErrField
		}
		return nil
	})
}
