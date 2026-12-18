// SPDX-License-Identifier: BSD-3-Clause

// Package records reads and writes what a management controller says of its sensors and its parts: the sensor data
// records (SDR) of the IPMI v2.0 specification (revision 1.1) and the areas of the Platform Management FRU Information
// Storage Definition v1.0. It converts between a sensor's raw value and its reading, and compares one with a sensor's
// thresholds.
//
// A field has the name, the code and the raw value that the specification gives it. Text is 8-bit ASCII and Latin-1 alone,
// held as UTF-8. The yaml keys are how a roost states a record.
//
// Encode and EncodeFRU refuse a value that its field cannot hold, or that the specification reserves, with ipmi.ErrValue
// and the field's name. They change nothing to make it fit, except that a date loses what is less than a minute: a text
// that is too long is refused, not cut. Decode and DecodeFRU give only what is encoded to the same bytes again. They refuse
// what is broken with ipmi.ErrMalformed, and the rest with ipmi.ErrUnserved: a controller may serve that, such as text of
// another type or a fixed length, but only as bytes. Every read is bounded by its input, and no error holds a byte of it.
package records

import (
	"bytes"

	"github.com/sineferro/tyto/internal/ipmi"
)

// Stored is a record as a repository holds it.
type Stored struct {
	ID     uint16
	Bytes  []byte
	Record Record // nil for one that is served as bytes alone
}

// SensorOf is what a full or a compact record says of its sensors, nil for another.
func SensorOf(r Record) *Sensor {
	switch r := r.(type) {
	case *Full:
		return &r.Sensor
	case *Compact:
		return &r.Sensor
	}
	return nil
}

// Keys are the sensors that a record is about: more than one where they share it, and none of a locator.
func Keys(r Record) []Key {
	var first Key
	count := uint8(1)
	switch r := r.(type) {
	case *Full:
		first = r.Key
	case *Compact:
		first, count = r.Key, max(1, r.Count)
	case *EventOnly:
		first, count = r.Key, max(1, r.Count)
	default:
		return nil
	}
	out := make([]Key, count)
	for n := range out {
		out[n] = first
		out[n].Number += uint8(n & 0xff)
	}
	return out
}

// controllerAddress is the slave address of the management controller.
const controllerAddress = 0x20

// ID is the sensor as the management controller is asked of it, and false for one of another owner.
func (k Key) ID() (ipmi.SensorID, bool) {
	return ipmi.SensorID{LUN: k.LUN, Number: k.Number}, k.Owner == controllerAddress && k.Channel == 0
}

// Record is a sensor data record: a *Full, *Compact, *EventOnly, *FRULocator or *ControllerLocator.
type Record interface {
	kind() uint8
	lay(*layout)
}

// Entity is what a sensor watches or a device belongs to.
type Entity struct {
	ID        uint8 `yaml:"id,omitempty"`
	Instance  uint8 `yaml:"instance,omitempty"`  // of seven bits; from 60h on it counts within the controller, not the system
	Container bool  `yaml:"container,omitempty"` // the entity is a logical group of its kind
}

// Key says which sensor a record is about.
type Key struct {
	Owner   uint8 `yaml:"owner,omitempty"` // an even slave address, or an odd system software id
	Channel uint8 `yaml:"channel,omitempty"`
	LUN     uint8 `yaml:"lun,omitempty"`
	Number  uint8 `yaml:"number,omitempty"`
}

// Initialization is what the initialization agent sets in a sensor, and the state it is in before.
type Initialization struct {
	Settable        bool `yaml:"settable,omitempty"`
	Scanning        bool `yaml:"scanning,omitempty"`
	Events          bool `yaml:"events,omitempty"`
	Thresholds      bool `yaml:"thresholds,omitempty"` // not in a compact record
	Hysteresis      bool `yaml:"hysteresis,omitempty"`
	SensorType      bool `yaml:"sensorType,omitempty"`
	EventsEnabled   bool `yaml:"eventsEnabled,omitempty"`
	ScanningEnabled bool `yaml:"scanningEnabled,omitempty"`
}

// Capabilities is what a sensor can do.
type Capabilities struct {
	IgnoreIfAbsent    bool  `yaml:"ignoreIfAbsent,omitempty"`
	AutoRearm         bool  `yaml:"autoRearm,omitempty"`
	HysteresisSupport uint8 `yaml:"hysteresisSupport,omitempty"` // 0 for none, or not specified
	ThresholdAccess   uint8 `yaml:"thresholdAccess,omitempty"`   // in a compact record not 2, which is thresholds that can be set
	EventControl      uint8 `yaml:"eventControl,omitempty"`
}

