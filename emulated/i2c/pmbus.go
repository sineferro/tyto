// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"maps"
	"math"
	"sync"
)

// Reading is one of the quantities a PMBus power part measures.
type Reading int

// The readings: input volts, output volts, output amperes, input watts and degrees Celsius.
const (
	VIN Reading = iota
	VOUT
	IOUT
	PIN
	TEMP
	Readings
)

// ReadingNames are the names of the readings, as a recipe keys the signals of a part by them.
var ReadingNames = [Readings]string{VIN: "vin", VOUT: "vout", IOUT: "iout", PIN: "pin", TEMP: "temp"}

// PMBusState is what the board's power part is to show: whether it is there, whether its power is on, and each reading with
// whether it holds.
type PMBusState struct {
	Present, On bool
	Value       [Readings]float64
	Valid       [Readings]bool
}

// The PMBus command codes a part here answers.
const (
	cmdOperation   = 0x01
	cmdClearFaults = 0x03
	cmdCapability  = 0x19
	cmdVoutMode    = 0x20
	cmdVoutOVWarn  = 0x42
	cmdVoutUVWarn  = 0x43
	cmdVoutUVFault = 0x44
	cmdIoutOCFault = 0x46
	cmdIoutOCWarn  = 0x4a
	cmdOTFault     = 0x4f
	cmdOTWarn      = 0x51
	cmdUTWarn      = 0x52
	cmdVinOVFault  = 0x55
	cmdVinOVWarn   = 0x57
	cmdVinUVWarn   = 0x58
	cmdVinUVFault  = 0x59
	cmdPinWarn     = 0x6b
	cmdStatusByte  = 0x78
	cmdStatusWord  = 0x79
	cmdStatusVout  = 0x7a
	cmdStatusIout  = 0x7b
	cmdStatusInput = 0x7c
	cmdStatusTemp  = 0x7d
	cmdStatusCML   = 0x7e
	cmdReadVin     = 0x88
	cmdReadVout    = 0x8b
	cmdReadIout    = 0x8c
	cmdReadTemp    = 0x8d
	cmdReadPin     = 0x97
	cmdRevision    = 0x98
	cmdMFRID       = 0x99
	cmdMFRModel    = 0x9a

	// The vendor registers each chip's driver reads.
	cmdEFuseConfig  = 0xc4
	cmdConfig       = 0xd3
	cmdSenseConfig  = 0xd4
	cmdCurrentRange = 0xd5
	cmdConfigOne    = 0xf2
)

// The status registers, in the order of PMBus.status, and the bits of them.
const (
	statusVout = iota
	statusIout
	statusInput
	statusTemp
	statusCML
	statusRegs

	bitInvalidCommand = 0x80
	bitPECFailed      = 0x20

	// capability is what each chip's data sheet gives for CAPABILITY: packet error checking, a 1 MHz bus and an alert.
	capability = 0xd0

	// rangeHigh is the bit of an LTC4287's first configuration register that selects its 102.4 V input range.
	rangeHigh = 0x02

	revision13 = 0x33 // PMBus 1.3, for which a driver clears a status bit by writing it back
)

// direct is what a chip's data sheet has a register of a reading mean, the direct format: (value*m + b) * 10^r.
type direct struct {
	m, b, r int
}

// limit is one limit register: the reading it bounds, whether it bounds it from below, and the status bit a crossing sets.
type limit struct {
	cmd     byte
	reading Reading
	below   bool
	status  int
	bit     byte
}

// The limits a part here may have, and the bit of each.
var limits = [...]limit{
	{cmdVoutOVWarn, VOUT, false, statusVout, 0x40},
	{cmdVoutUVWarn, VOUT, true, statusVout, 0x20},
	{cmdVoutUVFault, VOUT, true, statusVout, 0x10},
	{cmdIoutOCFault, IOUT, false, statusIout, 0x80},
	{cmdIoutOCWarn, IOUT, false, statusIout, 0x20},
	{cmdOTFault, TEMP, false, statusTemp, 0x80},
	{cmdOTWarn, TEMP, false, statusTemp, 0x40},
	{cmdUTWarn, TEMP, true, statusTemp, 0x20},
	{cmdVinOVFault, VIN, false, statusInput, 0x80},
	{cmdVinOVWarn, VIN, false, statusInput, 0x40},
	{cmdVinUVWarn, VIN, true, statusInput, 0x20},
	{cmdVinUVFault, VIN, true, statusInput, 0x10},
	{cmdPinWarn, PIN, false, statusInput, 0x01},
}

