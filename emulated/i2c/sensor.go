// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"math"
	"sync"
)

// The registers of the LM75, and its range, in half degrees.
const (
	regTemp = iota
	regConfig
	regHyst
	regOver

	lowest  = -55 * 2
	highest = 125 * 2
	// A temperature is nine bits, the top of two bytes: the whole degrees and then the half.
	half    = 0x80
	shifted = 7
)

// Sensor is a temperature sensor of the LM75 kind. It does not answer until it is set to a reading. Its limits and its
// configuration are the firmware's to write, and keep what it wrote until the process ends.
type Sensor struct {
	mu    sync.Mutex
	valid bool
	temp  uint16
	conf  byte
	limit [2]uint16 // the hysteresis and the overtemperature, as the reading

	ptr     byte
	pointed bool // the next byte written is the pointer
	refused bool // the pointer of this transfer was past the last register, so the part takes no byte of it
	moved   int  // bytes written to the register, or read from it, in this transfer
	snap    uint16
}

// NewSensor is a sensor with the data sheet's limits, 75 C and 80 C, and no reading.
func NewSensor() *Sensor {
	return &Sensor{limit: [2]uint16{reading(150), reading(160)}}
}

func reading(halves int) uint16 { return uint16(halves&0x1ff) << shifted } //nolint:gosec // nine bits

// Set is the temperature, in degrees: rounded to a half, and kept to the part's range. It is a part that does not answer
// where valid is false, as one without power.
func (s *Sensor) Set(celsius float64, valid bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.valid = valid && !math.IsNaN(celsius)
	if s.valid {
		s.temp = reading(int(max(lowest, min(highest, math.Round(celsius*2)))))
	}
}

// Start follows Device.
func (s *Sensor) Start(read bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pointed, s.refused, s.moved = !read, false, 0
	return s.valid
}

// Write follows Device: the first byte of a transfer is the pointer, and the rest the register's.
func (s *Sensor) Write(b byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused {
		return false
	}
	if s.pointed {
		s.pointed = false
		if b > regOver {
			s.refused = true
			return false
		}
		s.ptr = b
		return true
	}
	n := s.moved
	s.moved++
	switch {
	case s.ptr == regConfig && n == 0:
		s.conf = b
	case s.ptr >= regHyst && n < 2:
		l := &s.limit[s.ptr-regHyst]
		if n == 0 {
			*l = uint16(b)<<8 | *l&half
		} else {
			*l = *l&0xff00 | uint16(b)&half
		}
	default:
		return false
	}
	return true
}

// Read follows Device: a register of two bytes gives its first and then its second, and goes on from the first again; the
// reading is the one taken at the first byte.
func (s *Sensor) Read() byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.moved
	s.moved++
	if s.ptr == regConfig {
		return s.conf
	}
	if n%2 == 0 {
		s.snap = s.temp
		if s.ptr != regTemp {
			s.snap = s.limit[s.ptr-regHyst]
		}
		return byte(s.snap >> 8)
	}
	return byte(s.snap & 0xff)
}
