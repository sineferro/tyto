// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Sensors is what the sensors read, as their commands tell it.
type Sensors interface {
	// Readings are those of one instant. A sensor that they do not hold has no valid reading.
	Readings() ipmitable.SensorReadings
	// Thresholds are those of a sensor of which somebody changed one, and false where they are what its record says.
	Thresholds(id ipmi.SensorID) (ipmitable.SensorThresholds, bool)
	// SetThresholds changes those of set, by their bits, and SetHysteresis both. ipmitable.ErrField is of values that the
	// sensor does not take.
	SetThresholds(id ipmi.SensorID, set uint8, raw [6]uint8) error
	SetHysteresis(id ipmi.SensorID, positive, negative uint8) error
}

// InvalidSensor is the answer of a sensor without a valid reading: a completion code, or where that is zero a raw value and
// what is said of it.
type InvalidSensor struct {
	Code, Raw             uint8
	Unavailable, Scanning bool
}

const (
	netFnSensor  = ipmi.NetFnSensor
	netFnStorage = ipmi.NetFnStorage
)

// The completion codes that IPMI fixes for the record and sensor commands.
const (
	noReservation = 0xc5
	pastTheEnd    = 0xc9
	notPresent    = 0xcb
	notOfSensor   = 0xcd
)

var sensorCommands = map[ipmi.Command]entry{
	{NetFn: netFnStorage, Number: 0x20}: {ipmi.PrivilegeUser, (*call).repositoryInfo},
	{NetFn: netFnStorage, Number: 0x22}: {ipmi.PrivilegeUser, (*call).reserveRepository},
	{NetFn: netFnStorage, Number: 0x23}: {ipmi.PrivilegeUser, (*call).record},
	{NetFn: netFnSensor, Number: 0x23}:  {ipmi.PrivilegeUser, (*call).sensorFactors},
	{NetFn: netFnSensor, Number: 0x24}:  {ipmi.PrivilegeOperator, (*call).setHysteresis},
	{NetFn: netFnSensor, Number: 0x25}:  {ipmi.PrivilegeUser, (*call).sensorHysteresis},
	{NetFn: netFnSensor, Number: 0x26}:  {ipmi.PrivilegeOperator, (*call).setThresholds},
	{NetFn: netFnSensor, Number: 0x27}:  {ipmi.PrivilegeUser, (*call).sensorThresholds},
	{NetFn: netFnSensor, Number: 0x2d}:  {ipmi.PrivilegeUser, (*call).sensorReading},
}

// repository is the sensor data record repository, which nothing changes.
type repository struct {
	records []records.Stored
	sensors map[ipmi.SensorID]int // by the sensor, its record's place among them
}

func newRepository(stored []records.Stored) repository {
	r := repository{records: stored, sensors: map[ipmi.SensorID]int{}}
	for n, s := range stored {
		if records.SensorOf(s.Record) == nil {
			continue
		}
		for _, k := range records.Keys(s.Record) {
			if id, own := k.ID(); own {
				r.sensors[id] = n
			}
		}
	}
	return r
}

// repositoryInfo is Get SDR Repository Info, of one that has no room for more and tells of no time it changed at.
func (c *call) repositoryInfo(_ *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	const version, unspecified, reserves = 0x51, 0xffffffff, 1 << 1
	out := []byte{version}
	out = binary.LittleEndian.AppendUint16(out, uint16(len(c.e.cfg.repository.records)&0xffff))
	out = binary.LittleEndian.AppendUint16(out, 0)
	out = binary.LittleEndian.AppendUint32(out, unspecified)
	out = binary.LittleEndian.AppendUint32(out, unspecified)
	return 0, append(out, reserves)
}

// reserveRepository is Reserve SDR Repository, which cancels the reservation before it.
func (c *call) reserveRepository(_ *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	c.e.reserved = c.e.reservation()
	return 0, binary.LittleEndian.AppendUint16(nil, c.e.reserved)
}

