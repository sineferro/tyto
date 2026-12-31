// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"slices"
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
	// there are any, the status is of those that the machine is past, and nothing is compared here.
	Limits [6]statekey.Key
	Raw    uint8
	States uint16
}

// The words for the presence of a part.
const (
	PartPresent = "present"
	PartAbsent  = "absent"
)

// sensors are what the sensors of IPMI read, and the comparison status of each with its hysteresis. They follow the machine
// as the controller believes it, at each of its steps and not as someone asks, so the status is the same whoever asked and
// when: that of the values it was sampled at. A reading that is not valid ends what the status remembers, and so does a reset
// of the controller, which remembers nothing until it has booted, and nothing then of its boot.
type sensors struct {
	m   machine.Machine
	now atomic.Pointer[ipmitable.SensorReadings]
	// limits are the sensors whose thresholds are limits of the machine, by each of their ids. Nothing changes them, so that a
	// request reads them beside a step of the machine.
	limits map[ipmi.SensorID]converted

	mu    sync.Mutex
	list  []sensor
	at    time.Time // the machine's last step
	until time.Time // the end of the boot under way, zero once a step has been judged that is past it
}

// converted is a sensor with what turns a number at its Key into a raw value, nil where that holds none.
type converted struct {
	Sensor
	raw *records.Inverse
}

type sensor struct {
	converted
	text   string // the number that was last turned into a raw value, and that value
	last   uint8
	status uint8 // the comparison status, which the next one depends on
	reads  ipmitable.SensorReading
}

func newSensors(m machine.Machine, stated []Sensor) (*sensors, error) {
	if len(stated) == 0 {
		return nil, nil
	}
	h := &sensors{m: m, list: make([]sensor, len(stated)), at: m.View().Now(), limits: map[ipmi.SensorID]converted{}}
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
	snap, booting := h.m.View(), !h.until.IsZero()
	if !h.at.Before(h.until) {
		h.until = time.Time{}
	}
	changed := h.now.Load() == nil
	for i := range h.list {
		s := &h.list[i]
		if booting {
			s.status = 0
		}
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
			s.status = 0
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
	case s.compares():
		s.status = s.Full.Compare(r.Raw, s.status)
		r.States = uint16(s.status)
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
func (h *sensors) Took(_ machine.Command, at time.Time, _ []statekey.Key, _ machine.Instant,
	_ func(machine.Command) machine.Result) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at = at
}

// Shown follows machine.Hook.
func (h *sensors) Shown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.follow()
}

// restart has the sensors remember nothing until the controller has booted.
func (h *sensors) restart(until time.Time) { h.set(nil, until) }

// takeOn has the sensors go on from those of the controller that this one replaces, each from the one of its id where that read
// the same thing by the same factors and has the same thresholds: the status of another says nothing of this one.
func (h *sensors) takeOn(from *sensors) {
	if h == nil || from == nil {
		return
	}
	var held []SensorStatus
	from.mu.Lock()
	until := from.until
	for i := range h.list {
		s := &h.list[i].Sensor // which nothing changes
		n := slices.IndexFunc(from.list, func(o sensor) bool { return o.IDs[0] == s.IDs[0] })
		if n >= 0 && s.like(&from.list[n].Sensor) {
			held = append(held, SensorStatus{s.IDs[0], from.list[n].status})
		}
	}
	from.mu.Unlock()
	h.set(held, until)
}

func (s *Sensor) like(o *Sensor) bool {
	return s.Key == o.Key && s.Raw == o.Raw && s.compares() && o.compares() && s.Full.Factors == o.Full.Factors &&
		s.Full.Thresholds == o.Full.Thresholds
}

func (s *Sensor) compares() bool { return s.Full != nil && s.Full.HasThresholds() && !s.limited() }

func (s *Sensor) limited() bool { return s.Limits != [6]statekey.Key{} }

// SensorStatus is the comparison status of a sensor that compares its reading with thresholds.
type SensorStatus struct {
	ID     ipmi.SensorID
	Status uint8
}

// held is the status of each sensor that is past a threshold, in the order of their records.
func (h *sensors) held() []SensorStatus {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []SensorStatus
	for _, s := range h.list {
		if s.status != 0 {
			out = append(out, SensorStatus{s.IDs[0], s.status})
		}
	}
	return out
}

// check takes what held could give: of sensors that compare, each once, and the thresholds that it compares with.
func (h *sensors) check(held []SensorStatus) error {
	if h == nil && held != nil {
		return ErrDurable
	}
	seen := map[ipmi.SensorID]bool{}
	for _, k := range held {
		n := slices.IndexFunc(h.list, func(s sensor) bool { return s.IDs[0] == k.ID && s.compares() })
		if n < 0 || seen[k.ID] || k.Status == 0 || k.Status&^h.list[n].Full.Compared() != 0 {
			return ErrDurable
		}
		seen[k.ID] = true
	}
	return nil
}

// set has the sensors of held go on from its status and the others from none, or where until is not zero has them remember
// nothing until then.
func (h *sensors) set(held []SensorStatus, until time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.until = until
	for i := range h.list {
		s := &h.list[i]
		s.status = 0
		if n := slices.IndexFunc(held, func(k SensorStatus) bool { return k.ID == s.IDs[0] }); n >= 0 {
			s.status = held[n].Status
		}
	}
	h.follow()
}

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
