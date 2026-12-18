// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// vectors are records worked out by hand from the tables of the specification, a line of hexadecimal for each group of
// its fields.
var vectors = []struct {
	name string
	wire string
	id   uint16
	want Record
}{
	{"a full record", `3412 51 01 35
		20 31 5a  07 a1  d5 a6  01 01  957a 0a65 1b38
		9b 01 14  08  d4 95  01 69 a6  d5
		05 40 50 30 7e 82  70 6a 60 90 9a a0  02 03  0000 77
		ca 496e6c65742054656d70`, 0x1234, &Full{
		Sensor: Sensor{
			Key:    Key{Owner: 0x20, Channel: 3, LUN: 1, Number: 0x5a},
			Entity: Entity{ID: 7, Instance: 0x21, Container: true},
			Initialization: Initialization{Settable: true, Scanning: true, Thresholds: true, SensorType: true,
				ScanningEnabled: true},
			Capabilities: Capabilities{IgnoreIfAbsent: true, HysteresisSupport: 2, ThresholdAccess: 1, EventControl: 2},
			Type:         1, EventType: 1,
			AssertionMask: 0x7a95, DeassertionMask: 0x650a, ReadingMask: 0x381b,
			Units:     Units{Percentage: true, Rate: 3, Relation: 1, Base: 1, Modifier: 0x14},
			Direction: 2, PositiveHysteresis: 2, NegativeHysteresis: 3, OEM: 0x77, IDString: "Inlet Temp"},
		Factors: Factors{Format: 2, Linearization: 8, M: -300, B: 257, BExponent: 5, ResultExponent: -3,
			Tolerance: 21, Accuracy: 0x2a9, AccuracyExponent: 1},
		NominalSpecified: true, NormalMinimumSpecified: true,
		Nominal: 0x40, NormalMaximum: 0x50, NormalMinimum: 0x30, Maximum: 0x7e, Minimum: 0x82,
		Thresholds: Thresholds{UpperNonRecoverable: 0x70, UpperCritical: 0x6a, UpperNonCritical: 0x60,
			LowerNonRecoverable: 0x90, LowerCritical: 0x9a, LowerNonCritical: 0xa0}}},
	{"a full record whose fields are all at their greatest, the signed ones at -1", `feff 51 01 3b
		ff f3 fe  ff ff  ff ff  ff ff  ff7f ff7f ff7f
		f5 ff ff  7f  ff ff  ff ff fe  ff
		07 ff ff ff ff ff  ff ff ff ff ff ff  ff ff  0000 ff
		d0 ffffffffffffffffffffffffffffffff`, 0xfffe, &Full{
		Sensor: Sensor{
			Key:    Key{Owner: 0xff, Channel: 15, LUN: 3, Number: 0xfe},
			Entity: Entity{ID: 0xff, Instance: 127, Container: true},
			Initialization: Initialization{Settable: true, Scanning: true, Events: true, Thresholds: true, Hysteresis: true,
				SensorType: true, EventsEnabled: true, ScanningEnabled: true},
			Capabilities: Capabilities{IgnoreIfAbsent: true, AutoRearm: true, HysteresisSupport: 3, ThresholdAccess: 3,
				EventControl: 3},
			Type: 0xff, EventType: 0xff,
			AssertionMask: 0x7fff, DeassertionMask: 0x7fff, ReadingMask: 0x7fff,
			Units:     Units{Percentage: true, Rate: 6, Relation: 2, Base: 0xff, Modifier: 0xff},
			Direction: 2, PositiveHysteresis: 0xff, NegativeHysteresis: 0xff, OEM: 0xff, IDString: strings.Repeat("\u00ff", 16)},
		Factors: Factors{Format: 3, Linearization: 0x7f, M: -1, B: -1, BExponent: -1, ResultExponent: -1,
			Tolerance: 63, Accuracy: 1023, AccuracyExponent: 3},
		NominalSpecified: true, NormalMaximumSpecified: true, NormalMinimumSpecified: true,
		Nominal: 0xff, NormalMaximum: 0xff, NormalMinimum: 0xff, Maximum: 0xff, Minimum: 0xff,
		Thresholds: Thresholds{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}}},
	{"a compact record", `0200 51 02 1e
		41 0b 80  1d 60  2a 5d  08 6f  0f41 0240 0341
		f4 12 13  53 9a  04 05  000000 88
		c3 505355`, 2, &Compact{
		Sensor: Sensor{
			Key:            Key{Owner: 0x41, LUN: 3, Number: 0x80},
			Entity:         Entity{ID: 0x1d, Instance: 0x60},
			Initialization: Initialization{Events: true, Hysteresis: true, EventsEnabled: true},
			Capabilities:   Capabilities{AutoRearm: true, HysteresisSupport: 1, ThresholdAccess: 3, EventControl: 1},
			Type:           8, EventType: 0x6f,
			AssertionMask: 0x410f, DeassertionMask: 0x4002, ReadingMask: 0x4103,
			Units:     Units{Rate: 6, Relation: 2, Base: 0x12, Modifier: 0x13},
			Direction: 1, PositiveHysteresis: 4, NegativeHysteresis: 5, OEM: 0x88, IDString: "PSU"},
		FRULUN:  2,
		Sharing: Sharing{ModifierType: 1, Count: 3, EntityIncrements: true, ModifierOffset: 26}}},
	{"an event-only record with no name", `1027 51 03 0c
		21 76 01  22 05  0f 6f  81 05  00 99  c0`, 10000, &EventOnly{
		Key: Key{Owner: 0x21, Channel: 7, LUN: 2, Number: 1}, FRULUN: 1, Entity: Entity{ID: 0x22, Instance: 5},
		Type: 0x0f, EventType: 0x6f, Direction: 2, Sharing: Sharing{Count: 1, ModifierOffset: 5}, OEM: 0x99}},
	{"a FRU device locator with a Latin-1 name", `0100 51 11 10
		20 03 95 90  00  10 01  0a 61  aa  c5 46616e20e9`, 1, &FRULocator{
		AccessAddress: 0x20, Device: 3, Logical: true, LUN: 2, Bus: 5, Channel: 9, DeviceType: 0x10, DeviceTypeModifier: 1,
		Entity: Entity{ID: 10, Instance: 0x61}, OEM: 0xaa, IDString: "Fan \u00e9"}},
	{"a controller locator with the longest name", `0102 51 12 1b
		20 0c a5 b2  000000  07 81  bb  d0 426f61726420436f6e74726f6c6c6572`, 0x201, &ControllerLocator{
		Address: 0x20, Channel: 12, SystemPowerNotification: true, Static: true, LogAccessErrors: true, EventMessages: 1,
		ChassisDevice: true, EventGenerator: true, EventReceiver: true, RepositoryDevice: true,
		Entity: Entity{ID: 7, Instance: 1, Container: true}, OEM: 0xbb, IDString: "Board Controller"}},
}

