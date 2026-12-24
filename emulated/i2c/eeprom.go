// SPDX-License-Identifier: BSD-3-Clause

package i2c

import "sync"

// pages is the sizes of the 24C parts that take one address of their bus and the bytes of a page of each. Those up to 256
// bytes take one byte of address, and the others two.
var pages = map[int]int{128: 8, 256: 8, 4 << 10: 32, 8 << 10: 32, 16 << 10: 64, 32 << 10: 64, 64 << 10: 128}

// EEPROM is a 24C part. It does not answer until it is set to an image.
type EEPROM struct {
	mu      sync.Mutex
	present bool
	mem     []byte
	width   int // bytes of address
	page    int

	ptr   int
	have  int // bytes of the address received in this write
	setup int
}

// NewEEPROM is a part of size bytes, and false where there is no 24C part of that size on one address of its bus.
func NewEEPROM(size int) (*EEPROM, bool) {
	page, ok := pages[size]
	if !ok {
		return nil, false
	}
	e := &EEPROM{mem: make([]byte, size), width: 1, page: page}
	if size > 256 {
		e.width = 2
	}
	return e, true
}

// Set is what the part holds: image, then blank to its end, which replaces what the firmware wrote. Nil is a part that is not
// there. It is false, and nothing changes, where the image is longer than the part.
func (e *EEPROM) Set(image []byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(image) > len(e.mem) {
		return false
	}
	e.present = image != nil
	if e.present {
		n := copy(e.mem, image)
		for i := n; i < len(e.mem); i++ {
			e.mem[i] = 0xff
		}
	}
	return true
}

// Start follows Device.
func (e *EEPROM) Start(read bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !read {
		e.have, e.setup = 0, 0
	}
	return e.present
}

// Write follows Device: the first bytes of a transfer are the address, and each byte after it is written where the address
// is, which then moves on, round its page.
func (e *EEPROM) Write(b byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.have < e.width {
		e.setup = e.setup<<8 | int(b)
		if e.have++; e.have == e.width {
			e.ptr = e.setup & (len(e.mem) - 1)
		}
		return true
	}
	e.mem[e.ptr] = b
	e.ptr = e.ptr&^(e.page-1) | (e.ptr+1)&(e.page-1)
	return true
}

// Read follows Device: the byte at the address, which then moves on round the whole part.
func (e *EEPROM) Read() byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	b := e.mem[e.ptr]
	e.ptr = (e.ptr + 1) & (len(e.mem) - 1)
	return b
}
