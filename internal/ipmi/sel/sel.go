// SPDX-License-Identifier: BSD-3-Clause

// Package sel is the records of the system event log of IPMI, and what one says of an event.
package sel

import (
	"encoding/binary"
	"math"
	"slices"
	"strconv"
	"time"
)

// Record is a record of the system event log, as Get SEL Entry gives it.
type Record [16]byte

// The types of a Record that there are: an event, and from firstOEM on the records of OEMs, of which those before
// firstUntimed hold a time as an event does.
const (
	eventRecord  = 0x02
	firstOEM     = 0xc0
	firstUntimed = 0xe0
)

const eventRevision = 0x04 // of the messages of IPMI v1.5 and v2.0

// The most that a timestamp says, and what one says that tells of no time.
const (
	lastTime = math.MaxUint32 - 1
	noTime   = math.MaxUint32
)

// Known says whether the record is of a type that there is.
func (r Record) Known() bool { return r[2] == eventRecord || r.OEM() }

// OEM says whether the record is an OEM's, whose bytes but the type, and the time where it has one, are its own.
func (r Record) OEM() bool { return r[2] >= firstOEM }

// Own are the bytes that only an OEM can read of a record of its own.
func (r Record) Own() []byte {
	if r[2] < firstUntimed {
		return r[7:]
	}
	return r[3:]
}

// Logged is the record as the log holds it, under an id, and at a time unless it is of a type that has none.
func (r Record) Logged(id uint16, at time.Time) Record {
	if r[2] < firstUntimed {
		binary.LittleEndian.PutUint32(r[3:], Timestamp(at))
	}
	return r.Under(id)
}

// Under is the record under an id.
func (r Record) Under(id uint16) Record {
	binary.LittleEndian.PutUint16(r[:], id)
	return r
}

// ID is the id of the record.
func (r Record) ID() uint16 { return binary.LittleEndian.Uint16(r[:]) }

// Time is when the record, of a type that has a time, was logged, and whether it says so.
func (r Record) Time() (time.Time, bool) { return Timed(binary.LittleEndian.Uint32(r[3:])) }

// Timestamp is t in the seconds that IPMI counts, the nearest that it can say, and for the zero Time that there is none.
func Timestamp(t time.Time) uint32 {
	if t.IsZero() {
		return noTime
	}
	return uint32(min(max(t.Unix(), 0), lastTime)) //nolint:gosec // within it
}

// Timed is the time that a timestamp says, and whether it says one.
func Timed(stamp uint32) (time.Time, bool) { return time.Unix(int64(stamp), 0).UTC(), stamp != noTime }

// Event is what a record of an event says, but for its id and its time.
type Event struct {
	Generator                           uint16 // its first byte the low one
	SensorType, SensorNumber, EventType uint8
	Deassert                            bool
	Data                                [3]byte
}

const deassertion = 0x80

// Record is the record of the event, of no id and no time yet. An EventType is of 7 bits.
func (e Event) Record() Record {
	r := Record{2: eventRecord, 9: eventRevision, 10: e.SensorType, 11: e.SensorNumber, 12: e.EventType &^ deassertion,
		13: e.Data[0], 14: e.Data[1], 15: e.Data[2]}
	binary.LittleEndian.PutUint16(r[7:], e.Generator)
	if e.Deassert {
		r[12] |= deassertion
	}
	return r
}

// Event is what the record says, which is one of an event.
func (r Record) Event() Event {
	return Event{Generator: binary.LittleEndian.Uint16(r[7:]), SensorType: r[10], SensorNumber: r[11],
		EventType: r[12] &^ deassertion, Deassert: r[12]&deassertion != 0, Data: [3]byte(r[13:])}
}

// EntryCode is the word of DMTF for what the event says happened. One that has no word but its direction has that.
func (e Event) EntryCode() string {
	const threshold, offset = 0x01, 0x0f
	if n := int(e.Data[0] & offset); e.EventType == threshold && n < len(thresholdCodes) && !e.Deassert {
		return thresholdCodes[n]
	}
	if e.Deassert {
		return "Deassert"
	}
	return "Assert"
}

