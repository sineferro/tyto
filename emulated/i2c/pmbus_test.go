// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// partAddress is where a part under test stands.
const partAddress = 0x23

// The chips and the shunt each is made with, in micro-ohms.
var pmbusChips = []struct {
	name  string
	shunt int
}{{"mp5990", 0}, {"xdp710", 0}, {"ltc4287", 100}}

// The limit registers of each chip's data sheet, and whether a reading at the limit is past it: as the sheet says, and where it
// says nothing, past it for a temperature, which the driver compares itself, and not for another, whose status bit the driver
// takes as it is.
var pmbusLimits = map[string]map[byte]bool{
	"mp5990": {0x46: false, 0x4a: false, 0x4f: false, 0x51: false, 0x55: false, 0x57: false, 0x58: false},
	"xdp710": {0x42: false, 0x43: true, 0x44: false, 0x4a: false, 0x4f: false, 0x51: false, 0x55: true, 0x57: true, 0x58: true,
		0x59: true, 0x6b: false},
	"ltc4287": {0x42: false, 0x43: false, 0x4a: false, 0x4f: true, 0x51: true, 0x52: true, 0x57: false, 0x58: false, 0x6b: false},
}

// silent are the limit registers of a chip whose status bit its data sheet marks reserved: written and read back, never met.
var silent = map[string]map[byte]bool{"xdp710": {0x42: true, 0x6b: true}}

// The transfers of the transfer tests, which also seed the fuzzing of them. One byte past a write's size is a packet error
// code.
var (
	oversized  = [][]byte{{0x57, 1, 2, 3, 4}, {0x01, 0, 0, 0}, {0x78, 0, 0, 0}, {sTemp, 0xff, 0xff, 0xff}, {0x88, 1}, {0x99, 1}}
	readLength = map[byte]int{0x01: 2, 0x57: 3, 0x99: 5, 0x03: 0}
	// The driver core writes one byte to STATUS_WORD too, so that its code lands where the high byte would.
	summaries = map[string][]byte{"STATUS_BYTE": {0x78, 0x04, 0xed}, "a byte of STATUS_WORD": {0x79, 0x04, 0xf8},
		"STATUS_WORD": {0x79, 0x04, 0x00, packetCode(partAddress<<1, 0x79, 0x04, 0x00)}}
	wrongSummaries = [][]byte{{0x78, 0x04, 0xec}, {0x79, 0x04, 0x00, 0x00}}
)

// probed are the limit registers the driver core asks a part for.
var probed = []byte{0x40, 0x42, 0x43, 0x44, 0x46, 0x4a, 0x4b, 0x4f, 0x51, 0x52, 0x53, 0x55, 0x57, 0x58, 0x59, 0x6b}

func pmbusPart(t testing.TB, chip string, shunt int) *PMBus {
	t.Helper()
	p, ok := NewPMBus(chip, shunt, partAddress)
	if !ok {
		t.Fatalf("no part of %s", chip)
	}
	p.Set(PMBusState{Present: true, On: true})
	return p
}

func pmbusOf(t testing.TB, chip string) *PMBus {
	t.Helper()
	for _, c := range pmbusChips {
		if c.name == chip {
			return pmbusPart(t, chip, c.shunt)
		}
	}
	t.Fatalf("no chip %s", chip)
	return nil
}

// ask is an SMBus read of the register cmd: its command byte, a repeated start and n bytes. ok is false where the part refused
// the start or the command.
func ask(p *PMBus, cmd byte, n int) (out []byte, ok bool) {
	ok = p.Start(false) && p.Write(cmd) && p.Start(true)
	if ok {
		for range n {
			out = append(out, p.Read())
		}
	}
	p.Stop()
	return out, ok
}

// send is a write of data to the register cmd, and whether the part took every byte.
func send(p *PMBus, cmd byte, data ...byte) bool {
	ok := p.Start(false) && p.Write(cmd)
	for _, b := range data {
		ok = ok && p.Write(b)
	}
	p.Stop()
	return ok
}

func byteOf(t testing.TB, p *PMBus, cmd byte) byte {
	t.Helper()
	out, ok := ask(p, cmd, 1)
	if !ok {
		t.Fatalf("register %#02x was refused", cmd)
	}
	return out[0]
}

func wordOf(t testing.TB, p *PMBus, cmd byte) uint16 {
	t.Helper()
	out, ok := ask(p, cmd, 2)
	if !ok {
		t.Fatalf("register %#02x was refused", cmd)
	}
	return uint16(out[0]) | uint16(out[1])<<8
}

func sendWord(t testing.TB, p *PMBus, cmd byte, v uint16) {
	t.Helper()
	if !send(p, cmd, byte(v&0xff), byte(v>>8)) {
		t.Fatalf("a write of register %#02x was refused", cmd)
	}
}

func blockOf(t testing.TB, p *PMBus, cmd byte) string {
	t.Helper()
	out, ok := ask(p, cmd, 33)
	if !ok || out[0] > 32 {
		t.Fatalf("block %#02x = %x, %v", cmd, out, ok)
	}
	return string(out[1 : 1+int(out[0])])
}

// coefficient is what the chip's Linux driver takes a register of a class to mean: (value * m + b) * 10^r.
type coefficient struct {
	m, b, r int64
}

