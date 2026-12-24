// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/testing/ipmiclient"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The sensor and the storage functions, and their commands.
const (
	sensors           = 0x04
	storage           = 0x0a
	getFactors        = 0x23
	getHysteresis     = 0x25
	getThresholds     = 0x27
	getReading        = 0x2d
	getRepository     = 0x20
	reserveRepository = 0x22
	getRecord         = 0x23
)

func (d *desk) Readings() ipmitable.SensorReadings { return d.readings }

// storedOf gives records ids from 10h on, each the next by 10h.
func storedOf(t testing.TB, list ...records.Record) []records.Stored {
	t.Helper()
	var out []records.Stored
	for n, r := range list {
		id := uint16(n+1) << 4
		b, err := records.Encode(id, r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, records.Stored{ID: id, Bytes: b, Record: r})
	}
	return out
}

// sensorOf is a sensor of the controller's own, with thresholds that it may read and hysteresis likewise, or neither.
func sensorOf(number, eventType, access uint8) records.Sensor {
	return records.Sensor{Key: records.Key{Owner: 0x20, Number: number}, EventType: eventType, ReadingMask: 0x19,
		Capabilities: records.Capabilities{ThresholdAccess: access, HysteresisSupport: access}, PositiveHysteresis: 3,
		NegativeHysteresis: 4}
}

var (
	everyThreshold = records.Thresholds{LowerNonCritical: 11, LowerCritical: 12, LowerNonRecoverable: 13, UpperNonCritical: 14,
		UpperCritical: 15, UpperNonRecoverable: 16}
	someFactors = records.Factors{Format: 2, M: -2, B: 0x155, BExponent: -1, ResultExponent: 2, Tolerance: 5, Accuracy: 0x2a5,
		AccuracyExponent: 1}
)

const bare = 6 // how many records repositoryOf has before the last, which is only bytes

// repositoryOf has sensors 1 to 4 and 6 to 8, of which 6 is another owner's and 7 another logical unit's, and sensor 5 in an
// event-only record.
func repositoryOf(t testing.TB) []records.Stored {
	t.Helper()
	foreign, far, fixed := sensorOf(6, 1, 1), sensorOf(7, 1, 2), sensorOf(8, 1, 3)
	foreign.Owner, far.LUN = 0x2c, 3
	full := &records.Full{Sensor: sensorOf(1, 1, 1), Factors: someFactors, Thresholds: everyThreshold}
	full.Direction = 2
	stated := sensorOf(2, 0x6f, 0)
	out := storedOf(t, full,
		&records.Compact{Sensor: stated, Sharing: records.Sharing{Count: 3}},
		&records.EventOnly{Key: records.Key{Owner: 0x20, Number: 5}, EventType: 1},
		&records.Full{Sensor: foreign}, &records.Full{Sensor: far, Thresholds: everyThreshold},
		&records.Full{Sensor: fixed, Factors: records.Factors{Format: 3}, Thresholds: everyThreshold})
	long := append([]byte{0x77, 0x01, 0x51, 0xc0, 0xff}, bytes.Repeat([]byte{0xa5}, 255)...)
	return append(out, records.Stored{ID: 0x177, Bytes: long})
}

// sensorRig is a rig of the repository, and a session at the level of a user.
func sensorRig(t testing.TB, d *desk, cfg view.Config) (*rig, *ipmiclient.Client, *ipmiclient.Session) {
	t.Helper()
	cfg.Records = repositoryOf(t)
	r := tabled(t, d, cfg)
	c := r.console(1)
	return r, c, r.login(c, as("root"))
}