func TestRecord(t *testing.T) {
	for _, c := range vectors {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(c.wire)
			if got, err := Encode(c.id, c.want); err != nil || !bytes.Equal(got, b) {
				t.Errorf("wrote %x, %v, want %x", got, err, b)
			}
			if id, r, err := Decode(b); err != nil || id != c.id || !reflect.DeepEqual(r, c.want) {
				t.Errorf("read %#x %+v, %v, want %#x %+v", id, r, err, c.id, c.want)
			}
		})
	}
}

// Every flag has a bit of its own, which the vectors alone would let two flags swap.
func TestFlags(t *testing.T) {
	for _, c := range []struct {
		name string
		r    Record
		at   int
		want byte
	}{
		{"settable", &Full{Sensor: Sensor{Initialization: Initialization{Settable: true}}}, 10, 0x80},
		{"scanning", &Full{Sensor: Sensor{Initialization: Initialization{Scanning: true}}}, 10, 0x40},
		{"events", &Full{Sensor: Sensor{Initialization: Initialization{Events: true}}}, 10, 0x20},
		{"thresholds", &Full{Sensor: Sensor{Initialization: Initialization{Thresholds: true}}}, 10, 0x10},
		{"hysteresis", &Full{Sensor: Sensor{Initialization: Initialization{Hysteresis: true}}}, 10, 0x08},
		{"type", &Full{Sensor: Sensor{Initialization: Initialization{SensorType: true}}}, 10, 0x04},
		{"events enabled", &Full{Sensor: Sensor{Initialization: Initialization{EventsEnabled: true}}}, 10, 0x02},
		{"scanning enabled", &Full{Sensor: Sensor{Initialization: Initialization{ScanningEnabled: true}}}, 10, 0x01},
		{"ignored", &Full{Sensor: Sensor{Capabilities: Capabilities{IgnoreIfAbsent: true}}}, 11, 0x80},
		{"rearmed", &Full{Sensor: Sensor{Capabilities: Capabilities{AutoRearm: true}}}, 11, 0x40},
		{"nominal", &Full{NominalSpecified: true}, 30, 0x01},
		{"normal maximum", &Full{NormalMaximumSpecified: true}, 30, 0x02},
		{"normal minimum", &Full{NormalMinimumSpecified: true}, 30, 0x04},
		{"system power", &ControllerLocator{SystemPowerNotification: true}, 7, 0x80},
		{"device power", &ControllerLocator{DevicePowerNotification: true}, 7, 0x40},
		{"static", &ControllerLocator{Static: true}, 7, 0x20},
		{"logs agent errors", &ControllerLocator{LogsAgentErrors: true}, 7, 0x08},
		{"log access errors", &ControllerLocator{LogAccessErrors: true}, 7, 0x04},
		{"chassis", &ControllerLocator{ChassisDevice: true}, 8, 0x80},
		{"bridge", &ControllerLocator{Bridge: true}, 8, 0x40},
		{"generator", &ControllerLocator{EventGenerator: true}, 8, 0x20},
		{"receiver", &ControllerLocator{EventReceiver: true}, 8, 0x10},
		{"inventory", &ControllerLocator{InventoryDevice: true}, 8, 0x08},
		{"log", &ControllerLocator{LogDevice: true}, 8, 0x04},
		{"repository", &ControllerLocator{RepositoryDevice: true}, 8, 0x02},
		{"sensors", &ControllerLocator{SensorDevice: true}, 8, 0x01},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := Encode(1, c.r)
			if err != nil || b[c.at] != c.want {
				t.Fatalf("byte %d of %x, %v, want %#x", c.at, b, err, c.want)
			}
			if _, r, err := Decode(b); err != nil || !reflect.DeepEqual(r, c.r) {
				t.Errorf("read %+v, %v, want %+v", r, err, c.r)
			}
		})
	}
}

