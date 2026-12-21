// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// sensorHook is the id that the sensors of IPMI follow the machine under. A machine tells its hooks in the order of their ids,
// and what the sensors read is what the controller's own has it believe.
const sensorHook = string(answerer.BMC) + ".sensors"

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
	errNoPart   = errors.New("a part that the hardware does not have")
	errNoSource = errors.New("nothing that the machine can hold")
	errNoWord   = errors.New("a text that the source never has")
	errFixed    = errors.New("a signal fixed in exponent form, which no number of IPMI holds")
)

// ipmiRecords are the sensor data records of the BMC at the model's level, none where it serves no IPMI.
func (mo *model) ipmiRecords() ([]platform.StoredRecord, error) {
	set := mo.ipmi()
	if set == nil {
		return nil, nil
	}
	sdr, err := set.Records()
	if err != nil {
		return nil, modelRefused(stepIPMI, err)
	}
	return sdr, nil
}

// ipmiSensors are the sensors of the records that have a reading.
func (mo *model) ipmiSensors(sdr []platform.StoredRecord) ([]controller.Sensor, error) {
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
func (mo *model) bound(r platform.StoredRecord) (s controller.Sensor, key string, err error) {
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
	source := generate.Source(r.Reading.Source)
	var known []string
	if part, ok := source.Part(); ok {
		if _, ok := mo.pl.Hardware.Components[part]; !ok {
			return s, "source", errNoPart
		}
		s.Part, known = part, []string{controller.PartPresent, controller.PartAbsent}
	} else {
		k, _ := source.Key()
		if !mo.m.MayHold(k) { // and not what it holds now, which a node that starts again after a crash may find gone
			return s, "source", errNoSource
		}
		if mo.fixed(k) {
			return s, "source", errFixed
		}
		s.Key, known = k, machine.StateWords(k)
	}
	for _, word := range slices.Sorted(maps.Keys(s.Words)) {
		if known != nil && !slices.Contains(known, word) {
			return s, "states", errNoWord
		}
	}
	return s, "", nil
}

// fixed says whether k is the quantity of a signal fixed in exponent form.
func (mo *model) fixed(k machine.Key) bool {
	if k.Class() != machine.QuantityKey {
		return false
	}
	_, ok := signal.Fixed(mo.pl.Hardware.Signals[k.Name()].From)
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

// sensorRows say which records answer the same whatever the machine does, by their ids: those whose sensors have a value that
// never changes, those whose sensors have no reading, and those that are only bytes.
func sensorRows(sdr []platform.StoredRecord) []profile.Sourced {
	var constant, without, raw []string
	for _, r := range sdr {
		id := fmt.Sprintf("%#04x", r.ID)
		switch {
		case r.Record == nil:
			raw = append(raw, id)
		case r.Reading != nil && r.Reading.Value != nil:
			constant = append(constant, id)
		case r.Reading == nil && records.SensorOf(r.Record) != nil:
			without = append(without, id)
		}
	}
	var out []profile.Sourced
	for _, l := range []struct {
		name string
		ids  []string
	}{{"constant readings", constant}, {"sensors without a reading", without}, {"records of bytes alone", raw}} {
		if l.ids != nil {
			out = append(out, profile.Sourced{Name: "IPMI " + l.name, Value: "of records " + strings.Join(l.ids, ", "),
				From: profile.Manual})
		}
	}
	return out
}