// The kinds of register.
const (
	regRead     = iota // a fixed value, read only
	regKept            // what the firmware last wrote
	regSend            // a command with no data
	regReading         // one of the readings
	regStatusOf        // a status register, whose written ones are cleared
	regSummary         // STATUS_BYTE or STATUS_WORD
	regBlock           // a text, read as a block
)

// pmbusCommand is a command a part answers: how many bytes it holds, what it is, and for a reading or status register which.
type pmbusCommand struct {
	code  byte
	kind  int
	size  int // the data bytes a write of it takes, and what a read of it gives
	index int
	text  string
}

// chip is what is fixed of one power part: its commands, the reading coefficients and the values it starts with.
type pmbusChip struct {
	maker, model string
	voutMode     byte
	vendor       map[byte]uint16 // the vendor registers
	writable     map[byte]bool   // those of them the firmware writes
	scale        [Readings]direct
	// perShunt are the readings whose m is per micro-ohm of the board's shunt.
	perShunt [Readings]bool
	// lowRange is what m becomes, where it is not 0, while the firmware has cleared rangeBit of rangeReg.
	rangeReg byte
	rangeBit uint16
	lowRange [Readings]int
	// limits are the limit registers the chip has, and for each whether a reading at the limit is past it.
	limits map[byte]bool
	// otWarn and otFault are the registers the temperature limits start at; every other limit starts where none is met.
	otWarn, otFault uint16
	// reserved are the status bits, by register, that the chip's data sheet marks reserved.
	reserved [statusRegs]byte
}

// powerChips are the parts tyto plays, each by the chip's data sheet as its Linux driver reads it.
var powerChips = map[string]pmbusChip{
	"mp5990": {maker: "MPS", model: "MP5990", voutMode: 0x17, vendor: map[byte]uint16{cmdEFuseConfig: 0},
		scale: [Readings]direct{VIN: {32, 0, 0}, VOUT: {32, 0, 0}, IOUT: {16, 0, 0}, PIN: {1, 0, 0}, TEMP: {1, 0, 0}},
		// Its data sheet has a status bit set where the reading exceeds or falls below the limit.
		limits: map[byte]bool{cmdIoutOCFault: false, cmdIoutOCWarn: false, cmdOTFault: false, cmdOTWarn: false,
			cmdVinOVFault: false, cmdVinOVWarn: false, cmdVinUVWarn: false},
		otWarn: 110, otFault: 125},
	// Its configuration registers are all 0: the first of its shunts, 200 micro-ohms, and the first of its ranges.
	"xdp710": {maker: "Infineon", model: "XDP710", voutMode: 0x40,
		vendor: map[byte]uint16{cmdConfig: 0, cmdSenseConfig: 0, cmdCurrentRange: 0},
		scale: [Readings]direct{VIN: {4653, 0, -2}, VOUT: {4653, 0, -2}, IOUT: {4633, 0, -2}, PIN: {842, 0, -2},
			TEMP: {52, 14321, -1}},
		// Its data sheet says which readings need only reach a limit, and which must exceed it or go above or below.
		limits: map[byte]bool{cmdVoutOVWarn: false, cmdVoutUVWarn: true, cmdVoutUVFault: false, cmdIoutOCWarn: false,
			cmdOTFault: false, cmdOTWarn: false, cmdVinOVFault: true, cmdVinOVWarn: true, cmdVinUVWarn: true,
			cmdVinUVFault: true, cmdPinWarn: false},
		otWarn: 0x0fff, otFault: 0x0fff, reserved: [statusRegs]byte{statusVout: 0x40, statusInput: 0x01}},
	"ltc4287": {maker: "LTC", model: "LTC4287", voutMode: 0x40, vendor: map[byte]uint16{cmdConfigOne: rangeHigh},
		scale:    [Readings]direct{VIN: {32, 0, 1}, VOUT: {32, 0, 1}, IOUT: {1024, 0, -3}, PIN: {1, 0, -2}, TEMP: {1, 273, 0}},
		perShunt: [Readings]bool{IOUT: true, PIN: true},
		rangeReg: cmdConfigOne, rangeBit: rangeHigh, lowRange: [Readings]int{VIN: 128, VOUT: 128, PIN: 4},
		// Its data sheet says how it compares the input power alone. Its driver compares a temperature itself, counting a
		// reading at the limit, and takes the other status bits as they are.
		limits: map[byte]bool{cmdVoutOVWarn: false, cmdVoutUVWarn: false, cmdIoutOCWarn: false, cmdOTFault: true,
			cmdOTWarn: true, cmdUTWarn: true, cmdVinOVWarn: false, cmdVinUVWarn: false, cmdPinWarn: false},
		otWarn: math.MaxInt16, otFault: math.MaxInt16, writable: map[byte]bool{cmdConfigOne: true}},
}