// driverScale works out the coefficients as each chip's driver does, from the configuration registers the part answers and,
// where the driver takes it from the device tree, the shunt.
func driverScale(t testing.TB, p *PMBus, chip string, shunt int) [Readings]coefficient {
	t.Helper()
	switch chip {
	case "mp5990":
		if wordOf(t, p, 0xc4)&(1<<9) != 0 {
			t.Fatal("the part is in linear mode, which the driver reads VOUT to learn")
		}
		return [Readings]coefficient{VIN: {32, 0, 0}, VOUT: {32, 0, 0}, IOUT: {16, 0, 0}, PIN: {1, 0, 0}, TEMP: {1, 0, 0}}
	case "xdp710":
		cs := int64(wordOf(t, p, 0xd5)>>6) & 3
		vtlm := int64(wordOf(t, p, 0xd4)) & 3
		if rs := wordOf(t, p, 0xd3) & 0x3f; rs != 0 {
			t.Fatalf("the shunt index is %d; this test knows only the first, 200 micro-ohms", rs)
		}
		closest := func(m int64) int64 { return (m*200>>cs + 500) / 1000 }
		return [Readings]coefficient{VIN: {4653 << vtlm, 0, -2}, VOUT: {4653 << vtlm, 0, -2}, IOUT: {closest(23165), 0, -2},
			PIN: {closest(4211), 0, -2}, TEMP: {52, 14321, -1}}
	case "ltc4287":
		s := int64(shunt)
		v, w := int64(32), s
		if wordOf(t, p, 0xf2)&2 == 0 {
			v, w = 128, 4*s
		}
		return [Readings]coefficient{VIN: {v, 0, 1}, VOUT: {v, 0, 1}, IOUT: {1024 * s, 0, -3}, PIN: {w, 0, -2},
			TEMP: {1, 273, 0}}
	}
	t.Fatalf("no chip %s", chip)
	return [Readings]coefficient{}
}

// driverValue is the value the driver gives for the register, in thousandths, or millionths for power: its integer arithmetic.
func driverValue(raw uint16, c coefficient, power bool) int64 {
	val := int64(int16(raw)) //nolint:gosec // the driver reads the register as signed
	r, b := -c.r+3, c.b*1000
	if power {
		r, b = r+3, b*1000
	}
	for ; r > 0; r-- {
		val *= 10
	}
	for ; r < 0; r++ {
		val = (val + 5) / 10
	}
	return (val - b) / c.m
}

// lsb is the smallest change of value a register of this scale can show, in the driver's unit.
func lsb(c coefficient, power bool) int64 {
	return max(1, driverValue(1, coefficient{c.m, 0, c.r}, power))
}

var readRegs = [Readings]byte{VIN: 0x88, VOUT: 0x8b, IOUT: 0x8c, PIN: 0x97, TEMP: 0x8d}

func showing(values map[Reading]float64) PMBusState {
	s := PMBusState{Present: true, On: true}
	for r, v := range values {
		s.Value[r], s.Valid[r] = v, true
	}
	return s
}

func TestPMBusProbe(t *testing.T) {
	t.Run("T-EMUC-117", func(t *testing.T) {
		identity := map[string]struct {
			voutMode    byte
			maker, name string
		}{"mp5990": {0x17, "MPS", "MP5990"}, "xdp710": {0x40, "Infineon", "XDP710"}, "ltc4287": {0x40, "LTC", "LTC4287"}}
		for _, c := range pmbusChips {
			t.Run(c.name, func(t *testing.T) {
				p := pmbusPart(t, c.name, c.shunt)
				want := identity[c.name]
				scale := driverScale(t, p, c.name, c.shunt)
				if scale[VIN].m == 0 {
					t.Fatal("no scale")
				}
				if m, n := blockOf(t, p, 0x99), blockOf(t, p, 0x9a); m != want.maker || !strings.HasPrefix(n, want.name) {
					t.Errorf("MFR_ID %q, MFR_MODEL %q", m, n)
				}
				if got := byteOf(t, p, 0x19); got != 0xd0 {
					t.Errorf("CAPABILITY %#02x", got)
				}
				if got := wordOf(t, p, 0x79); got == 0xffff {
					t.Error("no STATUS_WORD")
				}
				if _, ok := ask(p, 0x10, 1); ok {
					t.Error("WRITE_PROTECT was answered")
				}
				if got := byteOf(t, p, 0x98); got < 0x22 {
					t.Errorf("REVISION %#02x", got)
				}
				if !send(p, 0x03) || byteOf(t, p, 0x7e) != 0 || wordOf(t, p, 0x79) != 0 {
					t.Error("CLEAR_FAULTS left a fault")
				}
				if got := byteOf(t, p, 0x20); got != want.voutMode {
					t.Errorf("VOUT_MODE %#02x, want %#02x", got, want.voutMode)
				}
				absent := []byte{0x10, 0xa0, 0xa1, 0xa6, 0xad, 0x00}
				for _, r := range probed {
					if _, has := pmbusLimits[c.name][r]; !has {
						absent = append(absent, r)
						continue
					}
					wordOf(t, p, r)
					if byteOf(t, p, 0x7e)&0x80 != 0 || wordOf(t, p, 0x79)&2 != 0 {
						t.Errorf("limit %#02x set an invalid command", r)
					}
					send(p, 0x03)
				}
				for _, r := range absent {
					if _, ok := ask(p, r, 2); ok {
						t.Errorf("command %#02x was answered", r)
					}
					if byteOf(t, p, 0x7e) != 0x80 || byteOf(t, p, 0x78)&2 == 0 || wordOf(t, p, 0x79)&2 == 0 {
						t.Errorf("command %#02x set no invalid command", r)
					}
					if !send(p, 0x03) || byteOf(t, p, 0x7e) != 0 || wordOf(t, p, 0x79) != 0 {
						t.Errorf("CLEAR_FAULTS left the invalid command of %#02x", r)
					}
				}
				if send(p, 0x40, 1, 2) {
					t.Error("a write of a command it has not was taken")
				}
			})
		}
		t.Run("the configuration each driver reads", func(t *testing.T) {
			if got := wordOf(t, pmbusOf(t, "ltc4287"), 0xf2); got&2 == 0 {
				t.Errorf("MFR_CONFIG1 %#04x starts in the low voltage range", got)
			}
			p := pmbusOf(t, "xdp710")
			for _, r := range []byte{0xd3, 0xd4, 0xd5} {
				wordOf(t, p, r)
			}
			for _, c := range []string{"mp5990", "xdp710"} {
				if _, ok := ask(pmbusOf(t, c), 0xf2, 2); ok {
					t.Errorf("%s answered the other chip's register", c)
				}
			}
		})
		t.Run("a chip it does not know is no part", func(t *testing.T) {
			if _, ok := NewPMBus("lm25066", 0, partAddress); ok {
				t.Error("a part of a chip off the list")
			}
		})
	})
}

