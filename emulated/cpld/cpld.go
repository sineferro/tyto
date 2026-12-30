// SPDX-License-Identifier: BSD-3-Clause

// Package cpld plays the configuration port of a board's CPLD on an I2C bus, by which an emulated controller's firmware reads
// and writes the design.
package cpld

import (
	"encoding/binary"
	"sync"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
)

// idle is what a read gives where nothing drives the bus.
const idle = 0xff

// pageSize is the bytes of a page of configuration flash.
const pageSize = 16

// maxTransfer is the most bytes a transfer to a configuration port writes: a command, its operands and a page.
const maxTransfer = 4 + pageSize

// The polls a part answers busy after it was asked to erase, and after DONE. A page is programmed before the programmer's
// first poll, as on the chip.
const (
	erasePolls = 2
	donePolls  = 1
)

// The bits of the status register.
const (
	statusDone    = 1 << 8
	statusEnabled = 1 << 9
	statusBusy    = 1 << 12
	statusFail    = 1 << 13
	statusInvalid = 1 << 28
)

// The commands of a configuration port.
const (
	cmdReadID       = 0xe0
	cmdEnable       = 0x74
	cmdEnableOff    = 0xc6
	cmdBusy         = 0xf0
	cmdStatus       = 0x3c
	cmdErase        = 0x0e
	cmdEraseUFM     = 0xcb
	cmdRewind       = 0x46
	cmdRewindUFM    = 0x47
	cmdSetAddress   = 0xb4
	cmdProgram      = 0x70
	cmdProgramUFM   = 0xc9
	cmdReadFlash    = 0x73
	cmdReadUFM      = 0xca
	cmdSetUsercode  = 0xc2
	cmdUsercode     = 0xc0
	cmdSetFeature   = 0xe4
	cmdFeature      = 0xe7
	cmdSetFEABits   = 0xf8
	cmdFEABits      = 0xfb
	cmdDone         = 0x5e
	cmdDisable      = 0x26
	cmdRefresh      = 0x79
	cmdSecurity     = 0xce
	cmdSecurityPlus = 0xcf
	cmdOTP          = 0xf9
	cmdBypass       = 0xff
)

// form is how many bytes a command takes, its opcode among them.
type form struct{ least, most int }

var forms = map[byte]form{
	cmdReadID: {4, 4}, cmdBusy: {4, 4}, cmdStatus: {4, 4}, cmdUsercode: {4, 4}, cmdFeature: {4, 4}, cmdFEABits: {4, 4},
	cmdReadFlash: {4, 4}, cmdReadUFM: {4, 4}, cmdErase: {4, 4}, cmdEraseUFM: {4, 4}, cmdRewind: {4, 4}, cmdRewindUFM: {4, 4},
	cmdDone: {4, 4}, cmdSecurity: {4, 4}, cmdSecurityPlus: {4, 4}, cmdBypass: {1, 4},
	// These are listed with two operand bytes, and programmers send three too.
	cmdEnable: {3, 4}, cmdEnableOff: {3, 4}, cmdDisable: {3, 4}, cmdRefresh: {3, 4},
	cmdProgram: {5, maxTransfer}, cmdProgramUFM: {5, maxTransfer}, cmdSetAddress: {8, 8}, cmdSetUsercode: {8, 8},
	cmdSetFeature: {12, 12}, cmdSetFEABits: {6, 6}, cmdOTP: {4, 12},
}

type chip struct {
	id      uint32
	cf, ufm int
}

// chips are the parts that can be played: the identity each answers and its pages of configuration and of user flash.
var chips = map[string]chip{
	"lcmxo2-4000hc":  {0x012bc043, 5758, 767},
	"lcmxo3lf-4300c": {0x612bc043, 5758, 767},
}

// The modes of the configuration port: closed, open while the design runs, and open with the design stopped.
const (
	modeOff = iota
	modeTransparent
	modeOffline
)

type flash struct {
	cf, ufm  []byte
	usercode uint32
	done     bool
	written  int // pages of configuration since the last erase
	feature  [8]byte
	feabits  [2]byte
}