// PMBus is a power part that answers PMBus commands: an efuse or a hot-swap controller. It does not answer until it is set
// to a state that says it is there. Its limits, OPERATION and configuration are the firmware's to write, and keep what was
// written until the process ends; a status bit stays until the firmware clears it, and is set again while its cause holds. It
// checks the packet error code of a write that has one, and gives one after what a read of a command gives.
type PMBus struct {
	mu      sync.Mutex
	chip    pmbusChip
	shunt   int
	address byte // the packet error code of a transfer covers it
	state   PMBusState
	vendor  map[byte]uint16
	limit   [len(limits)]uint16
	oper    byte
	status  [statusRegs]byte

	cmd     *pmbusCommand // the command of the transfer under way
	data    [3]byte
	n       int  // the data bytes written
	refused bool // the transfer was refused a byte, so it takes no more
	reading bool // the transfer has turned to reading
	out     []byte
}

// HasPMBus says whether the power part of that name is played, and whether its scale hangs on the board's shunt.
func HasPMBus(name string) (shunt, ok bool) {
	c, ok := powerChips[name]
	return c.perShunt != [Readings]bool{}, ok
}

// NewPMBus is the part of the chip of that name at the 7-bit address, false where there is none; shunt, in micro-ohms, is the
// board's, for a chip whose scale hangs on it.
func NewPMBus(name string, shunt int, address byte) (*PMBus, bool) {
	c, ok := powerChips[name]
	if !ok {
		return nil, false
	}
	p := &PMBus{chip: c, shunt: shunt, address: address, vendor: maps.Clone(c.vendor), oper: 0x80}
	for i, l := range limits {
		switch l.cmd {
		case cmdOTWarn:
			p.limit[i] = c.otWarn
		case cmdOTFault:
			p.limit[i] = c.otFault
		default:
			p.limit[i] = unset(l)
		}
	}
	return p, true
}

// unset is a limit that stands for none, which no reading crosses.
func unset(l limit) uint16 {
	if l.below {
		return 0
	}
	return math.MaxInt16
}

// encode is the register of a value in the direct format, rounded half away from zero and held to the field's range.
func encode(v float64, c direct) uint16 {
	y := v*float64(c.m) + float64(c.b)
	if c.r >= 0 {
		y *= math.Pow10(c.r)
	} else {
		y /= math.Pow10(-c.r)
	}
	y = max(math.MinInt16, min(math.MaxInt16, math.Round(y)))
	return uint16(int16(y)) //nolint:gosec // within the field
}

// Set is what the part is to show; it takes its limits to the new readings.
func (p *PMBus) Set(s PMBusState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = s
	p.compare()
}

// register is the reading as a register holds it, false where it does not hold.
func (p *PMBus) register(r Reading) (uint16, bool) {
	v := p.state.Value[r]
	if !p.state.Valid[r] || math.IsNaN(v) {
		return 0, false
	}
	d := p.chip.scale[r]
	if p.vendor[p.chip.rangeReg]&p.chip.rangeBit == 0 && p.chip.lowRange[r] != 0 {
		d.m = p.chip.lowRange[r]
	}
	if p.chip.perShunt[r] {
		d.m *= p.shunt
	}
	return encode(v, d), true
}