// Units is what a reading counts.
type Units struct {
	Percentage bool  `yaml:"percentage,omitempty"`
	Rate       uint8 `yaml:"rate,omitempty"`
	Relation   uint8 `yaml:"relation,omitempty"` // how Modifier applies to Base
	Base       uint8 `yaml:"base,omitempty"`
	Modifier   uint8 `yaml:"modifier,omitempty"`
}

// Sensor is what a full and a compact record both say of a sensor.
type Sensor struct {
	Key            `yaml:",inline"`
	Entity         Entity         `yaml:"entity,omitempty"`
	Initialization Initialization `yaml:"initialization,omitempty"`
	Capabilities   Capabilities   `yaml:"capabilities,omitempty"`
	Type           uint8          `yaml:"type,omitempty"`
	EventType      uint8          `yaml:"eventType,omitempty"`
	// Of a sensor with thresholds, the top bits of the first two masks are the lower and the upper thresholds that a
	// reading is compared with, and the third holds the thresholds that can be set above those that can be read.
	AssertionMask      uint16 `yaml:"assertionMask,omitempty"`
	DeassertionMask    uint16 `yaml:"deassertionMask,omitempty"`
	ReadingMask        uint16 `yaml:"readingMask,omitempty"`
	Units              Units  `yaml:"units,omitempty"`
	Direction          uint8  `yaml:"direction,omitempty"`
	PositiveHysteresis uint8  `yaml:"positiveHysteresis,omitempty"`
	NegativeHysteresis uint8  `yaml:"negativeHysteresis,omitempty"`
	OEM                uint8  `yaml:"oem,omitempty"`
	IDString           string `yaml:"idString,omitempty"` // empty, or of 2 to 16 characters
}

// Thresholds are raw values.
type Thresholds struct {
	LowerNonCritical    uint8 `yaml:"lowerNonCritical,omitempty"`
	LowerCritical       uint8 `yaml:"lowerCritical,omitempty"`
	LowerNonRecoverable uint8 `yaml:"lowerNonRecoverable,omitempty"`
	UpperNonCritical    uint8 `yaml:"upperNonCritical,omitempty"`
	UpperCritical       uint8 `yaml:"upperCritical,omitempty"`
	UpperNonRecoverable uint8 `yaml:"upperNonRecoverable,omitempty"`
}

// Full is the full sensor record, type 01h.
type Full struct {
	Sensor                 `yaml:",inline"`
	Factors                `yaml:",inline"`
	NominalSpecified       bool       `yaml:"nominalSpecified,omitempty"`
	NormalMaximumSpecified bool       `yaml:"normalMaximumSpecified,omitempty"`
	NormalMinimumSpecified bool       `yaml:"normalMinimumSpecified,omitempty"`
	Nominal                uint8      `yaml:"nominal,omitempty"`
	NormalMaximum          uint8      `yaml:"normalMaximum,omitempty"`
	NormalMinimum          uint8      `yaml:"normalMinimum,omitempty"`
	Maximum                uint8      `yaml:"maximum,omitempty"`
	Minimum                uint8      `yaml:"minimum,omitempty"`
	Thresholds             Thresholds `yaml:"thresholds,omitempty"`
}

// Sharing is how sensors of consecutive numbers share one record.
type Sharing struct {
	ModifierType     uint8 `yaml:"modifierType,omitempty"` // what is appended to the id string: 0 for a number, 1 for letters
	Count            uint8 `yaml:"shareCount,omitempty"`
	EntityIncrements bool  `yaml:"entityIncrements,omitempty"`
	ModifierOffset   uint8 `yaml:"modifierOffset,omitempty"`
}

// Compact is the compact sensor record, type 02h.
type Compact struct {
	Sensor  `yaml:",inline"`
	FRULUN  uint8 `yaml:"fruLUN,omitempty"`
	Sharing `yaml:",inline"`
}