func TestSensorCommands(t *testing.T) {
	t.Parallel()
	stored := repositoryOf(t)
	head := func(next uint16, b []byte) []byte { return append([]byte{byte(next), byte(next >> 8)}, b...) }
	for _, c := range []struct {
		name         string
		netFn, which uint8
		lun          uint8
		data         []byte
		code         uint8
		out          []byte
	}{
		{"the repository", storage, getRepository, 0, nil, 0,
			[]byte{0x51, 7, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x02}},
		{"the repository, long", storage, getRepository, 0, []byte{0}, 0xc7, nil},
		{"a reservation", storage, reserveRepository, 0, nil, 0, []byte{1, 0}},
		{"a reservation, long", storage, reserveRepository, 0, []byte{0}, 0xc7, nil},
		{"the first record", storage, getRecord, 0, []byte{0, 0, 0, 0, 0, 0xff}, 0, head(0x20, stored[0].Bytes)},
		{"a record by its id", storage, getRecord, 0, []byte{0, 0, 0x20, 0, 0, 0xff}, 0, head(0x30, stored[1].Bytes)},
		{"the last one's head", storage, getRecord, 0, []byte{0, 0, 0xff, 0xff, 0, 5}, 0, head(0xffff, stored[bare].Bytes[:5])},
		{"more than a record has", storage, getRecord, 0, []byte{0, 0, 0x10, 0, 0, 0xfe}, 0, head(0x20, stored[0].Bytes)},
		{"nothing of a record", storage, getRecord, 0, []byte{0, 0, 0x10, 0, 0, 0}, 0, head(0x20, nil)},
		{"a record under no reservation that holds", storage, getRecord, 0, []byte{9, 9, 0x10, 0, 0, 5}, 0,
			head(0x20, stored[0].Bytes[:5])},
		{"a record there is not", storage, getRecord, 0, []byte{0, 0, 0x11, 0, 0, 0xff}, 0xcb, nil},
		{"as much as fits", storage, getRecord, 0, []byte{0, 0, 0x77, 1, 0, 245}, 0, head(0xffff, stored[bare].Bytes[:245])},
		{"one byte over", storage, getRecord, 0, []byte{0, 0, 0x77, 1, 0, 246}, 0xca, nil},
		{"the whole of a long one", storage, getRecord, 0, []byte{0, 0, 0x77, 1, 0, 0xff}, 0xca, nil},
		{"a part without a reservation", storage, getRecord, 0, []byte{0, 0, 0x10, 0, 1, 1}, 0xc5, nil},
		{"a record, short", storage, getRecord, 0, []byte{0, 0, 0x10, 0, 0}, 0xc7, nil},
		{"a record, long", storage, getRecord, 0, []byte{0, 0, 0x10, 0, 0, 5, 0}, 0xc7, nil},

		{"a reading", sensors, getReading, 0, []byte{1}, 0, []byte{0x5a, 0xc0, 0xd8}},
		{"the states of the first that share a record", sensors, getReading, 0, []byte{2}, 0, []byte{0, 0xc0, 0x21, 0xc0}},
		{"a reading of none", sensors, getReading, 0, []byte{4}, 0, []byte{0, 0xe0, 0, 0x80}},
		{"one after those that share", sensors, getReading, 0, []byte{5}, 0xcb, nil},
		{"another owner's", sensors, getReading, 0, []byte{6}, 0xcb, nil},
		{"another unit's", sensors, getReading, 0, []byte{7}, 0xcb, nil},
		{"that unit's", sensors, getReading, 3, []byte{7}, 0, []byte{7, 0xc0, 0xc0}},
		{"a reading, short", sensors, getReading, 0, nil, 0xc7, nil},
		{"a reading, long", sensors, getReading, 0, []byte{1, 0}, 0xc7, nil},

		{"thresholds", sensors, getThresholds, 0, []byte{1}, 0, []byte{0x19, 11, 0, 0, 14, 15, 0}},
		{"thresholds that can be set too", sensors, getThresholds, 3, []byte{7}, 0, []byte{0x19, 11, 0, 0, 14, 15, 0}},
		{"thresholds that cannot be read", sensors, getThresholds, 0, []byte{8}, 0, make([]byte, 7)},
		{"thresholds of states", sensors, getThresholds, 0, []byte{2}, 0xcd, nil},
		{"thresholds of no sensor", sensors, getThresholds, 0, []byte{9}, 0xcb, nil},
		{"thresholds, long", sensors, getThresholds, 0, []byte{1, 0}, 0xc7, nil},

		{"hysteresis", sensors, getHysteresis, 0, []byte{1, 0xff}, 0, []byte{3, 4}},
		{"hysteresis that can be set too", sensors, getHysteresis, 3, []byte{7, 0xff}, 0, []byte{3, 4}},
		{"hysteresis that cannot be read", sensors, getHysteresis, 0, []byte{8, 0xff}, 0, []byte{0, 0}},
		{"hysteresis of states", sensors, getHysteresis, 0, []byte{2, 0xff}, 0xcd, nil},
		{"hysteresis of no sensor", sensors, getHysteresis, 0, []byte{9, 0xff}, 0xcb, nil},
		{"hysteresis, short", sensors, getHysteresis, 0, []byte{1}, 0xc7, nil},

		// M -2 and a tolerance of 5, B 155h, an accuracy of 2a5h by 10^1, and the exponents 2 and -1.
		{"factors", sensors, getFactors, 0, []byte{1, 0x42}, 0, []byte{0x42, 0xfe, 0xc5, 0x55, 0x65, 0xa4, 0x2f}},
		{"factors of states", sensors, getFactors, 0, []byte{2, 0}, 0xcd, nil},
		{"factors of no analog reading", sensors, getFactors, 0, []byte{8, 0}, 0xcd, nil},
		{"factors of no sensor", sensors, getFactors, 0, []byte{9, 0}, 0xcb, nil},
		{"factors, short", sensors, getFactors, 0, []byte{1}, 0xc7, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			d.readings = ipmitable.SensorReadings{{Number: 1}: {Raw: 0x5a, States: 0x18, Valid: true},
				{Number: 2}: {States: 0x4021, Valid: true}, {LUN: 3, Number: 7}: {Raw: 7, Valid: true},
				{Number: 6}: {Raw: 6, Valid: true}}
			r, console, s := sensorRig(t, d, view.Config{})
			console.LUN = c.lun
			m, err := s.Command(r.ctx, c.netFn, c.which, c.data...)
			if c.code != 0 {
				wantErr(t, "the answer", err, code(c.code))
			} else if err != nil {
				t.Errorf("it is refused: %v", err)
			}
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
		})
	}
}

