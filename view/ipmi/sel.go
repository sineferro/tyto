// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/sel"
)

// Log is the controller's event log and the clock that dates it, as the commands of the system event log read and write them.
type Log interface {
	// EventLog is the log, and how often it has changed, whoever changed it. The changes are those of the log as it is, also
	// where the log is told of as it was.
	EventLog() (log sel.Log, changes uint64)
	// AddRecord appends a record, of a type that is Known, under an id and at a time of the log's own.
	AddRecord(r sel.Record) (id uint16, err error)
	// ClearLog clears the log where it has changed as often as that still.
	ClearLog(changes uint64) error
	Clock() time.Time
	SetClock(t time.Time) error
}

var logCommands = map[Command]entry{
	{netFnStorage, 0x40}: {ipmi.PrivilegeUser, (*call).logInfo},
	{netFnStorage, 0x42}: {ipmi.PrivilegeUser, (*call).reserveLog},
	{netFnStorage, 0x43}: {ipmi.PrivilegeUser, (*call).logEntry},
	{netFnStorage, 0x44}: {ipmi.PrivilegeOperator, (*call).addLogEntry},
	{netFnStorage, 0x47}: {ipmi.PrivilegeOperator, (*call).clearLog},
	{netFnStorage, 0x48}: {ipmi.PrivilegeUser, (*call).logTime},
	{netFnStorage, 0x49}: {ipmi.PrivilegeOperator, (*call).setLogTime},
}

// noSuchRecordType is the completion code that IPMI fixes for an Add SEL Entry of a type that there is none of.
const noSuchRecordType = 0x80

// logReservation is the reservation of the event log, id 0 for none. It holds until the log changes.
type logReservation struct {
	id      uint16
	changes uint64
}

// holdsLog says whether id is the reservation in force of a log that has changed so often.
func (e *Engine) holdsLog(id uint16, changes uint64) bool {
	return id != 0 && e.logReserved == logReservation{id, changes}
}

// logInfo is Get SEL Info.
func (c *call) logInfo(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var i sel.Info
	code := c.ask(s, func(t Table) error { l, _ := t.EventLog(); i = l.Info(); return nil })
	const version, reserves, overflow = 0x51, 1 << 1, 1 << 7
	most := func(n int) uint16 { return uint16(min(n, math.MaxUint16)) } //nolint:gosec // within it
	out := []byte{version}
	out = binary.LittleEndian.AppendUint16(out, most(i.Entries))
	out = binary.LittleEndian.AppendUint16(out, most(i.Free*len(sel.Record{})))
	out = binary.LittleEndian.AppendUint32(out, sel.Timestamp(i.Added))
	out = binary.LittleEndian.AppendUint32(out, sel.Timestamp(i.Erased))
	support := byte(reserves)
	if i.Overflow {
		support |= overflow
	}
	return code, append(out, support)
}

// reserveLog is Reserve SEL, which cancels the reservation before it.
func (c *call) reserveLog(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var changes uint64
	if code := c.ask(s, func(t Table) error { _, changes = t.EventLog(); return nil }); code != 0 {
		return code, nil
	}
	c.e.logReserved = logReservation{c.e.reservation(), changes}
	return 0, binary.LittleEndian.AppendUint16(nil, c.e.logReserved.id)
}

// logEntry is Get SEL Entry. A reservation is judged where one is given, and needed from past the first byte.
func (c *call) logEntry(s *session, data []byte) (uint8, []byte) {
	if len(data) != 6 {
		return c.e.cfg.codes.Length, nil
	}
	var changes uint64
	var r sel.Record
	var next uint16
	var held bool
	if code := c.ask(s, func(t Table) error {
		var l sel.Log
		l, changes = t.EventLog()
		r, next, held = l.Entry(binary.LittleEndian.Uint16(data[2:]))
		return nil
	}); code != 0 {
		return code, nil
	}
	reservation, offset := binary.LittleEndian.Uint16(data), data[4]
	switch {
	case (reservation != 0 || offset != 0) && !c.e.holdsLog(reservation, changes):
		return noReservation, nil
	case !held:
		return notPresent, nil
	case int(offset) >= len(r):
		return pastTheEnd, nil
	}
	return 0, append(binary.LittleEndian.AppendUint16(nil, next), part(r[:], offset, data[5])...)
}

// addLogEntry is Add SEL Entry.
func (c *call) addLogEntry(s *session, data []byte) (uint8, []byte) {
	var r sel.Record
	if copy(r[:], data) != len(data) || len(data) != len(r) {
		return c.e.cfg.codes.Length, nil
	}
	if !r.Known() {
		return noSuchRecordType, nil
	}
	var id uint16
	if code := c.ask(s, func(t Table) (err error) { id, err = t.AddRecord(r); return err }); code != 0 {
		return code, nil
	}
	return 0, binary.LittleEndian.AppendUint16(nil, id)
}

// clearLog is Clear SEL, which is done as it is asked for, so that its status is never of one under way.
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
	id, reserved := binary.LittleEndian.Uint16(data), e.logReserved
	if code := c.ask(s, func(t Table) error {
		if id == 0 || id != reserved.id {
			return ipmi.ErrReservation
		}
		if op == initiate {
			return t.ClearLog(reserved.changes)
		}
		if _, changes := t.EventLog(); changes != reserved.changes {
			return ipmi.ErrReservation
		}
		return nil
	}); code != 0 {
		return code, nil
	}
	return 0, []byte{erased}
}

// logTime is Get SEL Time.
func (c *call) logTime(s *session, data []byte) (uint8, []byte) {
	if len(data) != 0 {
		return c.e.cfg.codes.Length, nil
	}
	var now time.Time
	code := c.ask(s, func(t Table) error { now = t.Clock(); return nil })
	return code, binary.LittleEndian.AppendUint32(nil, sel.Timestamp(now))
}

// setLogTime is Set SEL Time.
func (c *call) setLogTime(s *session, data []byte) (uint8, []byte) {
	if len(data) != 4 {
		return c.e.cfg.codes.Length, nil
	}
	at, ok := sel.Timed(binary.LittleEndian.Uint32(data))
	if !ok {
		return c.e.cfg.codes.Field, nil
	}
	return c.ask(s, func(t Table) error { return t.SetClock(at) }), nil
}