// EventOnly is the event-only record, type 03h.
type EventOnly struct {
	Key       `yaml:",inline"`
	FRULUN    uint8  `yaml:"fruLUN,omitempty"`
	Entity    Entity `yaml:"entity,omitempty"`
	Type      uint8  `yaml:"type,omitempty"`
	EventType uint8  `yaml:"eventType,omitempty"`
	Direction uint8  `yaml:"direction,omitempty"`
	Sharing   `yaml:",inline"`
	OEM       uint8  `yaml:"oem,omitempty"`
	IDString  string `yaml:"idString,omitempty"`
}

// FRULocator is the FRU device locator record, type 11h.
type FRULocator struct {
	AccessAddress uint8 `yaml:"accessAddress,omitempty"`
	Device        uint8 `yaml:"device,omitempty"` // a FRU device id where Logical, else the slave address of the device
	Logical       bool  `yaml:"logical,omitempty"`
	LUN           uint8 `yaml:"lun,omitempty"`
	Bus           uint8 `yaml:"bus,omitempty"`
	Channel       uint8 `yaml:"channel,omitempty"`

	DeviceType         uint8  `yaml:"deviceType,omitempty"`
	DeviceTypeModifier uint8  `yaml:"deviceTypeModifier,omitempty"`
	Entity             Entity `yaml:"entity,omitempty"`
	OEM                uint8  `yaml:"oem,omitempty"`
	IDString           string `yaml:"idString,omitempty"`
}

// ControllerLocator is the management controller device locator record, type 12h.
type ControllerLocator struct {
	Address uint8 `yaml:"address,omitempty"`
	Channel uint8 `yaml:"channel,omitempty"`

	SystemPowerNotification bool  `yaml:"systemPowerNotification,omitempty"`
	DevicePowerNotification bool  `yaml:"devicePowerNotification,omitempty"`
	Static                  bool  `yaml:"static,omitempty"`
	LogsAgentErrors         bool  `yaml:"logsAgentErrors,omitempty"`
	LogAccessErrors         bool  `yaml:"logAccessErrors,omitempty"`
	EventMessages           uint8 `yaml:"eventMessages,omitempty"`

	ChassisDevice    bool `yaml:"chassisDevice,omitempty"`
	Bridge           bool `yaml:"bridge,omitempty"`
	EventGenerator   bool `yaml:"eventGenerator,omitempty"`
	EventReceiver    bool `yaml:"eventReceiver,omitempty"`
	InventoryDevice  bool `yaml:"inventoryDevice,omitempty"`
	LogDevice        bool `yaml:"logDevice,omitempty"`
	RepositoryDevice bool `yaml:"repositoryDevice,omitempty"`
	SensorDevice     bool `yaml:"sensorDevice,omitempty"`

	Entity   Entity `yaml:"entity,omitempty"`
	OEM      uint8  `yaml:"oem,omitempty"`
	IDString string `yaml:"idString,omitempty"`
}

const (
	headerLength = 5
	version      = 0x51
	lastID       = 0xffff // what Get SDR calls the last record, whatever its id
)

// Encode writes a record with its header.
func Encode(id uint16, r Record) ([]byte, error) {
	if id == lastID {
		return nil, misfit("record id")
	}
	l := layout{b: []byte{uint8(id & 0xff), uint8(id >> 8), version, r.kind(), 0}}
	r.lay(&l)
	if l.misfit != "" {
		return nil, misfit(l.misfit)
	}
	l.b[headerLength-1] = uint8((len(l.b) - headerLength) & 0xff)
	return l.b, nil
}

// Decode reads a record and its id.
func Decode(b []byte) (uint16, Record, error) {
	if len(b) < headerLength || int(b[headerLength-1]) != len(b)-headerLength {
		return 0, nil, malformed("record length")
	}
	var r Record
	for _, known := range []Record{&Full{}, &Compact{}, &EventOnly{}, &FRULocator{}, &ControllerLocator{}} {
		if known.kind() == b[3] {
			r = known
		}
	}
	if r == nil {
		return 0, nil, unserved("record type")
	}
	l := layout{b: b, reading: true, at: headerLength}
	r.lay(&l)
	if l.short {
		return 0, nil, malformed("short record")
	}
	id := uint16(b[0]) | uint16(b[1])<<8
	if again, err := Encode(id, r); err != nil || !bytes.Equal(again, b) {
		return 0, nil, errForm
	}
	return id, r, nil
}

const (
	highestLUN     = 3
	highestChannel = 0x0f
)

func (e *Entity) lay(l *layout) {
	l.byte(whole(&e.ID))
	l.byte(flag(&e.Container), number("entity instance", 7, 0x7f, &e.Instance))
}