func TestPMBusReadings(t *testing.T) {
	t.Run("T-EMUC-118", func(t *testing.T) {
		values := [Readings][]float64{VIN: {0, 12, 48.5, 54}, VOUT: {0, 0.8, 12.25, 48}, IOUT: {0, 1.5, 33.3, 120},
			PIN: {0, 7, 450, 3000}, TEMP: {-40, 0, 25, 101.4}}
		for _, c := range pmbusChips {
			t.Run(c.name, func(t *testing.T) {
				p := pmbusPart(t, c.name, c.shunt)
				scale := driverScale(t, p, c.name, c.shunt)
				for r := range Readings {
					power, unit := r == PIN, int64(1000)
					if power {
						unit = 1000000
					}
					for _, v := range values[r] {
						p.Set(showing(map[Reading]float64{r: v}))
						got := driverValue(wordOf(t, p, readRegs[r]), scale[r], power)
						want := int64(math.Round(v * float64(unit)))
						if d := got - want; d < -lsb(scale[r], power) || d > lsb(scale[r], power) {
							t.Errorf("reading %d of %g: the driver reads %d, want %d", r, v, got, want)
						}
					}
					for v, want := range map[float64]uint16{1e12: 0x7fff, math.Inf(1): 0x7fff, -1e12: 0x8000,
						math.Inf(-1): 0x8000} {
						p.Set(showing(map[Reading]float64{r: v}))
						if got := wordOf(t, p, readRegs[r]); got != want {
							t.Errorf("reading %d of %g is %#04x, want %#04x", r, v, got, want)
						}
					}
					for name, s := range map[string]PMBusState{
						"not valid": {Present: true, On: true, Value: [Readings]float64{1, 1, 1, 1, 1}},
						"a NaN":     showing(map[Reading]float64{r: math.NaN()}),
					} {
						p.Set(s)
						if _, ok := ask(p, readRegs[r], 2); ok {
							t.Errorf("reading %d %s was answered", r, name)
						}
						if byteOf(t, p, 0x7e) != 0 {
							t.Errorf("reading %d %s set a communication fault", r, name)
						}
					}
				}
			})
		}
		t.Run("a half rounds away from zero", func(t *testing.T) {
			for _, c := range []struct {
				chip string
				r    Reading
				v    float64
				want uint16
			}{
				{"mp5990", IOUT, 1.03125, 17}, {"mp5990", IOUT, -1.03125, 0xffef}, // 16.5 counts
				{"xdp710", TEMP, 2, 1443},      // 1442.5 counts
				{"ltc4287", VIN, 0.0078125, 3}, // 2.5 counts
			} {
				p := pmbusOf(t, c.chip)
				p.Set(showing(map[Reading]float64{c.r: c.v}))
				if got := wordOf(t, p, readRegs[c.r]); got != c.want {
					t.Errorf("%s: %g is %#04x, want %#04x", c.chip, c.v, got, c.want)
				}
			}
		})
		t.Run("the voltage range the firmware selects changes the scale", func(t *testing.T) {
			p := pmbusOf(t, "ltc4287")
			sendWord(t, p, 0xf2, 0)
			scale := driverScale(t, p, "ltc4287", 100)
			p.Set(showing(map[Reading]float64{VIN: 12, VOUT: 11, PIN: 500}))
			for r, want := range map[Reading]int64{VIN: 12000, VOUT: 11000, PIN: 500000000} {
				got := driverValue(wordOf(t, p, readRegs[r]), scale[r], r == PIN)
				if d := got - want; d < -lsb(scale[r], r == PIN) || d > lsb(scale[r], r == PIN) {
					t.Errorf("reading %d is %d, want %d", r, got, want)
				}
			}
		})
	})
}