// reservation is a reservation id that was not given last, of the records of sensors and of the event log alike.
func (e *Engine) reservation() uint16 {
	if e.reservations++; e.reservations == 0 {
		e.reservations = 1
	}
	return e.reservations
}

// part is count bytes of b from offset on, which is within it, all that there are where count is 0xff.
func part(b []byte, offset, count byte) []byte {
	const whole = 0xff
	if b = b[offset:]; count != whole {
		b = b[:min(int(count), len(b))]
	}
	return b
}

// record is Get SDR. Only a read from past the first byte needs a reservation.
func (c *call) record(_ *session, data []byte) (uint8, []byte) {
	if len(data) != 6 {
		return c.e.cfg.codes.Length, nil
	}
	const first, last = 0, 0xffff
	reservation, id := binary.LittleEndian.Uint16(data), binary.LittleEndian.Uint16(data[2:])
	offset := data[4]
	if offset != 0 && (reservation == 0 || reservation != c.e.reserved) {
		return noReservation, nil
	}
	stored := c.e.cfg.repository.records
	for n, r := range stored {
		if r.ID != id && (id != first || n != 0) && (id != last || n != len(stored)-1) {
			continue
		}
		if int(offset) >= len(r.Bytes) {
			return pastTheEnd, nil
		}
		next := uint16(last)
		if n+1 < len(stored) {
			next = stored[n+1].ID
		}
		return 0, append(binary.LittleEndian.AppendUint16(nil, next), part(r.Bytes, offset, data[5])...)
	}
	return notPresent, nil
}

// sensor is the record of the sensor that a request of so many bytes names first, or the code that refuses it.
func (c *call) sensor(data []byte, size int) (r records.Stored, id ipmi.SensorID, code uint8) {
	if len(data) != size {
		return r, id, c.e.cfg.codes.Length
	}
	id = ipmi.SensorID{LUN: c.lun, Number: data[0]}
	n, ok := c.e.cfg.repository.sensors[id]
	if !ok {
		return r, id, notPresent
	}
	return c.e.cfg.repository.records[n], id, 0
}

// sensorReading is Get Sensor Reading. A sensor is scanned and sends its events, as nothing turns that off.
func (c *call) sensorReading(s *session, data []byte) (uint8, []byte) {
	r, id, code := c.sensor(data, 1)
	if code != 0 {
		return code, nil
	}
	var now ipmitable.SensorReading
	if code := c.ask(s, func(t Table) error { now = t.Readings()[id]; return nil }); code != 0 {
		return code, nil
	}
	const events, scanned, unavailable = 1 << 7, 1 << 6, 1 << 5
	const reservedStatus, reservedState = 0xc0, 0x80
	told := byte(events | scanned)
	if !now.Valid {
		v := c.e.cfg.invalid
		if v.Code != 0 {
			return v.Code, nil
		}
		now, told = ipmitable.SensorReading{Raw: v.Raw}, events
		if v.Scanning {
			told |= scanned
		}
		if v.Unavailable {
			told |= unavailable
		}
	}
	low, high := byte(now.States&0xff), byte(now.States>>8)
	if records.SensorOf(r.Record).HasThresholds() {
		return 0, []byte{now.Raw, told, reservedStatus | low}
	}
	return 0, []byte{now.Raw, told, low, reservedState | high}
}