// lay takes what a record says of the FRU device's unit, which a full record has no place for.
func (k *Key) lay(l *layout, fru part) {
	l.byte(whole(&k.Owner))
	l.byte(number("channel", 4, highestChannel, &k.Channel), fru, number("sensor owner LUN", 2, highestLUN, &k.LUN))
	l.byte(number("sensor number", 8, 0xfe, &k.Number))
}

func fruLUN(v *uint8) part { return number("FRU device LUN", 2, highestLUN, v) }

const thresholdBased = 1 // the event type of a sensor with thresholds

// HasThresholds says whether the sensor compares a reading with thresholds, and not whether it has any.
func (s *Sensor) HasThresholds() bool { return s.EventType == thresholdBased }

// lay takes the parts that a full and a compact record do not share.
func (s *Sensor) lay(l *layout, fru, format part) {
	s.Key.lay(l, fru)
	s.Entity.lay(l)
	i, c, u := &s.Initialization, &s.Capabilities, &s.Units
	l.byte(flag(&i.Settable), flag(&i.Scanning), flag(&i.Events), flag(&i.Thresholds),
		flag(&i.Hysteresis), flag(&i.SensorType), flag(&i.EventsEnabled), flag(&i.ScanningEnabled))
	l.byte(flag(&c.IgnoreIfAbsent), flag(&c.AutoRearm), number("hysteresis support", 2, 3, &c.HysteresisSupport),
		number("threshold access", 2, 3, &c.ThresholdAccess), number("event message control", 2, 3, &c.EventControl))
	l.byte(whole(&s.Type))
	l.byte(whole(&s.EventType))
	reading := uint16(0x7fff)
	if s.HasThresholds() {
		reading = 0x3f3f
	}
	l.mask("assertion mask", 0x7fff, &s.AssertionMask)
	l.mask("deassertion mask", 0x7fff, &s.DeassertionMask)
	l.mask("reading mask", reading, &s.ReadingMask)
	l.byte(format, number("rate unit", 3, 6, &u.Rate), number("modifier unit relation", 2, 2, &u.Relation), flag(&u.Percentage))
	l.byte(whole(&u.Base))
	l.byte(whole(&u.Modifier))
}

func direction(v *uint8) part { return number("sensor direction", 2, 2, v) }

func (*Full) kind() uint8 { return 0x01 }

func (r *Full) lay(l *layout) {
	r.Sensor.lay(l, always(2, 0), number("analog data format", 2, 3, &r.Format))
	r.Factors.lay(l, direction(&r.Direction))
	l.byte(always(5, 0), flag(&r.NormalMinimumSpecified), flag(&r.NormalMaximumSpecified), flag(&r.NominalSpecified))
	t := &r.Thresholds
	for _, v := range []*uint8{&r.Nominal, &r.NormalMaximum, &r.NormalMinimum, &r.Maximum, &r.Minimum,
		&t.UpperNonRecoverable, &t.UpperCritical, &t.UpperNonCritical,
		&t.LowerNonRecoverable, &t.LowerCritical, &t.LowerNonCritical, &r.PositiveHysteresis, &r.NegativeHysteresis} {
		l.byte(whole(v))
	}
	l.reserved(2)
	l.byte(whole(&r.OEM))
	l.id(&r.IDString)
}

// lay is the factors from the linearization on. Their last bits before the exponents are the sensor's direction.
func (f *Factors) lay(l *layout, direction part) {
	l.fit("M", f.M >= -512 && f.M <= 511)
	l.fit("B", f.B >= -512 && f.B <= 511)
	l.fit("accuracy", f.Accuracy <= 0x3ff)
	l.fit("B exponent", f.BExponent >= -8 && f.BExponent <= 7)
	l.fit("result exponent", f.ResultExponent >= -8 && f.ResultExponent <= 7)
	low, high := func(v int16) uint8 { return uint8(v & 0xff) }, func(v int16) uint8 { return uint8(v >> 8 & 3) }
	mLow, mHigh, bLow, bHigh := low(f.M), high(f.M), low(f.B), high(f.B)
	accuracyLow, accuracyHigh := uint8(f.Accuracy&0x3f), uint8(f.Accuracy>>6&0xf)
	b, result := uint8(f.BExponent&0xf), uint8(f.ResultExponent&0xf)

	l.byte(always(1, 0), number("linearization", 7, 0x7f, &f.Linearization))
	l.byte(whole(&mLow))
	l.byte(bits(2, &mHigh), number("tolerance", 6, 0x3f, &f.Tolerance))
	l.byte(whole(&bLow))
	l.byte(bits(2, &bHigh), bits(6, &accuracyLow))
	l.byte(bits(4, &accuracyHigh), number("accuracy exponent", 2, 3, &f.AccuracyExponent), direction)
	l.byte(bits(4, &result), bits(4, &b))
	if l.reading {
		f.M, f.B = signed10(mHigh, mLow), signed10(bHigh, bLow)
		f.Accuracy = uint16(accuracyHigh)<<6 | uint16(accuracyLow)
		f.BExponent, f.ResultExponent = signed4(b), signed4(result)
	}
}