// The status bits, by register.
const (
	sVout, sIout, sInput, sTemp, sCML = 0x7a, 0x7b, 0x7c, 0x7d, 0x7e
)

func statusOf(t testing.TB, p *PMBus) (s [4]byte, word uint16) {
	t.Helper()
	for i, r := range []byte{sVout, sIout, sInput, sTemp} {
		s[i] = byteOf(t, p, r)
	}
	return s, wordOf(t, p, 0x79)
}

func TestPMBusStatus(t *testing.T) {
	// limit is the raw word of the part for a value of a reading, so that the limit stands at it.
	limit := func(t *testing.T, p *PMBus, r Reading, v float64) uint16 {
		t.Helper()
		p.Set(showing(map[Reading]float64{r: v}))
		return wordOf(t, p, readRegs[r])
	}
	t.Run("T-EMUC-119", func(t *testing.T) {
		for _, c := range pmbusChips {
			t.Run(c.name+" temperature bits", func(t *testing.T) {
				p := pmbusPart(t, c.name, c.shunt)
				for cmd, v := range map[byte]float64{0x51: 125, 0x4f: 150} {
					raw := limit(t, p, TEMP, v)
					sendWord(t, p, cmd, raw)
				}
				p.Set(showing(map[Reading]float64{TEMP: 25}))
				send(p, 0x03)
				at := func(v float64) (byte, uint16) {
					p.Set(showing(map[Reading]float64{TEMP: v}))
					s, w := statusOf(t, p)
					return s[3], w
				}
				for _, step := range []struct {
					celsius float64
					status  byte
					word    uint16
				}{{100, 0, 0}, {130, 0x40, 4}, {160, 0xc0, 4}, {25, 0xc0, 4}} {
					if s, w := at(step.celsius); s != step.status || w != step.word {
						t.Errorf("at %g C: STATUS_TEMPERATURE %#02x, STATUS_WORD %#04x", step.celsius, s, w)
					}
				}
				if !send(p, 0x03) || byteOf(t, p, sTemp) != 0 || wordOf(t, p, 0x79) != 0 {
					t.Error("CLEAR_FAULTS after it ended left the bits")
				}
				at(160)
				if !send(p, 0x03) || byteOf(t, p, sTemp) != 0xc0 {
					t.Error("CLEAR_FAULTS while it holds did not set the bits again")
				}
				at(25)
				if !send(p, sTemp, 0x80) || byteOf(t, p, sTemp) != 0x40 {
					t.Error("a write of 1 did not clear that bit alone")
				}
			})
		}
		t.Run("default temperature limits", func(t *testing.T) {
			// A reading past the highest the chip can show trips nothing on a chip whose limits start where its sheet has them.
			for _, c := range []struct {
				chip        string
				warn, fault uint16
				calm, past  float64
			}{{"mp5990", 110, 125, 110, 111}, {"xdp710", 0x0fff, 0x0fff, 500, 0}, {"ltc4287", 0x7fff, 0x7fff, 1e4, 0}} {
				p := pmbusOf(t, c.chip)
				if w, f := wordOf(t, p, 0x51), wordOf(t, p, 0x4f); w != c.warn || f != c.fault {
					t.Errorf("%s: the warning starts at %#04x and the fault at %#04x", c.chip, w, f)
				}
				p.Set(showing(map[Reading]float64{TEMP: c.calm}))
				if got := byteOf(t, p, sTemp); got != 0 {
					t.Errorf("%s: at %g C STATUS_TEMPERATURE is %#02x", c.chip, c.calm, got)
				}
				if c.past == 0 {
					continue
				}
				for _, step := range []struct {
					celsius float64
					status  byte
				}{{c.past, 0x40}, {125, 0x40}, {126, 0xc0}} {
					p.Set(showing(map[Reading]float64{TEMP: step.celsius}))
					if got := byteOf(t, p, sTemp); got != step.status {
						t.Errorf("%s: at %g C STATUS_TEMPERATURE is %#02x", c.chip, step.celsius, got)
					}
				}
			}
			if got := wordOf(t, pmbusOf(t, "ltc4287"), 0x52); got != 0 {
				t.Errorf("the under-temperature warning starts at %#04x", got)
			}
		})
		// Each limit register, the reading that crosses it and the bits it sets.
		rows := []struct {
			name     string
			cmd      byte
			r        Reading
			at, past float64
			status   int
			bit      byte
			word     uint16
		}{
			{"VIN over-voltage warning", 0x57, VIN, 13, 14, 2, 0x40, 1 << 13},
			{"VIN over-voltage fault", 0x55, VIN, 13, 14, 2, 0x80, 1 << 13},
			{"VIN under-voltage warning", 0x58, VIN, 11, 10, 2, 0x20, 1 << 13},
			{"VIN under-voltage fault", 0x59, VIN, 11, 10, 2, 0x10, 1<<13 | 1<<3},
			{"VOUT over-voltage warning", 0x42, VOUT, 13, 14, 0, 0x40, 1 << 15},
			{"VOUT under-voltage warning", 0x43, VOUT, 11, 10, 0, 0x20, 1 << 15},
			{"VOUT under-voltage fault", 0x44, VOUT, 11, 10, 0, 0x10, 1 << 15},
			{"IOUT over-current warning", 0x4a, IOUT, 30, 31, 1, 0x20, 1 << 14},
			{"IOUT over-current fault", 0x46, IOUT, 30, 31, 1, 0x80, 1<<14 | 1<<4},
			{"PIN over-power warning", 0x6b, PIN, 300, 310, 2, 0x01, 1 << 13},
			{"temperature warning", 0x51, TEMP, 60, 70, 3, 0x40, 1 << 2},
			{"temperature fault", 0x4f, TEMP, 60, 70, 3, 0x80, 1 << 2},
			{"under-temperature warning", 0x52, TEMP, 60, 50, 3, 0x20, 1 << 2},
		}
		for _, c := range pmbusChips {
			for _, row := range rows {
				inclusive, has := pmbusLimits[c.name][row.cmd]
				if !has {
					continue
				}
				t.Run(c.name+" "+row.name, func(t *testing.T) {
					p := pmbusPart(t, c.name, c.shunt)
					raw := limit(t, p, row.r, row.at)
					sendWord(t, p, row.cmd, raw)
					if got := wordOf(t, p, row.cmd); got != raw {
						t.Fatalf("the limit reads %#04x, was written %#04x", got, raw)
					}
					var want [4]byte
					word := row.word
					want[row.status] = row.bit
					if silent[c.name][row.cmd] {
						want, word, inclusive = [4]byte{}, 0, false
					}
					atStatus, atWord := [4]byte{}, uint16(0)
					if inclusive {
						atStatus, atWord = want, word
					}
					if s, w := statusOf(t, p); s != atStatus || w != atWord {
						t.Errorf("a reading at its limit set %x, %#04x, want %x, %#04x", s, w, atStatus, atWord)
					}
					p.Set(showing(map[Reading]float64{row.r: row.past}))
					s, w := statusOf(t, p)
					if s != want || w != word {
						t.Errorf("past the limit: status %x, STATUS_WORD %#04x, want %x, %#04x", s, w, want, word)
					}
					if got := byteOf(t, p, 0x78); got != byte(word&0xff) {
						t.Errorf("STATUS_BYTE %#02x", got)
					}
				})
			}
		}
		t.Run("a limit nothing has set is met by no reading at the end of the field", func(t *testing.T) {
			for _, c := range pmbusChips {
				p := pmbusPart(t, c.name, c.shunt)
				p.Set(showing(map[Reading]float64{VIN: 1e12, VOUT: 1e12, IOUT: 1e12, PIN: 1e12}))
				p.Set(showing(map[Reading]float64{VIN: 0, VOUT: 0, IOUT: 0, PIN: 0}))
				if s, w := statusOf(t, p); s != [4]byte{} || w != 0 {
					t.Errorf("%s: status %x, STATUS_WORD %#04x", c.name, s, w)
				}
			}
		})
		t.Run("a limit written under a reading that stands past it is met at once", func(t *testing.T) {
			p := pmbusOf(t, "mp5990")
			raw := limit(t, p, VIN, 10)
			p.Set(showing(map[Reading]float64{VIN: 12}))
			sendWord(t, p, 0x57, raw)
			if got := byteOf(t, p, sInput); got != 0x40 {
				t.Errorf("STATUS_INPUT %#02x", got)
			}
		})
		t.Run("a reading that is not valid crosses nothing", func(t *testing.T) {
			p := pmbusOf(t, "mp5990")
			raw := limit(t, p, VIN, 11)
			sendWord(t, p, 0x58, raw)
			send(p, 0x03)
			p.Set(PMBusState{Present: true, On: true})
			send(p, 0x03)
			if got := byteOf(t, p, sInput); got != 0 {
				t.Errorf("STATUS_INPUT %#02x", got)
			}
		})
		t.Run("a summary bit written to STATUS_WORD or STATUS_BYTE clears what it sums", func(t *testing.T) {
			for _, c := range []struct {
				cmd  byte
				data []byte
			}{{0x79, []byte{0x04}}, {0x79, []byte{0x04, 0}}, {0x78, []byte{0x04}}} {
				p := pmbusOf(t, "mp5990")
				p.Set(showing(map[Reading]float64{TEMP: 160}))
				p.Set(showing(map[Reading]float64{TEMP: 25}))
				if !send(p, c.cmd, c.data...) || byteOf(t, p, sTemp) != 0 {
					t.Errorf("a write of %x to %#02x left the temperature bits", c.data, c.cmd)
				}
			}
			p := pmbusOf(t, "mp5990")
			p.Set(showing(map[Reading]float64{TEMP: 160}))
			p.Set(showing(map[Reading]float64{TEMP: 25}))
			if !send(p, 0x79, 0) || byteOf(t, p, sTemp) != 0xc0 {
				t.Error("a write of no bit cleared something")
			}
		})
		t.Run("the high byte of a written STATUS_WORD clears nothing", func(t *testing.T) {
			p := pmbusOf(t, "ltc4287")
			p.Set(showing(map[Reading]float64{VIN: 12, VOUT: 12, IOUT: 30}))
			for cmd, raw := range map[byte]uint16{0x57: 1, 0x42: 1, 0x4a: 1} {
				sendWord(t, p, cmd, raw)
			}
			p.Set(showing(map[Reading]float64{VIN: 0, VOUT: 0, IOUT: 0}))
			before, _ := statusOf(t, p)
			if before != [4]byte{0x40, 0x20, 0x40, 0} {
				t.Fatalf("status %x was not latched", before)
			}
			if !send(p, 0x79, 0, 0xe0) {
				t.Fatal("the write was refused")
			}
			if after, _ := statusOf(t, p); after != before {
				t.Errorf("status %x, was %x", after, before)
			}
		})
		t.Run("a part whose power is off says so, and not after it is on", func(t *testing.T) {
			p := pmbusOf(t, "mp5990")
			p.Set(PMBusState{Present: true})
			if got := wordOf(t, p, 0x79); got != 1<<11|1<<6 {
				t.Errorf("STATUS_WORD %#04x, want OFF and POWER_GOOD#", got)
			}
			if got := byteOf(t, p, 0x78); got != 1<<6 {
				t.Errorf("STATUS_BYTE %#02x", got)
			}
			send(p, 0x03)
			if got := wordOf(t, p, 0x79); got != 1<<11|1<<6 {
				t.Errorf("CLEAR_FAULTS changed what the power region says: %#04x", got)
			}
			p.Set(PMBusState{Present: true, On: true})
			if got := wordOf(t, p, 0x79); got != 0 {
				t.Errorf("STATUS_WORD %#04x once on", got)
			}
		})
		t.Run("OPERATION is kept and does nothing", func(t *testing.T) {
			p := pmbusOf(t, "ltc4287")
			if byteOf(t, p, 0x01) != 0x80 || !send(p, 0x01, 0) || byteOf(t, p, 0x01) != 0 || wordOf(t, p, 0x79) != 0 {
				t.Error("OPERATION did not keep what was written and nothing else")
			}
		})
	})
}