// sensorThresholds is Get Sensor Thresholds. One that cannot be read is zero.
func (c *call) sensorThresholds(se *session, data []byte) (uint8, []byte) {
	r, id, code := c.sensor(data, 1)
	if code != 0 {
		return code, nil
	}
	s := records.SensorOf(r.Record)
	if !s.HasThresholds() {
		return notOfSensor, nil
	}
	out := make([]byte, 7)
	full, ok := r.Record.(*records.Full)
	if !ok || !readable(s.Capabilities.ThresholdAccess) {
		return 0, out
	}
	t := &full.Thresholds
	is := ipmitable.SensorThresholds{Has: everyThreshold, Raw: [6]uint8{t.LowerNonCritical, t.LowerCritical,
		t.LowerNonRecoverable, t.UpperNonCritical, t.UpperCritical, t.UpperNonRecoverable}}
	if code := c.changed(se, id, &is); code != 0 {
		return code, nil
	}
	for n, v := range is.Raw {
		if bit := byte(1) << n; s.ReadingMask&uint16(bit) != 0 && is.Has&bit != 0 {
			out[0], out[n+1] = out[0]|bit, v
		}
	}
	return 0, out
}

const everyThreshold = 0x3f

// changed has is be the thresholds of a sensor where somebody changed one.
func (c *call) changed(s *session, id ipmi.SensorID, is *ipmitable.SensorThresholds) uint8 {
	return c.ask(s, func(t Table) error {
		if now, changed := t.Thresholds(id); changed {
			*is = now
		}
		return nil
	})
}

// setThresholds is Set Sensor Thresholds, of those that the record says can be set.
func (c *call) setThresholds(s *session, data []byte) (uint8, []byte) {
	r, id, code := c.sensor(data, 8)
	if code != 0 {
		return code, nil
	}
	of := records.SensorOf(r.Record)
	if _, full := r.Record.(*records.Full); !full || !of.HasThresholds() || of.Capabilities.ThresholdAccess != settable {
		return notOfSensor, nil
	}
	set := data[1]
	if set&^(uint8(of.ReadingMask>>8)&everyThreshold) != 0 {
		return c.e.cfg.codes.Field, nil
	}
	return c.ask(s, func(t Table) error { return t.SetThresholds(id, set, [6]uint8(data[2:])) }), nil
}

// setHysteresis is Set Sensor Hysteresis. Its second byte is reserved.
func (c *call) setHysteresis(s *session, data []byte) (uint8, []byte) {
	r, id, code := c.sensor(data, 4)
	if code != 0 {
		return code, nil
	}
	of := records.SensorOf(r.Record)
	if _, full := r.Record.(*records.Full); !full || !of.HasThresholds() || of.Capabilities.HysteresisSupport != settable {
		return notOfSensor, nil
	}
	return c.ask(s, func(t Table) error { return t.SetHysteresis(id, data[2], data[3]) }), nil
}

// readable says whether thresholds or hysteresis of an access or a support can be read, and perhaps set.
func readable(support uint8) bool { return support == 1 || support == settable }

// settable is the access or the support of thresholds or hysteresis that can be read and set.
const settable = 2

// sensorHysteresis is Get Sensor Hysteresis. Its second byte is reserved.
func (c *call) sensorHysteresis(se *session, data []byte) (uint8, []byte) {
	r, id, code := c.sensor(data, 2)
	if code != 0 {
		return code, nil
	}
	s := records.SensorOf(r.Record)
	switch {
	case !s.HasThresholds():
		return notOfSensor, nil
	case !readable(s.Capabilities.HysteresisSupport):
		return 0, []byte{0, 0}
	}
	is := ipmitable.SensorThresholds{Positive: s.PositiveHysteresis, Negative: s.NegativeHysteresis}
	if code := c.changed(se, id, &is); code != 0 {
		return code, nil
	}
	return 0, []byte{is.Positive, is.Negative}
}

// sensorFactors is Get Sensor Reading Factors, which are those of the record for every reading.
func (c *call) sensorFactors(_ *session, data []byte) (uint8, []byte) {
	r, _, code := c.sensor(data, 2)
	if code != 0 {
		return code, nil
	}
	const noAnalog = 3
	if full, ok := r.Record.(*records.Full); !ok || full.Format == noAnalog {
		return notOfSensor, nil
	}
	const from, to, direction = 24, 30, 0x03
	out := append([]byte{data[1]}, r.Bytes[from:to]...)
	out[5] &^= direction
	return 0, out
}
