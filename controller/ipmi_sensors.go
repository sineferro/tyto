// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// Sensor is one or more sensors of IPMI that read one thing.
type Sensor struct {
	IDs []ipmi.SensorID
	// Full turns a number at Key into a raw value, and where it has thresholds compares that with them. It is nil for a sensor
	// that does neither.
	Full *records.Full
	// Key is of the number or the word of the machine that is read, and Part the part whose presence is, as PartPresent or
	// PartAbsent. Where both are empty the sensor always reads Raw and States.
	Key   statekey.Key
	Part  string
	Words map[string]uint16 // the states asserted by each word
	// Limits are the limits of the machine that the thresholds are, by their bits in the comparison status, "" for none. Where
	// there are any, the status is of those that the machine is past. A sensor without any that has thresholds compares them
	// here, and remembers for their hysteresis what it was past.
	Limits   [6]statekey.Key
	Recorded bool // the limits are the thresholds of the record
	Raw      uint8
	States   uint16
}

// The words for the presence of a part.
const (
	PartPresent = "present"
	PartAbsent  = "absent"
)

// sensors are what the sensors of IPMI read. They follow the machine as the controller believes it, at each of its steps and
// not as someone asks, so that a stale surface has what was read when it went stale.
type sensors struct {
	m   machine.Machine
	now atomic.Pointer[ipmitable.SensorReadings]
	// limits are the sensors whose thresholds are limits of the machine, by each of their ids. Nothing changes them, so that a
	// request reads them beside a step of the machine.
	limits map[ipmi.SensorID]converted

	mu   sync.Mutex
	list []sensor
}

// converted is a sensor with what turns a number at its Key into a raw value, nil where that holds none.
type converted struct {
	Sensor
	raw *records.Inverse
}

type sensor struct {
	converted
	text  string // the number that was last turned into a raw value, and that value
	last  uint8
	reads ipmitable.SensorReading
}

func newSensors(m machine.Machine, stated []Sensor) (*sensors, error) {
	if len(stated) == 0 {
		return nil, nil
	}
	h := &sensors{m: m, list: make([]sensor, len(stated)), limits: map[ipmi.SensorID]converted{}}
	for i, s := range stated {
		h.list[i].Sensor = s
		if s.Key.Class() != statekey.QuantityKey {
			continue
		}
		v, err := s.Full.Inverse()
		if err != nil {
			return nil, err
		}
		h.list[i].raw = v
		for _, id := range s.IDs {
			if s.limited() {
				h.limits[id] = h.list[i].converted
			}
		}
	}
	h.follow()
	return h, nil
}

// follow reads each sensor from the machine as it is. A machine that has not changed since changes nothing. h.mu is held, or h
// is no one else's yet.
func (h *sensors) follow() {
	snap := h.m.View()
	changed := h.now.Load() == nil
	for i := range h.list {
		s := &h.list[i]
		r := s.read(snap)
		changed, s.reads = changed || r != s.reads, r
	}
	if !changed {
		return
	}
	out := make(ipmitable.SensorReadings, len(h.list))
	for _, s := range h.list {
		for _, id := range s.IDs {
			out[id] = s.reads
		}
	}
	h.now.Store(&out)
}

func (s *sensor) read(snap machine.Instant) ipmitable.SensorReading {
	r := ipmitable.SensorReading{Raw: s.Raw, States: s.States, Valid: true}
	switch {
	case s.Part != "":
		word := PartPresent
		if goneIn(s.Part, snap) {
			word = PartAbsent
		}
		r.States = s.Words[word]
	case s.Key != "":
		v, ok := snap.Value(s.Key)
		if !ok || v.Validity != machine.Valid || s.raw != nil && !s.convert(v.Text) {
			return ipmitable.SensorReading{}
		}
		r.Raw, r.States = s.last, s.Words[v.Text]
	}
	switch {
	case s.limited():
		r.States = 0
		for bit, k := range s.Limits {
			if _, past := snap.Value(k); past && k != "" {
				r.States |= 1 << bit
			}
		}
	case s.Full != nil && s.Full.HasThresholds():
		r.States = uint16(s.Full.Compare(r.Raw, uint8(s.reads.States&0xff)))
	}
	return r
}

// convert has s hold the raw value of a number, and says whether it is one.
func (s *sensor) convert(text string) bool {
	if text == s.text {
		return text != ""
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return false
	}
	raw, err := s.raw.Raw(v)
	if err != nil {
		return false
	}
	s.text, s.last = text, raw
	return true
}

// Take follows machine.Hook: a sensor stands in the way of nothing.
func (h *sensors) Take([]machine.Asked, time.Time) ([]int, func()) { return nil, nil }

// Took follows machine.Hook.
func (h *sensors) Took(machine.Command, time.Time, []statekey.Key, machine.Instant, func(machine.Command) machine.Result) {
}

// Shown follows machine.Hook.
func (h *sensors) Shown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.follow()
}

// forget has the sensors that compare their own thresholds judge the machine as it is, with nothing of what they were past.
func (h *sensors) forget() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.list {
		h.list[i].reads = ipmitable.SensorReading{}
	}
	h.follow()
}

func (s *Sensor) limited() bool { return s.Limits != [6]statekey.Key{} }

// Readings are what the sensors read now. A nil h has none.
func (h *sensors) Readings() ipmitable.SensorReadings {
	if h == nil {
		return nil
	}
	return *h.now.Load()
}

// SensorHook is what has the sensors of IPMI follow the machine, once the machine is given it under an id that sorts after the
// controller's own hook, whose beliefs they read; nil where there are none.
func (i *IPMI) SensorHook() machine.Hook {
	if i.sensors == nil {
		return nil
	}
	return i.sensors
}

// Readings are what the sensors read, all at one instant.
func (i IPMITable) Readings() ipmitable.SensorReadings {
	if m := i.memory(); m != nil {
		return m.readings
	}
	return i.s.ipmi.sensors.Readings()
}