func TestPMBusTransfers(t *testing.T) {
	t.Run("T-EMUC-120", func(t *testing.T) {
		p := pmbusOf(t, "ltc4287")
		p.Set(showing(map[Reading]float64{VIN: 12, TEMP: 25}))
		sendWord(t, p, 0x51, 273+125)
		sendWord(t, p, 0x4f, 273+150)
		p.Set(showing(map[Reading]float64{VIN: 12, TEMP: 160}))
		t.Run("a write past the command's size is refused and takes nothing", func(t *testing.T) {
			before := wordOf(t, p, 0x57)
			for _, w := range oversized {
				if send(p, w[0], w[1:]...) {
					t.Errorf("a write of %x was taken", w)
				}
			}
			if got := wordOf(t, p, 0x57); got != before {
				t.Errorf("the limit is %#04x, was %#04x", got, before)
			}
			if byteOf(t, p, 0x01) != 0x80 || byteOf(t, p, sTemp) != 0xc0 {
				t.Error("a refused write was taken up")
			}
			p.Set(showing(map[Reading]float64{VIN: 12}))
			if send(p, 0x03, 0, 0) || byteOf(t, p, sTemp) != 0xc0 {
				t.Error("CLEAR_FAULTS with a byte after it cleared")
			}
		})
		t.Run("a word cut short takes nothing", func(t *testing.T) {
			before := wordOf(t, p, 0x57)
			if !send(p, 0x57, 1) || wordOf(t, p, 0x57) != before {
				t.Error("half a word was taken")
			}
		})
		t.Run("a read past the length gives 0xff and does not wrap", func(t *testing.T) {
			for cmd, n := range readLength {
				got, ok := ask(p, cmd, 40)
				if !ok || len(got) != 40 || slices.ContainsFunc(got[n:], func(b byte) bool { return b != 0xff }) {
					t.Errorf("register %#02x reads %x, %v", cmd, got, ok)
				}
			}
		})
		t.Run("the word is read over a repeated start, and nothing is kept past the stop", func(t *testing.T) {
			p.Set(showing(map[Reading]float64{VIN: 12}))
			if got := wordOf(t, p, 0x88); got != 3840 {
				t.Errorf("READ_VIN = %d", got)
			}
			if !p.Start(true) || p.Read() != 0xff {
				t.Error("a read with no command after a stop answered something")
			}
			p.Stop()
		})
		t.Run("a repeated start to read takes nothing of the write before it", func(t *testing.T) {
			before := wordOf(t, p, 0x57)
			if !p.Start(false) || !p.Write(0x57) || !p.Write(1) || !p.Write(2) || !p.Start(true) {
				t.Fatal("refused")
			}
			p.Read()
			p.Stop()
			if wordOf(t, p, 0x57) != before {
				t.Error("the write was taken")
			}
		})
		t.Run("a connection cut off leaves nothing to the next transfer", func(t *testing.T) {
			p.Start(false)
			p.Write(0x57)
			p.Write(9)
			if !send(p, 0x57, 1, 2) || wordOf(t, p, 0x57) != 0x0201 {
				t.Error("the transfer after a cut one was not taken as its own")
			}
		})
		t.Run("a read gives the packet error code after its data", func(t *testing.T) {
			// The bytes of CRC-8 over the write address, command, read address and data of a part at partAddress.
			if got := packetCode([]byte("123456789")...); got != 0xf4 {
				t.Errorf("CRC-8 of the check string is %#02x", got)
			}
			for _, c := range pmbusChips {
				got, ok := ask(pmbusPart(t, c.name, c.shunt), 0x19, 3)
				if !ok || !slices.Equal(got, []byte{0xd0, 0x79, 0xff}) {
					t.Errorf("%s: CAPABILITY reads %x", c.name, got)
				}
			}
			q := pmbusOf(t, "ltc4287")
			q.Set(showing(map[Reading]float64{VIN: 12}))
			for cmd, want := range map[byte][]byte{0x88: {0x00, 0x0f, 0xbf}, 0x99: {3, 'L', 'T', 'C', 0xac}} {
				if got, ok := ask(q, cmd, len(want)); !ok || !slices.Equal(got, want) {
					t.Errorf("register %#02x reads %x, want %x", cmd, got, want)
				}
			}
			// The code covers every byte of the message, those written before the repeated start too.
			if !q.Start(false) || !q.Write(0x57) || !q.Write(1) || !q.Start(true) {
				t.Fatal("refused")
			}
			if got := []byte{q.Read(), q.Read(), q.Read()}; !slices.Equal(got, []byte{0xff, 0x7f, 0x78}) {
				t.Errorf("a read after a byte of data gives %x", got)
			}
			q.Stop()
		})
		t.Run("a write with its packet error code is taken, and one with a wrong code is not", func(t *testing.T) {
			for _, c := range pmbusChips {
				t.Run(c.name, func(t *testing.T) {
					q := pmbusPart(t, c.name, c.shunt)
					for _, w := range []struct {
						name  string
						bytes []byte // the command, its data and the code
						taken func() bool
					}{
						{"a byte", []byte{0x01, 0x00, 0xee}, func() bool { return byteOf(t, q, 0x01) == 0 }},
						{"a word", []byte{0x57, 0x01, 0x02, 0xc6}, func() bool { return wordOf(t, q, 0x57) == 0x0201 }},
					} {
						bad := slices.Clone(w.bytes)
						bad[len(bad)-1] ^= 1
						if !send(q, bad[0], bad[1:]...) || w.taken() {
							t.Errorf("%s with a wrong code was refused or taken", w.name)
						}
						if byteOf(t, q, sCML) != 0x20 || wordOf(t, q, 0x79) != 2 {
							t.Errorf("%s with a wrong code: STATUS_CML %#02x", w.name, byteOf(t, q, sCML))
						}
						send(q, 0x03)
						if !send(q, w.bytes[0], w.bytes[1:]...) || !w.taken() || byteOf(t, q, sCML) != 0 {
							t.Errorf("%s with its code was not taken", w.name)
						}
					}
					send(q, 0x10) // a command it has not, to have a fault to clear
					if !send(q, 0x03, 0x2d) || byteOf(t, q, sCML) != 0xa0 {
						t.Errorf("CLEAR_FAULTS with a wrong code: STATUS_CML %#02x", byteOf(t, q, sCML))
					}
					if !send(q, 0x03, 0x2c) || byteOf(t, q, sCML) != 0 {
						t.Errorf("CLEAR_FAULTS with its code: STATUS_CML %#02x", byteOf(t, q, sCML))
					}
				})
			}
		})
		t.Run("a status summary written with its code", func(t *testing.T) {
			for name, w := range summaries {
				q := pmbusOf(t, "mp5990")
				q.Set(showing(map[Reading]float64{TEMP: 160}))
				q.Set(showing(map[Reading]float64{TEMP: 25}))
				if !send(q, w[0], w[1:]...) || byteOf(t, q, sTemp) != 0 || byteOf(t, q, sCML) != 0 {
					t.Errorf("%s was not taken", name)
				}
			}
			q := pmbusOf(t, "mp5990")
			q.Set(showing(map[Reading]float64{TEMP: 160}))
			q.Set(showing(map[Reading]float64{TEMP: 25}))
			for _, w := range wrongSummaries {
				if !send(q, w[0], w[1:]...) || byteOf(t, q, sTemp) != 0xc0 || byteOf(t, q, sCML) != 0x20 {
					t.Errorf("a write of %x with a wrong code was taken", w)
				}
			}
		})
		t.Run("a part that is not there refuses its address", func(t *testing.T) {
			p.Set(PMBusState{})
			if p.Start(false) || p.Start(true) {
				t.Error("an absent part answered")
			}
			if unset, ok := NewPMBus("mp5990", 0, partAddress); !ok || unset.Start(false) {
				t.Error("a part set to nothing answered")
			}
		})
	})
}

