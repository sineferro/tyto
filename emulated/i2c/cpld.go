// SPDX-License-Identifier: BSD-3-Clause

package i2c

import "sync"

// CPLD is a register file of 256 bytes, read through a pointer that moves on at each byte, and as one file through a read.
// The firmware cannot write it: what a register holds is the board's. A register nothing set reads as 0.
type CPLD struct {
	mu      sync.Mutex
	regs    [256]byte
	snap    [256]byte // the file as it was at the start of the read under way, which the read answers from throughout
	ptr     byte
	pointed bool
	silent  bool
}

// NewCPLD is a register file of zeros.
func NewCPLD() *CPLD { return &CPLD{} }

// Set is what every register holds, at once, so that no read meets some of them as the board was and the rest as it is.
func (c *CPLD) Set(regs [256]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.regs = regs
}

// SetSilent has the part refuse its address, as one does whose CPLD holds no design.
func (c *CPLD) SetSilent(silent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.silent = silent
}

// Start follows Device.
func (c *CPLD) Start(read bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pointed = !read
	if read {
		c.snap = c.regs
	}
	return !c.silent
}

// Write follows Device: the pointer is the only byte it takes.
func (c *CPLD) Write(b byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pointed {
		return false
	}
	c.pointed, c.ptr = false, b
	return true
}

// Read follows Device.
func (c *CPLD) Read() byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.snap[c.ptr]
	c.ptr++
	return b
}