// compare sets the status bit of every limit of the chip's that a reading stands past: above it, or below it, or at it where
// the chip counts that and the limit is not one that stands for none.
func (p *PMBus) compare() {
	for i, l := range limits {
		inclusive, has := p.chip.limits[l.cmd]
		v, ok := p.register(l.reading)
		if !has || !ok {
			continue
		}
		past := int16(v) > int16(p.limit[i]) //nolint:gosec // signed registers
		if l.below {
			past = int16(v) < int16(p.limit[i]) //nolint:gosec // signed registers
		}
		if past || inclusive && v == p.limit[i] && p.limit[i] != unset(l) {
			p.status[l.status] |= l.bit &^ p.chip.reserved[l.status]
		}
	}
}

// summed are the bits of STATUS_WORD that sum a status register, or the bits of it in mask.
var summed = []struct {
	reg  int
	mask byte
	bit  int
}{{statusVout, 0xff, 15}, {statusIout, 0xff, 14}, {statusInput, 0xff, 13}, {statusTemp, 0xff, 2}, {statusCML, 0xff, 1},
	{statusIout, 0x80, 4}, {statusInput, 0x10, 3}}

// word is STATUS_WORD: what the status registers hold, summed, and what the power says.
func (p *PMBus) word() uint16 {
	var w uint16
	for _, s := range summed {
		if p.status[s.reg]&s.mask != 0 {
			w |= 1 << s.bit
		}
	}
	if !p.state.On {
		w |= 1<<11 | 1<<6 // POWER_GOOD#, OFF
	}
	return w
}

var readings = map[byte]Reading{cmdReadVin: VIN, cmdReadVout: VOUT, cmdReadIout: IOUT, cmdReadPin: PIN, cmdReadTemp: TEMP}

// command is what the part knows of the command code, nil where it has none such.
func (p *PMBus) command(code byte) *pmbusCommand {
	c := &pmbusCommand{code: code, size: 1}
	switch code {
	case cmdOperation:
		c.kind = regKept
	case cmdClearFaults:
		c.kind, c.size = regSend, 0
	case cmdCapability, cmdVoutMode, cmdRevision:
		c.kind = regRead
	case cmdStatusByte:
		c.kind = regSummary
	case cmdStatusWord:
		c.kind, c.size = regSummary, 2
	case cmdStatusVout, cmdStatusIout, cmdStatusInput, cmdStatusTemp, cmdStatusCML:
		c.kind, c.index = regStatusOf, int(code-cmdStatusVout)
	case cmdReadVin, cmdReadVout, cmdReadIout, cmdReadPin, cmdReadTemp:
		c.kind, c.index, c.size = regReading, int(readings[code]), 2
	case cmdMFRID:
		c.kind, c.size, c.text = regBlock, 0, p.chip.maker
	case cmdMFRModel:
		c.kind, c.size, c.text = regBlock, 0, p.chip.model
	default:
		for i, l := range limits {
			if _, has := p.chip.limits[code]; has && l.cmd == code {
				c.kind, c.index, c.size = regKept, i, 2
				return c
			}
		}
		if _, ok := p.chip.vendor[code]; !ok {
			return nil
		}
		c.kind, c.size = regRead, 2
		if p.chip.writable[code] {
			c.kind = regKept
		}
	}
	return c
}

// Start follows Device. A start to write begins a transfer anew, as a connection cut off left no stop.
func (p *PMBus) Start(read bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.state.Present {
		return false
	}
	p.reading = read
	if !read {
		p.cmd, p.n, p.refused = nil, 0, false
		return true
	}
	p.out = p.answer()
	return true
}

// Write follows Device: the first byte of a transfer is the command, refused where the part has none such or its reading does
// not hold, and the rest its data and a packet error code, refused past them.
func (p *PMBus) Write(b byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.refused || p.reading:
		return false
	case p.cmd == nil:
		c := p.command(b)
		if c == nil {
			p.status[statusCML] |= bitInvalidCommand
			p.refused = true
			return false
		}
		if c.kind == regReading {
			if _, ok := p.register(Reading(c.index)); !ok {
				p.refused = true
				return false
			}
		}
		p.cmd = c
		return true
	case p.n > p.writes() || p.n == p.writes() && !p.coded():
		p.refused = true
		return false
	}
	p.data[p.n] = b
	p.n++
	return true
}