// FuzzPMBusTransfer holds the decoder to its bounds over any traffic: a read past the longest register is the idle bus, and a
// status bit is cleared only by a write of CLEAR_FAULTS or of a 1 to a status register, and then only at its stop.
func FuzzPMBusTransfer(f *testing.F) {
	// An op is two bytes: what it does, and its byte.
	const (
		startW, startR, wr, rd, stp, set = 0, 1, 2, 3, 4, 5
	)
	// Each transfer of the tables is done with a reading past its limit, which a write may clear.
	write := func(w []byte) []byte {
		ops := []byte{set, 200, startW, 0}
		for _, b := range w {
			ops = append(ops, wr, b)
		}
		return append(ops, stp, 0)
	}
	var seeds [][]byte
	for _, w := range oversized {
		seeds = append(seeds, write(w))
	}
	for _, w := range summaries {
		seeds = append(seeds, write(w))
	}
	for _, w := range wrongSummaries {
		seeds = append(seeds, write(w))
	}
	for cmd, n := range readLength {
		ops := []byte{startW, 0, wr, cmd, startR, 0}
		for range n + 1 {
			ops = append(ops, rd, 0)
		}
		seeds = append(seeds, append(ops, stp, 0))
	}
	// Journeys through the faults that the status tests walk and no table holds: a limit that the reading stands past, then
	// CLEAR_FAULTS with its packet error code, and with a wrong one; the status writes; a block read over a repeated start.
	seeds = append(seeds, []byte{set, 160, startW, 0, wr, 0x03, stp, 0},
		[]byte{set, 25, startW, 0, wr, 0x57, wr, 1, wr, 2, wr, 3, stp, 0},
		[]byte{startW, 0, wr, 0x51, wr, 0x64, wr, 0, stp, 0, set, 200, startW, 0, wr, 0x03, wr, 0x2c, stp, 0},
		[]byte{startW, 0, wr, 0x03, wr, 0x2d, stp, 0, startW, 0, wr, 0x19, startR, 0, rd, 0, rd, 0, rd, 0, stp, 0},
		[]byte{startW, 0, wr, 0x44, stp, 0, startW, 0, wr, 0x7e, wr, 0x80, stp, 0},
		[]byte{startW, 0, wr, 0xf2, wr, 0, wr, 0, stp, 0, set, 12, startW, 0, wr, 0x88, startR, 0, rd, 0, rd, 0})
	for chip := range pmbusChips {
		for _, s := range seeds {
			f.Add(uint8(chip), s) //nolint:gosec // three
		}
	}
	f.Fuzz(func(t *testing.T, chip uint8, ops []byte) {
		c := pmbusChips[int(chip)%len(pmbusChips)]
		p := pmbusPart(t, c.name, c.shunt)
		reads := 0
		for i := 0; i+1 < len(ops) && i < 1<<12; i += 2 {
			before := p.status
			var sent byte
			if p.cmd != nil {
				sent = p.cmd.code
			}
			op, b := ops[i]%6, ops[i+1]
			switch op {
			case startW, startR:
				p.Start(op == startR)
				reads = 0
			case wr:
				p.Write(b)
			case rd:
				if got := p.Read(); reads >= 34 && got != 0xff {
					t.Fatalf("read %d gave %#02x", reads, got)
				}
				reads++
			case stp:
				p.Stop()
			case set:
				v := float64(b) - 40
				p.Set(showing(map[Reading]float64{VIN: v, VOUT: v, IOUT: v, PIN: v * 16, TEMP: v}))
			}
			cleared := false
			for j := range before {
				cleared = cleared || before[j]&^p.status[j] != 0
			}
			if cleared && (op != stp || sent != 0x03 && (sent < 0x78 || sent > 0x7e)) {
				t.Fatalf("op %d of command %#02x cleared status %x, now %x", op, sent, before, p.status)
			}
		}
	})
}

