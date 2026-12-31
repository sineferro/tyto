// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Log is the controller's event log and the clock that dates it, as the commands of the system event log read and write them.
type Log interface {
	EventLog() ipmitable.EventLog
	// AddRecord appends the record of an event, under an id and at a time of the log's own.
	AddRecord(r sel.Record) (id uint16, err error)
	// DropRecord is refused as AddRecord is, but for a want of room, and stores nothing.
	DropRecord() error
	ClearLog() error
	Clock() time.Time
	// SetClock sets the clock. The zero time is none, and is refused once the clock may be set at all.
	SetClock(t time.Time) error
}

var logCommands = map[ipmi.Command]entry{
	{NetFn: netFnStorage, Number: 0x40}: {ipmi.PrivilegeUser, (*call).logInfo},
	{NetFn: netFnStorage, Number: 0x42}: {ipmi.PrivilegeUser, (*call).reserveLog},
	{NetFn: netFnStorage, Number: 0x43}: {ipmi.PrivilegeUser, (*call).logEntry},
	{NetFn: netFnStorage, Number: 0x44}: {ipmi.PrivilegeOperator, (*call).addLogEntry},
	{NetFn: netFnStorage, Number: 0x47}: {ipmi.PrivilegeOperator, (*call).clearLog},
	{NetFn: netFnStorage, Number: 0x48}: {ipmi.PrivilegeUser, (*call).logTime},
	{NetFn: netFnStorage, Number: 0x49}: {ipmi.PrivilegeOperator, (*call).setLogTime},
}

// logInfo is Get SEL Info.
func (c *call) logInfo(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var i ipmitable.EventLogInfo
	if code := c.ask(s, func(t Table) error { i = t.EventLog().Info(); return nil }); code != 0 {
		return code, nil
	}
	const version, reserves, overflow = 0x51, 1 << 1, 1 << 7
	const plenty = 0xffff // of free space: that much or more
	out := []byte{version}
	out = binary.LittleEndian.AppendUint16(out, uint16(min(i.Entries, math.MaxUint16))) //nolint:gosec // within it
	out = binary.LittleEndian.AppendUint16(out, plenty)
	out = binary.LittleEndian.AppendUint32(out, sel.Timestamp(i.Added))
	out = binary.LittleEndian.AppendUint32(out, sel.Timestamp(i.Erased))
	support := byte(reserves)
	if i.Overflow {
		support |= overflow
	}
	return 0, append(out, support)
}

// reserveLog is Reserve SEL, which cancels the reservation before it.
func (c *call) reserveLog(_ *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	c.e.logReserved = c.e.reservation()
	return 0, binary.LittleEndian.AppendUint16(nil, c.e.logReserved)
}

// logEntry is Get SEL Entry. A reservation is judged where one is given, and no part needs one.
func (c *call) logEntry(s *session, data []byte) (uint8, []byte) {
	if len(data) != 6 {
		return c.e.cfg.codes.Length, nil
	}
	const whole = 0xff
	offset, count := data[4], data[5]
	if c.e.cfg.whole && (offset != 0 || count != whole) {
		return tooLong, nil
	}
	if id := binary.LittleEndian.Uint16(data); id != 0 && id != c.e.logReserved {
		return noReservation, nil
	}
	var r sel.Record
	var next uint16
	var held bool
	if code := c.ask(s, func(t Table) error {
		r, next, held = t.EventLog().Entry(binary.LittleEndian.Uint16(data[2:]))
		return nil
	}); code != 0 {
		return code, nil
	}
	switch {
	case !held:
		return notPresent, nil
	case count == whole:
		offset = 0
	case int(offset) >= len(r) || int(count) > len(r):
		return c.e.cfg.codes.Field, nil
	}
	return 0, append(binary.LittleEndian.AppendUint16(nil, next), part(r[:], offset, count)...)
}

// addLogEntry is Add SEL Entry, which cancels the reservation whatever comes of it. The log keeps events alone, and a client that
// adds another record is not told that it is gone.
func (c *call) addLogEntry(s *session, data []byte) (uint8, []byte) {
	var r sel.Record
	if copy(r[:], data) != len(data) || len(data) != len(r) {
		return c.e.cfg.codes.Length, nil
	}
	c.e.logReserved = 0
	id, drops := r.ID(), c.e.cfg.drops
	if drops {
		id = ipmitable.LastEvent
	}
	if code := c.ask(s, func(t Table) (err error) {
		if drops || !r.OfEvent() {
			return t.DropRecord()
		}
		id, err = t.AddRecord(r)
		return err
	}); code != 0 {
		return code, nil
	}
	return 0, binary.LittleEndian.AppendUint16(nil, id)
}

// clearLog is Clear SEL, which is done as it is asked for, so that its status is never of one under way. It takes what the log
// has by then, and cancels the reservation once it has.
func (c *call) clearLog(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 6 {
		return e.cfg.codes.Length, nil
	}
	const initiate, status, erased = 0xaa, 0, 1
	op := data[5]
	if string(data[2:5]) != "CLR" || op != initiate && op != status {
		return e.cfg.codes.Field, nil
	}
	if id := binary.LittleEndian.Uint16(data); id == 0 || id != e.logReserved {
		return noReservation, nil
	}
	if op == initiate {
		if code := c.ask(s, Table.ClearLog); code != 0 {
			return code, nil
		}
		e.logReserved = 0
	}
	return 0, []byte{erased}
}

// logTime is Get SEL Time.
func (c *call) logTime(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var now time.Time
	if code := c.ask(s, func(t Table) error { now = t.Clock(); return nil }); code != 0 {
		return code, nil
	}
	return 0, binary.LittleEndian.AppendUint32(nil, sel.Timestamp(now))
}

// setLogTime is Set SEL Time.
func (c *call) setLogTime(s *session, data []byte) (uint8, []byte) {
	if len(data) != 4 {
		return c.e.cfg.codes.Length, nil
	}
	at, ok := sel.Timed(binary.LittleEndian.Uint32(data))
	if !ok {
		at = time.Time{}
	}
	return c.ask(s, func(t Table) error { return t.SetClock(at) }), nil
}
