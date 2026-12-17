// SPDX-License-Identifier: BSD-3-Clause

package sel_test

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi/sel"
)

// The records are worked out by hand from the tables of the IPMI specification.
func TestEvent(t *testing.T) {
	t.Parallel()
	at := time.Unix(0x5a6b7c8d, 999)
	for _, c := range []struct {
		event      sel.Event
		want, code string
	}{
		{sel.Event{Generator: 0x0120, SensorType: 0x22, SensorNumber: 0x41, EventType: 0x6f, Data: [3]byte{6, 0xa1, 0xb2}},
			"3412028d7c6b5a20010422416f06a1b2", "Assert"},
		{sel.Event{Generator: 0x0041, SensorType: 1, SensorNumber: 0xff, EventType: 1, Deassert: true,
			Data: [3]byte{0x57, 0xff, 0xff}}, "3412028d7c6b5a41000401ff8157ffff", "Deassert"},
		{sel.Event{SensorType: 1, EventType: 1, Data: [3]byte{0x5b}}, "3412028d7c6b5a0000040100015b0000",
			"Upper Non-recoverable - going high"},
		{sel.Event{SensorType: 1, EventType: 1, Data: [3]byte{0x0c}}, "3412028d7c6b5a0000040100010c0000", "Assert"},
		{sel.Event{SensorType: 7, EventType: 3, Data: [3]byte{1}}, "3412028d7c6b5a000004070003010000", "Assert"},
	} {
		r := c.event.Record()
		if got := r.Logged(0x1234, at); hex.EncodeToString(got[:]) != c.want || got.ID() != 0x1234 || got.Event() != c.event {
			t.Errorf("%+v is the record %x, want %s, and back", c.event, got, c.want)
		}
		if got := c.event.EntryCode(); got != c.code {
			t.Errorf("%+v has the entry code %q, want %q", c.event, got, c.code)
		}
	}
}

// A record without a time keeps the four bytes that another has its time in.
func TestRecordTypes(t *testing.T) {
	t.Parallel()
	const tail = "a1a2a3a4b1b2b3b4b5b6b7b8b9"
	for kind, c := range map[byte]struct {
		known bool
		own   string
		want  string
	}{
		0x02: {true, "", "05000201020304" + tail[8:]},
		0xc0: {true, tail[8:], "0500c001020304" + tail[8:]},
		0xdf: {true, tail[8:], "0500df01020304" + tail[8:]},
		0xe0: {true, tail, "0500e0" + tail},
		0xff: {true, tail, "0500ff" + tail},
		0x01: {false, "", ""},
		0x03: {false, "", ""},
		0xbf: {false, "", ""},
	} {
		b, _ := hex.DecodeString("eeee00" + tail)
		r := sel.Record(b)
		r[2] = kind
		if r.Known() != c.known || r.OEM() != (c.own != "") {
			t.Errorf("type %#x is known %v, want %v, and an OEM's %v", kind, r.Known(), c.known, r.OEM())
		}
		if !c.known {
			continue
		}
		if got := r.Logged(5, time.Unix(0x04030201, 0)); hex.EncodeToString(got[:]) != c.want {
			t.Errorf("type %#x is logged as %x, want %s", kind, got, c.want)
		}
		if got := hex.EncodeToString(r.Own()); c.own != "" && got != c.own {
			t.Errorf("an OEM's own bytes of type %#x are %s, want %s", kind, got, c.own)
		}
	}
}

func TestTimestamp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		at   time.Time
		want uint32
	}{{time.Time{}, 0xffffffff}, {time.Unix(-1, 0), 0}, {time.Unix(0, 0), 0}, {time.Unix(1<<32-2, 0), 0xfffffffe},
		{time.Unix(1<<32-1, 0), 0xfffffffe}, {time.Unix(1<<40, 0), 0xfffffffe}} {
		if got := sel.Timestamp(c.at); got != c.want {
			t.Errorf("%v is the timestamp %#x, want %#x", c.at, got, c.want)
		}
	}
	if at, ok := sel.Timed(0xfffffffe); !ok || at.Unix() != 1<<32-2 {
		t.Errorf("the last timestamp is %v, %v", at, ok)
	}
	if _, ok := sel.Timed(0xffffffff); ok {
		t.Error("the timestamp of no time says one")
	}
}

func TestSensorTypes(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]uint8{"Temperature": 1, "Physical Chassis Security": 5,
		"Platform Security Violation Attempt": 6, "Add-in Card": 0x17, "Slot/Connector": 0x21, "Watchdog": 0x23,
		"FRUState": 0x2c, "0xC1": 0xc1, "0x00": 0} {
		if got, ok := sel.SensorTypeOf(name); !ok || got != want {
			t.Errorf("%s is the type %#x, %v, want %#x", name, got, ok, want)
		}
		if back, ok := sel.SensorTypeName(want); name[0] != '0' && (!ok || back != name) {
			t.Errorf("the type %#x is %q, %v, want %s", want, back, ok, name)
		}
	}
	for _, name := range []string{"", "OEM", "temperature", "0xc", "0x1c1", "c1", "0xg1", "0x+1"} {
		if got, ok := sel.SensorTypeOf(name); ok {
			t.Errorf("%q is the type %#x", name, got)
		}
	}
	for _, code := range []uint8{0, 0x2d, 0xc0} {
		if name, ok := sel.SensorTypeName(code); ok {
			t.Errorf("the type %#x is %s", code, name)
		}
	}
}