// full, compact, event, fru and controller are the records that change makes.
func full(change func(*Full)) Record            { r := &Full{}; change(r); return r }
func compact(change func(*Compact)) Record      { r := &Compact{}; change(r); return r }
func event(change func(*EventOnly)) Record      { r := &EventOnly{}; change(r); return r }
func fruDevice(change func(*FRULocator)) Record { r := &FRULocator{}; change(r); return r }
func manager(change func(*ControllerLocator)) Record {
	r := &ControllerLocator{}
	change(r)
	return r
}

// The value before each of these fits its field, and is the last that does.
func TestEncodeRefuses(t *testing.T) {
	for _, c := range []struct {
		name      string
		fits, not Record
		field     string
	}{
		{"a channel", full(func(r *Full) { r.Channel = 15 }), full(func(r *Full) { r.Channel = 16 }), "channel"},
		{"an owner's unit", full(func(r *Full) { r.LUN = 3 }), full(func(r *Full) { r.LUN = 4 }), "sensor owner LUN"},
		{"the reserved sensor number", full(func(r *Full) { r.Number = 0xfe }),
			full(func(r *Full) { r.Number = 0xff }), "sensor number"},
		{"an entity instance", full(func(r *Full) { r.Entity.Instance = 127 }),
			full(func(r *Full) { r.Entity.Instance = 128 }), "entity instance"},
		{"hysteresis support", full(func(r *Full) { r.Capabilities.HysteresisSupport = 3 }),
			full(func(r *Full) { r.Capabilities.HysteresisSupport = 4 }), "hysteresis support"},
		{"threshold access", full(func(r *Full) { r.Capabilities.ThresholdAccess = 3 }),
			full(func(r *Full) { r.Capabilities.ThresholdAccess = 4 }), "threshold access"},
		{"the settable thresholds of a compact record",
			compact(func(r *Compact) { r.Capabilities.ThresholdAccess = 1 }),
			compact(func(r *Compact) { r.Capabilities.ThresholdAccess = 2 }), "threshold access"},
		{"the initialization of thresholds that a compact record has not", compact(func(r *Compact) {}),
			compact(func(r *Compact) { r.Initialization.Thresholds = true }), "threshold initialization"},
		{"event control", full(func(r *Full) { r.Capabilities.EventControl = 3 }),
			full(func(r *Full) { r.Capabilities.EventControl = 4 }), "event message control"},
		{"an assertion mask", full(func(r *Full) { r.AssertionMask = 0x7fff }),
			full(func(r *Full) { r.AssertionMask = 0x8000 }), "assertion mask"},
		{"a deassertion mask",
			full(func(r *Full) { r.DeassertionMask = 0x7fff }), full(func(r *Full) { r.DeassertionMask = 0x8000 }),
			"deassertion mask"},
		{"a discrete reading mask", full(func(r *Full) { r.ReadingMask = 0x7fff }),
			full(func(r *Full) { r.ReadingMask = 0x8000 }), "reading mask"},
		{"a settable threshold that there is not", full(func(r *Full) { r.EventType, r.ReadingMask = 1, 0x3f3f }),
			full(func(r *Full) { r.EventType, r.ReadingMask = 1, 0x4000 }), "reading mask"},
		{"a readable threshold that there is not", full(func(r *Full) { r.EventType, r.ReadingMask = 1, 0x3f3f }),
			full(func(r *Full) { r.EventType, r.ReadingMask = 1, 0x40 }), "reading mask"},
		{"the reserved rate", full(func(r *Full) { r.Units.Rate = 6 }), full(func(r *Full) { r.Units.Rate = 7 }), "rate unit"},
		{"the reserved relation", full(func(r *Full) { r.Units.Relation = 2 }),
			full(func(r *Full) { r.Units.Relation = 3 }), "modifier unit relation"},
		{"a data format", full(func(r *Full) { r.Format = 3 }), full(func(r *Full) { r.Format = 4 }), "analog data format"},
		{"a linearization", full(func(r *Full) { r.Linearization = 0x7f }),
			full(func(r *Full) { r.Linearization = 0x80 }), "linearization"},
		{"M above", full(func(r *Full) { r.M = 511 }), full(func(r *Full) { r.M = 512 }), "M"},
		{"M below", full(func(r *Full) { r.M = -512 }), full(func(r *Full) { r.M = -513 }), "M"},
		{"B above", full(func(r *Full) { r.B = 511 }), full(func(r *Full) { r.B = 512 }), "B"},
		{"B below", full(func(r *Full) { r.B = -512 }), full(func(r *Full) { r.B = -513 }), "B"},
		{"B's exponent above", full(func(r *Full) { r.BExponent = 7 }), full(func(r *Full) { r.BExponent = 8 }), "B exponent"},
		{"B's exponent below", full(func(r *Full) { r.BExponent = -8 }), full(func(r *Full) { r.BExponent = -9 }), "B exponent"},
		{"the result's exponent above", full(func(r *Full) { r.ResultExponent = 7 }),
			full(func(r *Full) { r.ResultExponent = 8 }), "result exponent"},
		{"the result's exponent below",
			full(func(r *Full) { r.ResultExponent = -8 }), full(func(r *Full) { r.ResultExponent = -9 }), "result exponent"},
		{"a tolerance", full(func(r *Full) { r.Tolerance = 63 }), full(func(r *Full) { r.Tolerance = 64 }), "tolerance"},
		{"an accuracy", full(func(r *Full) { r.Accuracy = 1023 }), full(func(r *Full) { r.Accuracy = 1024 }), "accuracy"},
		{"an accuracy's exponent", full(func(r *Full) { r.AccuracyExponent = 3 }),
			full(func(r *Full) { r.AccuracyExponent = 4 }), "accuracy exponent"},
		{"a full record's reserved direction", full(func(r *Full) { r.Direction = 2 }),
			full(func(r *Full) { r.Direction = 3 }), "sensor direction"},
		{"a compact record's reserved direction",
			compact(func(r *Compact) { r.Direction = 2 }), compact(func(r *Compact) { r.Direction = 3 }), "sensor direction"},
		{"the unit of a FRU device", compact(func(r *Compact) { r.FRULUN = 3 }),
			compact(func(r *Compact) { r.FRULUN = 4 }), "FRU device LUN"},
		{"a modifier that is no number and no letter",
			event(func(r *EventOnly) { r.ModifierType = 1 }), event(func(r *EventOnly) { r.ModifierType = 2 }),
			"id string modifier type"},
		{"a share count", event(func(r *EventOnly) { r.Count = 15 }), event(func(r *EventOnly) { r.Count = 16 }), "share count"},
		{"a modifier's offset",
			event(func(r *EventOnly) { r.ModifierOffset = 127 }), event(func(r *EventOnly) { r.ModifierOffset = 128 }),
			"id string modifier offset"},
		{"an access address that is odd",
			fruDevice(func(r *FRULocator) { r.AccessAddress = 0xfe }), fruDevice(func(r *FRULocator) { r.AccessAddress = 0xff }),
			"device access address"},
		{"the reserved FRU device", fruDevice(func(r *FRULocator) { r.Logical, r.Device = true, 0xfe }),
			fruDevice(func(r *FRULocator) { r.Logical, r.Device = true, 0xff }), "FRU device"},
		{"a device on a bus whose address is odd",
			fruDevice(func(r *FRULocator) { r.Device = 0xa2 }), fruDevice(func(r *FRULocator) { r.Device = 0xa3 }), "FRU device"},
		{"an access unit", fruDevice(func(r *FRULocator) { r.LUN = 3 }),
			fruDevice(func(r *FRULocator) { r.LUN = 4 }), "device access LUN"},
		{"a private bus", fruDevice(func(r *FRULocator) { r.Bus = 7 }),
			fruDevice(func(r *FRULocator) { r.Bus = 8 }), "private bus"},
		{"a device's channel", fruDevice(func(r *FRULocator) { r.Channel = 15 }),
			fruDevice(func(r *FRULocator) { r.Channel = 16 }), "channel"},
		{"a controller's odd address",
			manager(func(r *ControllerLocator) { r.Address = 0x20 }), manager(func(r *ControllerLocator) { r.Address = 0x21 }),
			"device slave address"},
		{"a controller's channel",
			manager(func(r *ControllerLocator) { r.Channel = 15 }), manager(func(r *ControllerLocator) { r.Channel = 16 }),
			"channel"},
		{"the reserved event initialization", manager(func(r *ControllerLocator) { r.EventMessages = 2 }),
			manager(func(r *ControllerLocator) { r.EventMessages = 3 }), "event message initialization"},
		{"a name of one character, whose length is reserved",
			full(func(r *Full) { r.IDString = "ab" }), full(func(r *Full) { r.IDString = "a" }), "id string"},
		{"a name that is too long, which is not cut", full(func(r *Full) { r.IDString = strings.Repeat("\u00e9", 16) }),
			full(func(r *Full) { r.IDString = strings.Repeat("a", 17) }), "id string"},
		{"a name outside Latin-1", full(func(r *Full) { r.IDString = "a\u00ff" }),
			full(func(r *Full) { r.IDString = "a\u0100" }), "id string"},
		{"a name that is not text", full(func(r *Full) { r.IDString = "ab" }),
			full(func(r *Full) { r.IDString = "a\xff" }), "id string"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if b, err := Encode(1, c.fits); err != nil {
				t.Errorf("the last that fits: %v", err)
			} else if _, r, err := Decode(b); err != nil || !reflect.DeepEqual(r, c.fits) {
				t.Errorf("the last that fits is read as %+v, %v, want %+v", r, err, c.fits)
			}
			b, err := Encode(1, c.not)
			if b != nil {
				t.Errorf("wrote %x", b)
			}
			wantMisfit(t, err, c.field)
		})
	}
	t.Run("the first of two that do not fit", func(t *testing.T) {
		_, err := Encode(1, full(func(r *Full) { r.Channel, r.M = 16, 512 }))
		wantMisfit(t, err, "channel")
	})
	t.Run("the id that stands for the last record", func(t *testing.T) {
		if _, err := Encode(0xfffe, &Full{}); err != nil {
			t.Error(err)
		}
		_, err := Encode(0xffff, &Full{})
		wantMisfit(t, err, "record id")
	})
}