// Port is the configuration port of a CPLD that keeps its design in flash. What is written there takes force when
// the part next configures itself: at a power cycle or when told to. A design whose flash is not whole leaves the part with
// none, its port still answering. No design is interpreted.
type Port struct {
	mu           sync.Mutex
	chip         chip
	flash        flash
	usercode     uint32 // of the design in force
	valid        bool
	absent       bool
	mode         int
	page         int
	inUFM        bool
	fail         bool
	invalid      bool
	busy         int
	data         []byte // of the transfer under way
	answer       []byte // what a read gets
	reconfigured func()
	seams        seams
}

// Has says whether the configuration port of the CPLD of that name is played.
func Has(name string) bool {
	_, ok := chips[name]
	return ok
}

// New is a blank part of chip, and false for a chip that is not played. It calls reconfigured, which must return
// at once and not call the part, after the firmware has had it configure itself again.
func New(chip string, reconfigured func()) (*Port, bool) {
	ch, ok := chips[chip]
	if !ok {
		return nil, false
	}
	c := &Port{chip: ch, reconfigured: reconfigured, data: make([]byte, 0, maxTransfer)}
	c.flash.cf, c.flash.ufm = make([]byte, ch.cf*pageSize), make([]byte, ch.ufm*pageSize)
	return c, true
}

// Load gives the part a design as its maker would, in flash and in force: of usercode where valid, and else none.
func (c *Port) Load(usercode uint32, valid bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.flash.cf)
	if !valid {
		usercode = 0
	}
	c.flash.usercode, c.flash.done, c.flash.written = usercode, valid, 0
	if valid {
		c.flash.written = 1
	}
	c.restart()
	c.configure()
}

// Running is the usercode of the design in force, and whether there is one.
func (c *Port) Running() (uint32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usercode, c.valid
}

// PowerCycle drops what the part holds without power and configures it again from flash.
func (c *Port) PowerCycle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restart()
	c.configure()
}

// SetPresent has the part answer or not.
func (c *Port) SetPresent(present bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.absent = !present
}

func (c *Port) restart() {
	c.mode, c.page, c.inUFM, c.fail, c.invalid, c.busy = modeOff, 0, false, false, false, 0
	c.data, c.answer = c.data[:0], nil
}

func (c *Port) configure() {
	c.valid = c.flash.done && c.flash.written > 0
	c.usercode = 0
	if c.valid {
		c.usercode = c.flash.usercode
	}
}

func (c *Port) reload() {
	c.configure()
	c.reconfigured()
}

// Start follows Device. A command ends where the read of its answer starts.
func (c *Port) Start(read bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.absent {
		return false
	}
	if read {
		c.end()
	} else {
		c.data, c.answer = c.data[:0], nil
	}
	return true
}

// Write follows Device: a byte past what the command takes is acknowledged and ignored.
func (c *Port) Write(b byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	most := 4
	if len(c.data) > 0 {
		if f, ok := forms[c.data[0]]; ok {
			most = f.most
		}
	}
	if len(c.data) < most {
		c.data = append(c.data, b)
	}
	return true
}

// Read follows Device.
func (c *Port) Read() byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.answer) == 0 {
		return idle
	}
	b := c.answer[0]
	c.answer = c.answer[1:]
	return b
}

// Stop ends the command of the transfer and what was left of its answer.
func (c *Port) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.end()
	c.answer = nil
}

// end runs the command written, once.
func (c *Port) end() {
	data := c.data
	c.data = c.data[:0]
	if len(data) == 0 {
		return
	}
	op := data[0]
	f, known := forms[op]
	switch {
	case !known || len(data) < f.least:
		c.fail, c.invalid = true, true
		return
	case c.mode == modeOff:
		switch op {
		case cmdReadID, cmdBusy, cmdStatus, cmdUsercode, cmdBypass, cmdEnable, cmdEnableOff, cmdDisable, cmdRefresh:
		default:
			c.fail, c.invalid = true, true
			return
		}
	}
	c.run(op, data)
}

