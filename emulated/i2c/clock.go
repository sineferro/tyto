// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"sync"
	"time"
)

// The registers of the NCT3018Y: the time, in BCD but for the weekday, an alarm after each of its first three fields, and the
// control, status and clock-out. The rest, the part register among them, read as 0 and keep nothing.
const (
	regSecond  = 0x00
	regMinute  = 0x02
	regHour    = 0x04
	regWeekday = 0x06
	regDay     = 0x07
	regMonth   = 0x08
	regYear    = 0x09
	regStatus  = 0x0b
	chipRegs   = 0x0d

	battery = 0x07 // the status bits that say the battery holds the time; a driver refuses a time where they read 0
)

// Clock is a real-time clock of the NCT3018Y kind. It tells the time it is given, in the years 2000 to 2099. A write
// transfer that leaves its time registers holding a valid time gives it back at its stop, or at the repeated start that ends
// it; one that leaves none, or is cut off, gives nothing, and each start reads the time it is given again, so that no time
// is held from one transfer to the next. The bits of those registers that the chip ignores are ignored. Its alarms, control
// and clock-out keep what is written and do nothing.
type Clock struct {
	now func() time.Time
	set func(time.Time)

	mu      sync.Mutex
	kept    [chipRegs]byte // the registers that hold what was written
	file    [chipRegs]byte // the file as it was at the start of the transfer, with what a write has put in it
	base    time.Time      // the time it was at the start of the write under way
	ptr     byte
	pointed bool
	written bool // a time register was written since the start
}

// HasClock says whether the clock chip of that name is played: the one whose registers a Clock has.
func HasClock(name string) bool { return name == "nct3018y" }

// NewClock is a chip that tells what now says, and gives set the time each write of the firmware leaves, once it has ended.
// It does not answer where now is nil; where set is nil, what is written is dropped. Both return without waiting.
func NewClock(now func() time.Time, set func(time.Time)) *Clock { return &Clock{now: now, set: set} }

// Start follows Device.
func (c *Clock) Start(read bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now == nil {
		return false
	}
	c.pointed, c.written, c.base = !read, false, c.now().UTC()
	c.file = c.kept
	c.file[regSecond], c.file[regMinute], c.file[regHour] = bcd(c.base.Second()), bcd(c.base.Minute()), bcd(c.base.Hour())
	c.file[regWeekday] = byte(c.base.Weekday()) //nolint:gosec // 0 to 6
	c.file[regDay], c.file[regMonth], c.file[regYear] = bcd(c.base.Day()), bcd(int(c.base.Month())), bcd(c.base.Year()%100)
	c.file[regStatus] |= battery
	return true
}

// Write follows Device: the first byte of a transfer is the pointer, and each after it the register's at the pointer.
func (c *Clock) Write(b byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pointed {
		c.pointed, c.ptr = false, b
		return true
	}
	at := c.ptr
	c.ptr++
	switch {
	case at >= chipRegs:
	case at == regSecond || at == regMinute || at == regHour || at >= regDay && at <= regYear:
		c.file[at], c.written = b, true
	default:
		c.kept[at] = b
	}
	return true
}

// Stop gives set the time a write transfer left in the file, where it left one. A driver writes a date over several bytes, so
// that a file holds none until the last of them.
func (c *Clock) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.written {
		c.written = false
		c.take()
	}
}

// Repeat ends a write as Stop does: a chip that had what was written has it whether or not the bus was let go.
func (c *Clock) Repeat() { c.Stop() }

// timeBits are the bits of each time register that the chip keeps.
var timeBits = [chipRegs]byte{regSecond: 0x7f, regMinute: 0x7f, regHour: 0x3f, regDay: 0x3f, regMonth: 0x1f, regYear: 0xff}

func (c *Clock) take() {
	var v [chipRegs]int
	for at, bits := range timeBits {
		if bits == 0 {
			continue
		}
		b := c.file[at] & bits
		if b>>4 > 9 || b&0x0f > 9 {
			return
		}
		v[at] = int(b>>4)*10 + int(b&0x0f)
	}
	year, month := 2000+v[regYear], time.Month(v[regMonth])
	t := time.Date(year, month, v[regDay], v[regHour], v[regMinute], v[regSecond], 0, time.UTC)
	if t.Year() != year || t.Month() != month || t.Day() != v[regDay] || t.Hour() != v[regHour] ||
		t.Minute() != v[regMinute] || t.Second() != v[regSecond] || c.set == nil {
		return
	}
	// The fraction of the second goes on: cut off, it would be lost again at each register a driver writes.
	c.set(t.Add(c.base.Sub(c.base.Truncate(time.Second))))
}

// Read follows Device.
func (c *Clock) Read() byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b byte
	if c.ptr < chipRegs {
		b = c.file[c.ptr]
	}
	c.ptr++
	return b
}

func bcd(n int) byte { return byte(n/10<<4 | n%10) } //nolint:gosec // two digits