// writes is the data bytes the command of the transfer takes: none where it is read only.
func (p *PMBus) writes() int {
	switch p.cmd.kind {
	case regKept, regStatusOf, regSummary:
		return p.cmd.size
	}
	return 0
}

// coded is whether a write of the command of the transfer may end in a packet error code.
func (p *PMBus) coded() bool { return p.cmd.kind == regSend || p.writes() > 0 }

// answer is what a read of the transfer's command gives, taken at its start.
func (p *PMBus) answer() []byte {
	c := p.cmd
	if c == nil || p.refused {
		return nil
	}
	out := p.value(c)
	if len(out) == 0 {
		return nil
	}
	message := append([]byte{p.address << 1, c.code}, p.data[:p.n]...)
	message = append(append(message, p.address<<1|1), out...)
	return append(out, PEC(0, message))
}

// value is what the command c holds, as a read of it gives it.
func (p *PMBus) value(c *pmbusCommand) []byte {
	var v uint16
	switch c.kind {
	case regSend:
		return nil
	case regBlock:
		return append([]byte{byte(len(c.text))}, c.text...) //nolint:gosec // at most 32
	case regStatusOf:
		v = uint16(p.status[c.index])
	case regSummary:
		v = p.word()
	case regReading:
		v, _ = p.register(Reading(c.index))
	case regKept:
		switch {
		case c.code == cmdOperation:
			v = uint16(p.oper)
		case c.size == 2 && p.isLimit(c.code):
			v = p.limit[c.index]
		default:
			v = p.vendor[c.code]
		}
	default:
		switch c.code {
		case cmdVoutMode:
			v = uint16(p.chip.voutMode)
		case cmdRevision:
			v = revision13
		case cmdCapability:
			v = capability
		default:
			v = p.vendor[c.code]
		}
	}
	return []byte{byte(v & 0xff), byte(v >> 8)}[:c.size]
}

func (p *PMBus) isLimit(code byte) bool {
	_, vendor := p.chip.vendor[code]
	return code != cmdOperation && !vendor
}

// Read follows Device: the bytes of the command, and 0xff past them.
func (p *PMBus) Read() byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return next(&p.out)
}

// next takes the first byte of what a read has left to give, and is idle past it.
func next(out *[]byte) byte {
	if len(*out) == 0 {
		return idle
	}
	b := (*out)[0]
	*out = (*out)[1:]
	return b
}

// Stop takes what a write transfer left, where it left a whole command: a word cut short, a refused byte, a turn to read or a
// wrong packet error code takes nothing. A byte of STATUS_WORD with its code reads as the whole word, whose high byte clears
// nothing.
func (p *PMBus) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.cmd
	if c != nil && !p.reading && !p.refused {
		p.take(c)
	}
	p.cmd, p.n, p.refused, p.out = nil, 0, false, nil
}

func (p *PMBus) take(c *pmbusCommand) {
	n := p.n
	if p.coded() && n == p.writes()+1 {
		n--
		if p.data[n] != PEC(PEC(0, []byte{p.address << 1, c.code}), p.data[:n]) {
			p.status[statusCML] |= bitPECFailed
			return
		}
	}
	v := uint16(p.data[0]) | uint16(p.data[1])<<8
	switch {
	case c.kind == regSend:
		p.status = [statusRegs]byte{}
	case n == 0 || n < c.size && c.kind != regSummary:
		return
	case c.kind == regStatusOf:
		p.status[c.index] &^= p.data[0]
	case c.kind == regSummary:
		p.clearSummed(p.data[0])
	case c.code == cmdOperation:
		p.oper = p.data[0]
	case p.isLimit(c.code):
		p.limit[c.index] = v
	default:
		p.vendor[c.code] = v
	}
	p.compare()
}

// clearSummed clears what each set bit of the low byte of a written status summary sums. No driver writes the high byte.
func (p *PMBus) clearSummed(w byte) {
	for _, s := range summed {
		if uint16(w)&(1<<s.bit) != 0 {
			p.status[s.reg] &^= s.mask
		}
	}
}

// PEC is the SMBus packet error code over the bytes of a transfer, its addresses among them, going on from c, which is 0
// at a transfer's start: CRC-8 with the polynomial x^8+x^2+x+1, most significant bit first.
func PEC(c byte, b []byte) byte {
	for _, x := range b {
		c ^= x
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}
