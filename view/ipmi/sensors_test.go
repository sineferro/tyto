// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/tyto/controller/ipmitable"
	view "github.com/sineferro/tyto/view/ipmi"
)

// The sensor and the storage functions, and their commands.
const (
	sensors           = 0x04
	storage           = 0x0a
	getFactors        = 0x23
	setHysteresis     = 0x24
	getHysteresis     = 0x25
	setThresholds     = 0x26
	getThresholds     = 0x27
	getReading        = 0x2d
	getRepository     = 0x20
	reserveRepository = 0x22
	getRecord         = 0x23
)

func (d *desk) Readings() ipmitable.SensorReadings { return d.readings }

func (d *desk) Thresholds(id ipmi.SensorID) (ipmitable.SensorThresholds, bool) {
	h, changed := d.held[id]
	return h, changed
}

func (d *desk) SetThresholds(id ipmi.SensorID, set uint8, raw [6]uint8) error {
	return d.ask("thresholds of %d: %02x % x", id.Number, set, raw)
}

func (d *desk) SetHysteresis(id ipmi.SensorID, positive, negative uint8) error {
	return d.ask("hysteresis of %d: %d %d", id.Number, positive, negative)
}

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
func sensorRig(t testing.TB, d *desk, cfg view.Config) (*rig, *rmcptest.Client, *rmcptest.Session) {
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
			wantErr(t, "the answer", err, code(c.code))
			if !bytes.Equal(m.Data, c.out) {
				t.Errorf("answered % x, want % x", m.Data, c.out)
			}
		})
	}
}

// The thresholds and the hysteresis of a sensor of which somebody changed one are those of the controller, by the readable mask.
func TestChangedThresholds(t *testing.T) {
	t.Parallel()
	d := deskOf()
	d.held = map[ipmi.SensorID]ipmitable.SensorThresholds{{Number: 1}: {Raw: [6]uint8{21, 22, 23, 24, 25, 26}, Has: 0x2f,
		Positive: 5, Negative: 6}}
	r, _, s := sensorRig(t, d, view.Config{})
	for which, c := range map[byte]struct{ data, want []byte }{getThresholds: {[]byte{1}, []byte{0x09, 21, 0, 0, 24, 0, 0}},
		getHysteresis: {[]byte{1, 0xff}, []byte{5, 6}}} {
		if m, err := s.Command(r.ctx, sensors, which, c.data...); err != nil || !bytes.Equal(m.Data, c.want) {
			t.Errorf("command %02x answers % x, %v, want % x", which, m.Data, err, c.want)
		}
	}
}

func TestSetThresholds(t *testing.T) {
	t.Parallel()
	of := sensorOf(1, 1, 2)
	of.ReadingMask |= 0x18 << 8
	list := storedOf(t, &records.Full{Sensor: of}, &records.Full{Sensor: sensorOf(2, 1, 1)},
		&records.Compact{Sensor: sensorOf(3, 0x6f, 0)})
	for _, c := range []struct {
		name  string
		which uint8
		data  []byte
		says  error // what the controller says
		code  uint8
		asked string
	}{
		{"those that can be set", setThresholds, []byte{1, 0x18, 1, 2, 3, 4, 5, 6}, nil, 0,
			"thresholds of 1: 18 01 02 03 04 05 06"},
		{"one that cannot be", setThresholds, []byte{1, 0x19, 1, 2, 3, 4, 5, 6}, nil, 0xcc, ""},
		{"a bit that is of none", setThresholds, []byte{1, 0x58, 1, 2, 3, 4, 5, 6}, nil, 0xcc, ""},
		{"out of order", setThresholds, []byte{1, 0x08, 1, 2, 3, 4, 5, 6}, ipmitable.ErrField, 0xcc,
			"thresholds of 1: 08 01 02 03 04 05 06"},
		{"of a sensor that is only read", setThresholds, []byte{2, 0, 1, 2, 3, 4, 5, 6}, nil, 0xcd, ""},
		{"of states", setThresholds, []byte{3, 0, 1, 2, 3, 4, 5, 6}, nil, 0xcd, ""},
		{"of no sensor", setThresholds, []byte{9, 0, 1, 2, 3, 4, 5, 6}, nil, 0xcb, ""},
		{"thresholds, short", setThresholds, []byte{1, 0, 1, 2, 3, 4, 5}, nil, 0xc7, ""},
		{"a hysteresis", setHysteresis, []byte{1, 0xff, 7, 8}, nil, 0, "hysteresis of 1: 7 8"},
		{"a hysteresis that is only read", setHysteresis, []byte{2, 0xff, 7, 8}, nil, 0xcd, ""},
		{"a hysteresis of states", setHysteresis, []byte{3, 0xff, 7, 8}, nil, 0xcd, ""},
		{"a hysteresis, short", setHysteresis, []byte{1, 0xff, 7}, nil, 0xc7, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := deskOf()
			d.err = c.says
			r := tabled(t, d, view.Config{Records: list})
			s := r.raised(r.console(1), as("root"), operator)
			d.asked = nil
			_, err := s.Command(r.ctx, sensors, c.which, c.data...)
			wantErr(t, "the answer", err, code(c.code))
			if got := strings.Join(d.asked, "; "); got != c.asked {
				t.Errorf("the controller is asked for %q, want %q", got, c.asked)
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
	reserve := func(s *rmcptest.Session) []byte {
		t.Helper()
		m, err := s.Command(r.ctx, storage, reserveRepository)
		if err != nil || len(m.Data) != 2 || bytes.Equal(m.Data, []byte{0, 0}) {
			t.Fatalf("Reserve SDR Repository: % x, %v", m.Data, err)
		}
		return m.Data
	}
	part := func(what string, s *rmcptest.Session, reservation []byte, want error) {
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
	// Suite 0 neither signs nor encrypts, which 65537 requests would take long over.
	r := tabled(t, deskOf(), view.Config{Suites: []view.Suite{{ID: 0}}})
	s := r.login(r.console(1), under(0, as("root")))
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

// A view with a table and no records has a repository that is empty.
func TestEmptyRepository(t *testing.T) {
	t.Parallel()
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