// A sensor without a valid reading answers as it is stated to, in what it says and in what it leaves out.
func TestInvalidSensor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		stated view.InvalidSensor
		code   uint8
		want   []byte // of the sensor with thresholds, and of the one with states
	}{
		{"nothing said", view.InvalidSensor{}, 0, []byte{0, 0x80}},
		{"unavailable, of a raw value", view.InvalidSensor{Raw: 0x7f, Unavailable: true}, 0, []byte{0x7f, 0xa0}},
		{"scanned", view.InvalidSensor{Scanning: true}, 0, []byte{0, 0xc0}},
		{"refused", view.InvalidSensor{Code: 0xce}, 0xce, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			d.readings = ipmitable.SensorReadings{{Number: 1}: {}}
			r, _, s := sensorRig(t, d, view.Config{InvalidSensor: &c.stated})
			for number, rest := range map[byte][]byte{1: {0xc0}, 2: {0, 0x80}} {
				m, err := s.Command(r.ctx, sensors, getReading, number)
				if c.code != 0 {
					wantErr(t, "the answer", err, code(c.code))
					continue
				}
				if want := slices.Concat(c.want, rest); err != nil || !bytes.Equal(m.Data, want) {
					t.Errorf("sensor %d answers % x, %v, want % x", number, m.Data, err, want)
				}
			}
		})
	}
}

