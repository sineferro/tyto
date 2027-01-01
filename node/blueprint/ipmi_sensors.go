// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// ReadingError is a record of the BMC's whose sensors are stated to read what the machine can never have: the set by its id, the
// record's place in it, and the key of its reading that is at fault.
type ReadingError struct {
	Set    string
	Record int
	Key    string
	Err    error
}

func (e *ReadingError) Error() string {
	return fmt.Sprintf("controllers/%s.yaml: /ipmi/sdr/%d/reading/%s: %v", e.Set, e.Record, e.Key, e.Err)
}

func (e *ReadingError) Unwrap() error { return e.Err }

var (
	errNoSource = errors.New("nothing that the machine can hold")
	errNoWord   = errors.New("a text that the source never has")
	errFixed    = errors.New("a signal fixed in exponent form, which no number of IPMI holds")
)

// ipmiRecords are the sensor data records of the BMC at the model's level, none where it serves no IPMI.
func (mo *Model) ipmiRecords() ([]platform.StoredRecord, error) {
	set := mo.ipmi()
	if set == nil {
		return nil, nil
	}
	sdr, err := set.RecordsAt(func(k statekey.Key) string { // as the metal has them, whatever was changed since
		signal, limit, _ := statekey.CutLimit(k.Name())
		if v, changed := mo.Machine.View().Value(statekey.MetalLimit(signal, limit)); changed {
			number, _ := statekey.Metal(v.Text)
			return number
		}
		v, _ := mo.Machine.View().Value(k)
		return v.Text
	})
	if err != nil {
		return nil, modelRefused(stepIPMI, err)
	}
	return sdr, nil
}

// rangesOf are from the lowest to the highest reading that the records of set have for each signal, and the widest hysteresis.
func rangesOf(set *platform.IPMI) map[string]machine.Range {
	if set == nil {
		return nil
	}
	sdr, _ := set.Records() // whose error the composition of the node's controllers gives
	out := map[string]machine.Range{}
	for _, r := range sdr {
		full, is := r.Record.(*records.Full)
		if r.Reading == nil || !is || !full.HasThresholds() {
			continue
		}
		k, ok := quantity.Source(r.Reading.Source).Key()
		if !ok || k.Class() != statekey.QuantityKey {
			continue
		}
		for raw := range 256 {
			v, err := full.Reading(uint8(raw))
			if err != nil {
				continue
			}
			n := int64(math.Round(min(max(v*signal.Unit, -signal.Max), signal.Max)))
			has, held := out[k.Name()]
			if !held {
				has = machine.Range{Low: n, High: n}
			}
			has.Low, has.High = min(has.Low, n), max(has.High, n)
			out[k.Name()] = has
		}
		if text, ok := platform.HysteresisText(full, math.MaxUint8); ok && full.Capabilities.HysteresisSupport != 0 {
			has, widest := out[k.Name()], platform.LimitNumber{Text: text}
			has.Hysteresis = max(has.Hysteresis, widest.Value())
			out[k.Name()] = has
		}
	}
	return out
}

// ipmiSensors are the sensors of the records that have a reading.
func (mo *Model) ipmiSensors(sdr []platform.StoredRecord) ([]controller.Sensor, error) {
	var out []controller.Sensor
	for n, r := range sdr {
		if r.Reading == nil {
			continue
		}
		s, key, err := mo.bound(r)
		if err != nil {
			return nil, modelRefused(stepIPMI, &ReadingError{mo.pl.Sets[string(answerer.BMC)].ID, n, key, err})
		}
		out = append(out, s)
	}
	return out, nil
}

// bound is the sensors of r, over what their reading names of the machine. A refusal comes with the key at fault.
func (mo *Model) bound(r platform.StoredRecord) (s controller.Sensor, key string, err error) {
	for _, k := range records.Keys(r.Record) {
		id, _ := k.ID()
		s.IDs = append(s.IDs, id)
	}
	s.Full, _ = r.Record.(*records.Full)
	if v := r.Reading.Value; v != nil {
		if records.SensorOf(r.Record).HasThresholds() {
			s.Raw = uint8(*v & 0xff)
		} else {
			s.States = *v
		}
		return s, "", nil
	}
	s.Words = r.Reading.States
	source := quantity.Source(r.Reading.Source)
	var known []string
	if part, ok := source.Part(); ok {
		s.Part, known = part, []string{controller.PartPresent, controller.PartAbsent}
	} else {
		k, _ := source.Key()
		if !mo.Machine.MayHold(k) { // and not what it holds now, which a node that starts again after a crash may find gone
			return s, "source", errNoSource
		}
		if fixed(&mo.pl.Hardware, k) {
			return s, "source", errFixed
		}
		s.Key, known = k, statekey.States(k)
		if k.Class() == statekey.QuantityKey && s.Full != nil && s.Full.HasThresholds() {
			rule, _ := mo.pl.Hardware.LimitsOf(k.Name())
			for _, l := range rule.Stated() {
				s.Limits[platform.ThresholdBit(l.Limit)] = statekey.Limit(k.Name(), l.Limit)
			}
			if l, ok := mo.recorded[k.Name()]; ok && sameRecord(l.record, s.Full) {
				s.Recorded = true
				for _, word := range statekey.Limits {
					if bit := platform.ThresholdBit(word); s.Full.Compared()>>bit&1 != 0 {
						s.Limits[bit] = statekey.Limit(k.Name(), word)
					}
				}
			}
		}
	}
	for _, word := range slices.Sorted(maps.Keys(s.Words)) {
		if known != nil && !slices.Contains(known, word) {
			return s, "states", errNoWord
		}
	}
	return s, "", nil
}

// fixed says whether k is the quantity of a signal fixed in exponent form.
func fixed(hw *platform.Hardware, k statekey.Key) bool {
	if k.Class() != statekey.QuantityKey {
		return false
	}
	_, ok := signal.Fixed(hw.Signals[k.Name()].From)
	return ok
}

// claimed is what the controller says it is, with what tyto serves of set as its support where its family states none: the
// repository, the event log and the FRU inventory devices only where there are any. An event log it never claims where set has
// none, whatever the family states.
func claimed(d profile.IPMIDevice, set *platform.IPMI) profile.IPMIDevice {
	if d.Support != nil {
		if set.SEL == nil {
			d.Support = slices.DeleteFunc(slices.Clone(d.Support), func(s profile.DeviceSupport) bool {
				return s == profile.SELDevice
			})
		}
		return d
	}
	d.Support = []profile.DeviceSupport{profile.SensorDevice}
	if len(set.SDR) > 0 {
		d.Support = append(d.Support, profile.SDRRepository)
	}
	if set.SEL != nil {
		d.Support = append(d.Support, profile.SELDevice)
	}
	if len(set.FRU) > 0 {
		d.Support = append(d.Support, profile.FRUDevice)
	}
	d.Support = append(d.Support, profile.ChassisDevice)
	return d
}