// thresholdCodes are the events of a sensor with thresholds, by their offsets.
var thresholdCodes = []string{"Lower Non-critical - going low", "Lower Non-critical - going high", "Lower Critical - going low",
	"Lower Critical - going high", "Lower Non-recoverable - going low", "Lower Non-recoverable - going high",
	"Upper Non-critical - going low", "Upper Non-critical - going high", "Upper Critical - going low",
	"Upper Critical - going high", "Upper Non-recoverable - going low", "Upper Non-recoverable - going high"}

// sensorTypes are DMTF's words for the types of a sensor, by the codes of IPMI. It has one word for both watchdogs.
var sensorTypes = []string{1: "Temperature", 2: "Voltage", 3: "Current", 4: "Fan", 5: "Physical Chassis Security",
	6: "Platform Security Violation Attempt", 7: "Processor", 8: "Power Supply / Converter", 9: "PowerUnit",
	10: "CoolingDevice", 11: "Other Units-based Sensor", 12: "Memory", 13: "Drive Slot/Bay", 14: "POST Memory Resize",
	15: "System Firmware Progress", 16: "Event Logging Disabled", 17: "Watchdog", 18: "System Event",
	19: "Critical Interrupt", 20: "Button/Switch", 21: "Module/Board", 22: "Microcontroller/Coprocessor",
	23: "Add-in Card", 24: "Chassis", 25: "ChipSet", 26: "Other FRU", 27: "Cable/Interconnect", 28: "Terminator",
	29: "SystemBoot/Restart", 30: "Boot Error", 31: "BaseOSBoot/InstallationStatus", 32: "OS Stop/Shutdown",
	33: "Slot/Connector", 34: "System ACPI PowerState", watchdog2: "Watchdog", 36: "Platform Alert",
	37: "Entity Presence", 38: "Monitor ASIC/IC", 39: "LAN", 40: "Management Subsystem Health", 41: "Battery",
	42: "Session Audit", 43: "Version Change", 44: "FRUState"}

const watchdog2 = 35

// SensorTypeName is DMTF's word for a type of sensor, and whether it has one.
func SensorTypeName(code uint8) (string, bool) {
	if code == 0 || int(code) >= len(sensorTypes) {
		return "", false
	}
	return sensorTypes[code], true
}

// SensorTypeOf is the code of a type of sensor that DMTF's word or a byte in hex, as 0xc1, names. Watchdog is that of the
// watchdog of IPMI v1.5 and later.
func SensorTypeOf(name string) (uint8, bool) {
	if code, ok := Hex(name, 1); ok {
		return uint8(code), true //nolint:gosec // of one byte
	}
	if name == sensorTypes[watchdog2] {
		return watchdog2, true
	}
	n := slices.Index(sensorTypes, name)
	return uint8(max(n, 0)), n > 0 //nolint:gosec // an index of few words
}

// Hex is the number of so many bytes that text writes as 0x and two digits a byte.
func Hex(text string, size int) (uint32, bool) {
	if len(text) != 2+2*size || text[0] != '0' || text[1]|0x20 != 'x' {
		return 0, false
	}
	n, err := strconv.ParseUint(text[2:], 16, 32)
	return uint32(n), err == nil //nolint:gosec // parsed as one
}

// Info is what Get SEL Info tells of a log.
type Info struct {
	Entries int // its records
	Free    int // how many more it has room for
	// Added and Erased are when a record was last added and the log last cleared, zero where it is not known.
	Added, Erased time.Time
	Overflow      bool // the log has dropped an event since it was last cleared, as it was full
}

// Log is a system event log as it was at one instant.
type Log interface {
	Info() Info
	// Entry is the record of an id, with the id of the one after it, or First or Last. Next is Last for the
	// last one.
	Entry(id uint16) (r Record, next uint16, ok bool)
}

// The ids that name a record by its place.
const (
	First uint16 = 0
	Last  uint16 = 0xffff
)