// A reservation lets a record be read in parts until the next one, by whomever, or until the controller ends its sessions.
func TestReservation(t *testing.T) {
	t.Parallel()
	ended := uint64(0)
	r, _, s := sensorRig(t, deskOf(), view.Config{Ended: func() uint64 { return ended }})
	other := r.login(r.console(2), as("oper"))
	reserve := func(s *ipmiclient.Session) []byte {
		t.Helper()
		m, err := s.Command(r.ctx, storage, reserveRepository)
		if err != nil || len(m.Data) != 2 || bytes.Equal(m.Data, []byte{0, 0}) {
			t.Fatalf("Reserve SDR Repository: % x, %v", m.Data, err)
		}
		return m.Data
	}
	part := func(what string, s *ipmiclient.Session, reservation []byte, want error) {
		t.Helper()
		_, err := s.Command(r.ctx, storage, getRecord, append(slices.Clone(reservation), 0x10, 0, 4, 4)...)
		wantErr(t, what, err, want)
	}
	first := reserve(s)
	part("under the reservation", s, first, nil)
	part("under another's", other, first, nil)
	part("under none", s, []byte{0, 0}, code(0xc5))
	second := reserve(other)
	part("under the one before", s, first, code(0xc5))
	part("under the next", s, second, nil)
	length := len(repositoryOf(t)[0].Bytes)
	for offset, want := range map[int]error{length - 1: nil, length: code(0xc9)} {
		_, err := s.Command(r.ctx, storage, getRecord, append(slices.Clone(second), 0x10, 0, byte(offset), 1)...)
		wantErr(t, "at the end", err, want)
	}
	ended++
	s = r.login(r.console(3), as("root"))
	part("under one of before the reset", s, second, code(0xc5))
	if third := reserve(s); bytes.Equal(third, first) || bytes.Equal(third, second) {
		t.Errorf("the reservation after the reset is % x again", third)
	}
	third := reserve(s)
	r.engine.End()
	part("once every session ended", r.login(r.console(4), as("root")), third, code(0xc5))
}

// Nobody is asked for a reservation of zero, which says that there is none: the last is followed by the first.
func TestReservationWraps(t *testing.T) {
	t.Parallel()
	r, _, s := sensorRig(t, deskOf(), view.Config{Timeout: time.Hour})
	var last []byte
	for range 1<<16 + 1 {
		m, err := s.Command(r.ctx, storage, reserveRepository)
		if err != nil || bytes.Equal(m.Data, []byte{0, 0}) {
			t.Fatalf("a reservation % x, %v", m.Data, err)
		}
		last = m.Data
	}
	if !bytes.Equal(last, []byte{2, 0}) {
		t.Errorf("after 65537 reservations the id is % x, want that of the second", last)
	}
}

// The commands need the level of a user, and are served only where there is a table.
func TestSensorLevels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		netFn, which uint8
		data         []byte
	}{{storage, getRepository, nil}, {storage, reserveRepository, nil}, {storage, getRecord, []byte{0, 0, 0, 0, 0, 5}},
		{sensors, getReading, []byte{1}}, {sensors, getThresholds, []byte{1}}, {sensors, getHysteresis, []byte{1, 0xff}},
		{sensors, getFactors, []byte{1, 0}}} {
		r, _, s := sensorRig(t, deskOf(), view.Config{})
		_, err := s.Command(r.ctx, c.netFn, c.which, c.data...)
		wantErr(t, "as a user", err, nil)
		low := as("root")
		low.Role = 0x11
		s = r.login(r.console(2), low)
		_, err = s.Command(r.ctx, c.netFn, c.which, c.data...)
		wantErr(t, "at the callback level", err, code(0xd4))
		r = serving(t, view.Config{})
		_, err = r.login(r.console(1), as("root")).Command(r.ctx, c.netFn, c.which, c.data...)
		wantErr(t, "without a table", err, code(0xc1))
	}
	r := tabled(t, deskOf(), view.Config{})
	s := r.login(r.console(1), as("root"))
	m, err := s.Command(r.ctx, storage, getRepository)
	if err != nil || len(m.Data) != 14 || m.Data[1] != 0 || m.Data[2] != 0 {
		t.Errorf("an empty repository is % x, %v", m.Data, err)
	}
	for _, id := range []byte{0, 0xff} {
		_, err = s.Command(r.ctx, storage, getRecord, 0, 0, id, id, 0, 0xff)
		wantErr(t, "a record of an empty repository", err, code(0xcb))
	}
}