// FuzzPMBusEncode holds each reading to the field: any number is a register or a refusal, a greater number is never a lesser
// register, and one within the field reads back within one count.
func FuzzPMBusEncode(f *testing.F) {
	for chip := range pmbusChips {
		for r := range Readings {
			f.Add(uint8(chip), uint8(r), 0.0, 12.0)          //nolint:gosec // small
			f.Add(uint8(chip), uint8(r), -40.0, math.Inf(1)) //nolint:gosec // small
			f.Add(uint8(chip), uint8(r), math.NaN(), 1e308)  //nolint:gosec // small
		}
	}
	f.Fuzz(func(t *testing.T, chip, reading uint8, a, b float64) {
		c := pmbusChips[int(chip)%len(pmbusChips)]
		p := pmbusPart(t, c.name, c.shunt)
		scale := driverScale(t, p, c.name, c.shunt)
		r := Reading(reading) % Readings
		power, unit := r == PIN, 1000.0
		if power {
			unit = 1e6
		}
		word := func(v float64) (int16, bool) {
			p.Set(showing(map[Reading]float64{r: v}))
			out, ok := ask(p, readRegs[r], 2)
			if ok == math.IsNaN(v) {
				t.Fatalf("%g answered %v", v, ok)
			}
			if !ok {
				return 0, false
			}
			w := int16(uint16(out[0]) | uint16(out[1])<<8) //nolint:gosec // signed register
			if w > math.MinInt16 && w < math.MaxInt16 {
				got := driverValue(uint16(w), scale[r], power) //nolint:gosec // back to the register
				if math.Abs(float64(got)-v*unit) > float64(lsb(scale[r], power))+1 {
					t.Fatalf("%g reads back as %d", v, got)
				}
			}
			return w, true
		}
		wa, oka := word(a)
		wb, okb := word(b)
		if oka && okb && a <= b && wa > wb {
			t.Fatalf("%g is %d, above %g at %d", a, wa, b, wb)
		}
	})
}