func (c *Port) run(op byte, data []byte) {
	switch op {
	case cmdReadID:
		c.answer = binary.BigEndian.AppendUint32(nil, c.chip.id)
	case cmdBusy:
		c.answer = []byte{0}
		if c.busy > 0 {
			c.answer[0] = 0x80
		}
		c.polled()
	case cmdStatus:
		c.answer = binary.BigEndian.AppendUint32(nil, c.status())
		c.polled()
	case cmdUsercode:
		c.answer = binary.BigEndian.AppendUint32(nil, c.flash.usercode)
	case cmdEnable, cmdEnableOff:
		c.fail, c.invalid = false, false
		c.mode = modeTransparent
		if op == cmdEnableOff {
			c.mode = modeOffline
		}
	case cmdDisable:
		offline := c.mode == modeOffline
		c.mode, c.fail, c.invalid = modeOff, false, false
		if offline {
			c.reload()
		}
	case cmdRefresh:
		c.restart()
		c.reload()
	case cmdErase:
		c.erase(data[1])
	case cmdEraseUFM:
		clear(c.flash.ufm)
		c.busy = erasePolls
	case cmdRewind, cmdRewindUFM:
		c.page, c.inUFM = 0, op == cmdRewindUFM
	case cmdSetAddress:
		c.inUFM, c.page = data[4]&0xf0 == 0x40, int(binary.BigEndian.Uint16(data[6:])&0x3fff)
		if c.page >= len(c.sector())/pageSize {
			c.fail = true
		}
	case cmdProgram, cmdProgramUFM:
		c.program(op == cmdProgramUFM, data[4:])
	case cmdReadFlash, cmdReadUFM:
		c.read(op == cmdReadUFM, data[1:])
	case cmdSetUsercode:
		c.flash.usercode = binary.BigEndian.Uint32(data[4:])
	case cmdSetFeature:
		copy(c.flash.feature[:], data[4:])
	case cmdFeature:
		c.answer = append([]byte(nil), c.flash.feature[:]...)
	case cmdSetFEABits:
		copy(c.flash.feabits[:], data[4:])
	case cmdFEABits:
		c.answer = append([]byte(nil), c.flash.feabits[:]...)
	case cmdDone:
		c.flash.done = true
		c.busy = donePolls
	}
}

// polled counts a poll of the busy flag, which a programmer makes by either command.
func (c *Port) polled() {
	if c.busy > 0 {
		c.busy--
	}
}

func (c *Port) status() uint32 {
	var s uint32
	for bit, on := range map[uint32]bool{statusDone: c.flash.done, statusEnabled: c.mode != modeOff, statusBusy: c.busy > 0,
		statusFail: c.fail, statusInvalid: c.invalid} {
		if on {
			s |= bit
		}
	}
	return s
}

// erase clears the sectors of which: the configuration SRAM, which is not modelled, the feature row, the configuration
// flash and the user flash.
func (c *Port) erase(which byte) {
	if which&0x02 != 0 {
		c.flash.feature, c.flash.feabits = [8]byte{}, [2]byte{}
	}
	if which&0x04 != 0 {
		clear(c.flash.cf)
		c.flash.usercode, c.flash.done, c.flash.written = 0, false, 0
	}
	if which&0x08 != 0 {
		clear(c.flash.ufm)
	}
	c.busy = erasePolls
}

func (c *Port) sector() []byte {
	if c.inUFM {
		return c.flash.ufm
	}
	return c.flash.cf
}

// program writes a page, the rest of a short one left erased, and moves to the next.
func (c *Port) program(ufm bool, b []byte) {
	s := c.sector()
	if ufm != c.inUFM || c.page >= len(s)/pageSize {
		c.fail = true
		return
	}
	at := s[c.page*pageSize:][:pageSize]
	clear(at)
	copy(at, b)
	c.page++
	if !ufm {
		c.flash.written++
		c.hookWritten()
	}
}

// read answers one page: a read of more gives bytes in an order that no programmer known here asks for.
func (c *Port) read(ufm bool, operands []byte) {
	s := c.sector()
	if ufm != c.inUFM || binary.BigEndian.Uint16(operands[1:]) != 1 || c.page >= len(s)/pageSize {
		c.fail = true
		return
	}
	c.answer = append([]byte(nil), s[c.page*pageSize:][:pageSize]...)
	c.page++
}

// Reset is the part three addresses up from the configuration port: any write to it resets the port.
func (c *Port) Reset() i2c.Device { return resetter{c} }

type resetter struct{ c *Port }

func (r resetter) Start(bool) bool {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	return !r.c.absent
}

func (r resetter) Write(byte) bool {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.restart()
	return true
}

func (resetter) Read() byte { return idle }