func TestDecodeRefuses(t *testing.T) {
	for _, v := range vectors {
		b := fromHex(v.wire)
		t.Run(v.name+", cut", func(t *testing.T) {
			for n := range b {
				_, _, err := Decode(b[:n])
				wantRefusal(t, err, ipmi.ErrMalformed)
				if cut := slices.Clone(b[:n]); n >= 5 {
					cut[4] = byte(n - 5)
					_, _, err := Decode(cut)
					wantRefusal(t, err, ipmi.ErrMalformed)
				}
			}
			_, _, err := Decode(append(slices.Clone(b), 0))
			wantRefusal(t, err, ipmi.ErrMalformed)
		})
		t.Run(v.name+", filled up", func(t *testing.T) {
			long := append(slices.Clone(b), 0)
			long[4]++
			_, _, err := Decode(long)
			wantRefusal(t, err, ipmi.ErrUnserved)
		})
	}
	// Each sets bytes of a vector to what the specification reserves, or to what this package does not write.
	for _, c := range []struct {
		name   string
		vector int
		at     int
		to     byte
	}{
		{"another version", 0, 2, 0x01},
		{"another type", 0, 3, 0x13},
		{"reserved bits of a full record's unit", 0, 6, 0x35},
		{"the reserved bit of a mask", 0, 15, 0xfa},
		{"the reserved bit of a linearization", 0, 23, 0x88},
		{"reserved flags", 0, 30, 0x0d},
		{"a reserved byte", 0, 44, 1},
		{"a Unicode name", 0, 47, 0x0a},
		{"a BCD name", 0, 47, 0x4a},
		{"a packed name", 0, 47, 0x8a},
		{"a name with its reserved bit", 0, 47, 0xea},
		{"a compact record that initializes thresholds", 2, 10, 0x3a},
		{"a compact record with a data format", 2, 20, 0x34},
		{"a reserved byte of a compact record", 2, 29, 1},
		{"a reserved byte of an event-only record", 3, 14, 1},
		{"an empty name of another type", 3, 16, 0},
		{"reserved bits of a FRU device's access", 4, 7, 0xb5},
		{"reserved bits of a FRU device's channel", 4, 8, 0x91},
		{"a reserved byte of a FRU device", 4, 9, 1},
		{"reserved bits of a controller's channel", 5, 6, 0x1c},
		{"the reserved bit of a controller's initialization", 5, 7, 0xb5},
		{"a reserved byte of a controller", 5, 11, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(vectors[c.vector].wire)
			b[c.at] = c.to
			id, r, err := Decode(b)
			if id != 0 || r != nil {
				t.Errorf("read %d %+v", id, r)
			}
			wantRefusal(t, err, ipmi.ErrUnserved)
		})
	}
}