func signed10(high, low uint8) int16 { return (int16(high)<<8 | int16(low)) ^ 0x200 - 0x200 }

func signed4(v uint8) int8 { return int8(v&0xf) ^ 8 - 8 }

func (*Compact) kind() uint8 { return 0x02 }

func (r *Compact) lay(l *layout) {
	const noFormat = 3
	r.Sensor.lay(l, fruLUN(&r.FRULUN), always(2, noFormat))
	l.fit("threshold initialization", !r.Initialization.Thresholds)
	l.fit("threshold access", r.Capabilities.ThresholdAccess != 2)
	r.Sharing.lay(l, &r.Direction)
	l.byte(whole(&r.PositiveHysteresis))
	l.byte(whole(&r.NegativeHysteresis))
	l.reserved(3)
	l.byte(whole(&r.OEM))
	l.id(&r.IDString)
}

func (s *Sharing) lay(l *layout, sensorDirection *uint8) {
	l.byte(direction(sensorDirection), number("id string modifier type", 2, 1, &s.ModifierType),
		number("share count", 4, 0xf, &s.Count))
	l.byte(flag(&s.EntityIncrements), number("id string modifier offset", 7, 0x7f, &s.ModifierOffset))
}

func (*EventOnly) kind() uint8 { return 0x03 }

func (r *EventOnly) lay(l *layout) {
	r.Key.lay(l, fruLUN(&r.FRULUN))
	r.Entity.lay(l)
	l.byte(whole(&r.Type))
	l.byte(whole(&r.EventType))
	r.Sharing.lay(l, &r.Direction)
	l.reserved(1)
	l.byte(whole(&r.OEM))
	l.id(&r.IDString)
}

func (*FRULocator) kind() uint8 { return 0x11 }

func (r *FRULocator) lay(l *layout) {
	l.fit("device access address", r.AccessAddress&1 == 0)
	l.byte(whole(&r.AccessAddress))
	l.fit("FRU device", r.Logical && r.Device != 0xff || !r.Logical && r.Device&1 == 0)
	l.byte(whole(&r.Device))
	l.byte(flag(&r.Logical), always(2, 0), number("device access LUN", 2, highestLUN, &r.LUN),
		number("private bus", 3, 7, &r.Bus))
	l.byte(number("channel", 4, highestChannel, &r.Channel), always(4, 0))
	l.reserved(1)
	l.byte(whole(&r.DeviceType))
	l.byte(whole(&r.DeviceTypeModifier))
	r.Entity.lay(l)
	l.byte(whole(&r.OEM))
	l.id(&r.IDString)
}

func (*ControllerLocator) kind() uint8 { return 0x12 }

func (r *ControllerLocator) lay(l *layout) {
	l.fit("device slave address", r.Address&1 == 0)
	l.byte(whole(&r.Address))
	l.byte(always(4, 0), number("channel", 4, highestChannel, &r.Channel))
	l.byte(flag(&r.SystemPowerNotification), flag(&r.DevicePowerNotification), flag(&r.Static), always(1, 0),
		flag(&r.LogsAgentErrors), flag(&r.LogAccessErrors), number("event message initialization", 2, 2, &r.EventMessages))
	l.byte(flag(&r.ChassisDevice), flag(&r.Bridge), flag(&r.EventGenerator), flag(&r.EventReceiver),
		flag(&r.InventoryDevice), flag(&r.LogDevice), flag(&r.RepositoryDevice), flag(&r.SensorDevice))
	l.reserved(3)
	r.Entity.lay(l)
	l.byte(whole(&r.OEM))
	l.id(&r.IDString)
}
