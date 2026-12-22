// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

// frames is a script as the emulator sends it: W and R are the starts, wXX a byte written (in hexadecimal), r a byte read,
// n the refusal of the last byte read and p the stop.
func frames(t testing.TB, script string) []byte {
	t.Helper()
	var out []byte
	for _, tok := range strings.Fields(script) {
		data := byte(0)
		if tok[0] == 'w' {
			v, err := strconv.ParseUint(tok[1:], 16, 8)
			if err != nil {
				t.Fatalf("script %q: %v", script, err)
			}
			data = byte(v)
		}
		out = append(out, tok[0], data)
	}
	return out
}

type duplex struct {
	io.Reader
	io.Writer
}

// drive plays script to d as one connection and returns what the part answered, in hexadecimal, and why the connection ended.
func drive(t testing.TB, d Device, script string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Serve(duplex{bytes.NewReader(frames(t, script)), &out}, d)
	return hex.EncodeToString(out.Bytes()), err
}

// reads is n reads, as a script.
func reads(n int) string { return strings.TrimSpace(strings.Repeat("r ", n)) }

// ramp is a 256-byte image of the numbers 0 to 255, as the answers of a read of all of it give them.
func ramp() (image []byte, answered string) {
	for i := range 256 {
		image = append(image, byte(i))
	}
	return image, hex.EncodeToString(image)
}

type step struct {
	script, want string
	ends         error // why the connection ends; io.EOF where a stream ends at a request
}

type part struct {
	name  string
	build func(t *testing.T) Device
	steps []step
}

func sensorAt(c float64) func(*testing.T) Device {
	return func(*testing.T) Device { s := NewSensor(); s.Set(c, true); return s }
}

func eepromOf(size int, image []byte) func(*testing.T) Device {
	return func(t *testing.T) Device {
		e, ok := NewEEPROM(size)
		if !ok || (image != nil && !e.Set(image)) {
			t.Fatalf("an EEPROM of %d bytes holding %d", size, len(image))
		}
		return e
	}
}

func cpldWith(regs map[byte]byte) func(*testing.T) Device {
	return func(*testing.T) Device {
		var file [256]byte
		for at, v := range regs {
			file[at] = v
		}
		c := NewCPLD()
		c.Set(file)
		return c
	}
}

func parts() []part {
	image, answered := ramp()
	long := "000000" + strings.Repeat(answered, 2)[:600] // 300 reads of a part of 256 bytes
	cut := step{script: "W w02 w3c", want: "000000", ends: io.EOF}
	return []part{
		{"sensor temperature and pointer", sensorAt(21.5), []step{
			{script: "W w00 R r r p", want: "0000001580"},
			{script: "R r r p R r p", want: "0015800015"},
			{script: "W w00 R " + reads(5), want: "00000015801580" + "15", ends: io.EOF},
		}},
		{"sensor configuration and limits", sensorAt(21.5), []step{
			{script: "W w01 R r p", want: "00000000"},
			{script: "W w01 w10 p W w01 R r p", want: "00000000000010"},
			{script: "W w02 R r r p W w03 R r r p", want: "000000" + "4b00" + "000000" + "5000"},
			{script: "W w03 w3c w00 p W w03 R r r p", want: "000000" + "00" + "000000" + "3c00"},
			{script: "W w02 w19 wff p W w02 R r r p", want: "000000" + "00" + "000000" + "1980"},
		}},
		{"sensor refuses", sensorAt(21.5), []step{
			{script: "W w04 p", want: "0001"},
			{script: "W w00 w12 p", want: "000001"},
			{script: "W w01 w10 w11 p", want: "00000001"},
			{script: "W w02 w01 w00 w00 p", want: "0000000001"},
			{script: "W w01 p W w04 w20 w21 p W w01 R r p", want: "0000" + "00010101" + "0000" + "00" + "10"},
		}},
		{"sensor cut off", sensorAt(21.5), []step{
			cut,
			{script: "W w02 R r r p", want: "000000" + "3c00"},
			{script: "W", want: "00", ends: io.EOF},
			{script: "R r p", want: "003c"},
			{script: "W w00 R r p", want: "00000015"},
		}},
		{"sensor absent", func(*testing.T) Device { return NewSensor() }, []step{
			{script: "W p", want: "01"},
			{script: "R r p", want: "01ff"},
			{script: "W w00 R r p", want: "0101" + "01ff"},
		}},
		{"sensor of no valid reading", func(t *testing.T) Device { s := NewSensor(); s.Set(1, false); return s }, []step{
			{script: "W p", want: "01"},
		}},
		{"eeprom reads", eepromOf(256, []byte{1, 2, 3, 4}), []step{
			{script: "W w00 R r r r r r p", want: "000000" + "01020304ff"},
			{script: "R r p", want: "00ff"},
			{script: "W w02 R r r p", want: "000000" + "0304"},
			{script: "W wfe R r r r p", want: "000000" + "ffff" + "01"},
		}},
		{"eeprom writes and pages", eepromOf(256, []byte{}), []step{
			{script: "W w10 waa wbb p W w10 R r r p", want: "00000000" + "000000" + "aabb"},
			{script: "W w06 w11 w22 w33 w44 p", want: "000000000000"},
			{script: "W w06 R r r p W w00 R r r p", want: "000000" + "1122" + "000000" + "3344"},
		}},
		{"eeprom of two address bytes", eepromOf(4096, []byte{}), []step{
			{script: "W w01 w00 w42 p W w01 w00 R r p", want: "00000000" + "00000000" + "42"},
			{script: "W w00 w1f w01 w02 p", want: "0000000000"},
			{script: "W w00 w1f R r r p", want: "00000000" + "01ff"},
			{script: "W w00 w00 R r p", want: "00000000" + "02"},
			{script: "W w0f wff w5a p W w0f wff R r r p", want: "00000000" + "00000000" + "5a02"},
		}},
		{"eeprom long read", eepromOf(256, image), []step{
			{script: "W w00 R " + reads(300), want: long, ends: io.EOF},
		}},
		{"eeprom absent", func(t *testing.T) Device {
			e := eepromOf(256, []byte{1})(t).(*EEPROM)
			e.Set(nil)
			return e
		}, []step{{script: "W p", want: "01"}, {script: "R r p", want: "01ff"}}},
		{"eeprom cut off", eepromOf(256, []byte{}), []step{
			{script: "W w20 wab", want: "000000", ends: io.EOF},
			{script: "R r p", want: "00ff"},
			{script: "W w20 R r p", want: "000000" + "ab"},
		}},
		{"cpld registers", cpldWith(map[byte]byte{0: 1, 2: 0x0a, 255: 0x7f}), []step{
			{script: "W w00 R r r r p", want: "000000" + "01000a"},
			{script: "W wff R r r p", want: "000000" + "7f01"},
			{script: "R r p", want: "00" + "00"},
		}},
		{"cpld refuses writes", cpldWith(nil), []step{
			{script: "W w00 w01 p", want: "000001"},
		}},
	}
}

// protocolPart is a part that refuses what its fields say, to show what is done with the rest of a transfer.
type protocolPart struct {
	refuseRead bool
	got        []string
}

func (p *protocolPart) Start(read bool) bool {
	p.got = append(p.got, fmt.Sprint("start ", read))
	return !read || !p.refuseRead
}
func (p *protocolPart) Write(b byte) bool {
	p.got = append(p.got, fmt.Sprint("write ", b))
	return true
}
func (p *protocolPart) Read() byte { p.got = append(p.got, "read"); return 0x2a }

func TestParts(t *testing.T) {
	t.Run("T-EMUC-061", func(t *testing.T) {
		for _, p := range parts() {
			t.Run(p.name, func(t *testing.T) {
				d := p.build(t)
				for i, s := range p.steps {
					got, ends := drive(t, d, s.script)
					if got != s.want {
						t.Errorf("step %d, %q: answered %s, want %s", i, s.script, got, s.want)
					}
					if want := cmpEnd(s.ends); !errors.Is(ends, want) {
						t.Errorf("step %d, %q: ended with %v, want %v", i, s.script, ends, want)
					}
				}
			})
		}
		t.Run("sensor rounds to a half and keeps to its range", func(t *testing.T) {
			for c, want := range map[float64]string{21.26: "1580", 21.24: "1500", 21.25: "1580", -25.5: "e680", -25.26: "e680",
				130: "7d00", -80: "c900", 0: "0000"} {
				s := NewSensor()
				s.Set(c, true)
				if got, _ := drive(t, s, "W w00 R r r p"); got != "000000"+want {
					t.Errorf("%v C read as %s, want %s", c, got, want)
				}
			}
		})
		t.Run("sensor holds a reading as one while a value is pushed between its bytes", func(t *testing.T) {
			s := NewSensor()
			s.Set(21.5, true)
			if !s.Start(false) || !s.Write(0) || !s.Start(true) {
				t.Fatal("a transfer was refused")
			}
			msb := s.Read()
			s.Set(-25.5, true)
			if lsb := s.Read(); msb != 0x15 || lsb != 0x80 {
				t.Errorf("read %02x%02x", msb, lsb)
			}
		})
		t.Run("a register file is set whole: a register left out of a later setting reads 0", func(t *testing.T) {
			c := cpldWith(map[byte]byte{0: 1, 1: 1})(t).(*CPLD)
			c.Set([256]byte{1: 2})
			if got, _ := drive(t, c, "W w00 R r r p"); got != "000000"+"0002" {
				t.Errorf("read %s", got)
			}
		})
		t.Run("a register file read while it is set answers from the file as it was at the read's start", func(t *testing.T) {
			c := cpldWith(map[byte]byte{0: 1, 1: 1})(t).(*CPLD)
			if !c.Start(false) || !c.Write(0) || !c.Start(true) {
				t.Fatal("a transfer was refused")
			}
			first := c.Read()
			c.Set([256]byte{0: 2, 1: 2})
			if second := c.Read(); first != 1 || second != 1 {
				t.Errorf("one read gave %02x%02x, want the old file throughout", first, second)
			}
			if got, _ := drive(t, c, "W w00 R r r p"); got != "000000"+"0202" {
				t.Errorf("the next read gave %s, want the new file", got)
			}
		})
		t.Run("an image that does not fit is not kept", func(t *testing.T) {
			e, ok := NewEEPROM(128)
			if !ok || !e.Set([]byte{7}) || e.Set(make([]byte, 129)) {
				t.Fatal("the bound of the image is not that of the part")
			}
			if got, _ := drive(t, e, "W w00 R r p"); got != "00000007" {
				t.Errorf("read %s", got)
			}
		})
		t.Run("a size of no 24C part", func(t *testing.T) {
			for _, size := range []int{0, 64, 300, 512, 2048, 128 << 10} {
				if _, ok := NewEEPROM(size); ok {
					t.Errorf("a part of %d bytes", size)
				}
			}
		})
	})
}

func cmpEnd(err error) error {
	if err == nil {
		return io.EOF
	}
	return err
}

func TestServe(t *testing.T) {
	t.Run("every start and byte is answered once, and a stop or a refusal is not", func(t *testing.T) {
		p := &protocolPart{}
		got, err := drive(t, p, "W w05 R r n p")
		if got != "0000002a" || !errors.Is(err, io.EOF) {
			t.Errorf("answered %s, ended with %v", got, err)
		}
		if want := "start false write 5 start true read"; strings.Join(p.got, " ") != want {
			t.Errorf("the part saw %q, want %q", strings.Join(p.got, " "), want)
		}
	})
	t.Run("a refused repeated start still answers the bytes that follow it", func(t *testing.T) {
		p := &protocolPart{refuseRead: true}
		got, _ := drive(t, p, "W w00 R r w05 p")
		if got != "00"+"00"+"01"+"ff"+"01" {
			t.Errorf("answered %s", got)
		}
		if strings.Join(p.got, " ") != "start false write 0 start true" {
			t.Errorf("the part was handed %q after its refusal", strings.Join(p.got, " "))
		}
	})
	t.Run("a request of no known kind ends the connection unanswered", func(t *testing.T) {
		got, err := play(t, &protocolPart{}, []byte{'x', 0, 'W', 0})
		if got != "" || !errors.Is(err, ErrFrame) {
			t.Errorf("answered %q, ended with %v", got, err)
		}
	})
	t.Run("half a request is a connection cut off", func(t *testing.T) {
		got, err := play(t, &protocolPart{}, []byte{'W', 0, 'R'})
		if got != "\x00" || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("answered %q, ended with %v", got, err)
		}
	})
	t.Run("a write that cannot be sent ends the connection", func(t *testing.T) {
		err := Serve(duplex{bytes.NewReader(frames(t, "W")), failing{}}, &protocolPart{})
		if !errors.Is(err, errBroken) {
			t.Errorf("ended with %v", err)
		}
	})
}

var errBroken = errors.New("broken")

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errBroken }

// play plays raw bytes to d and returns the answers.
func play(t testing.TB, d Device, in []byte) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Serve(duplex{bytes.NewReader(in), &out}, d)
	return out.String(), err
}

func FuzzServe(f *testing.F) {
	for _, p := range parts() {
		for _, s := range p.steps {
			f.Add(frames(f, s.script))
		}
	}
	for _, script := range []string{"W w00 R r r r r r r r r r r p", "W w06 w04 w31 w12 w30 p", "W w07 w31 w05 w27 p",
		"W w07 w30 w02 w27 p", "W w00 w85 p"} {
		f.Add(frames(f, script))
	}
	f.Add([]byte{'x', 0})
	f.Add([]byte{'W'})
	f.Fuzz(func(t *testing.T, in []byte) {
		image, _ := ramp()
		e, _ := NewEEPROM(256)
		e.Set(image)
		s := NewSensor()
		s.Set(21.5, true)
		chip := NewClock(func() time.Time { return chipStart }, func(time.Time) {})
		for _, d := range []Device{s, e, NewCPLD(), NewSensor(), chip} {
			out, err := play(t, d, in)
			want := 0
			for i := 0; i+1 < len(in); i += 2 {
				if bytes.IndexByte([]byte("WRwr"), in[i]) >= 0 {
					want++
				} else if bytes.IndexByte([]byte("np"), in[i]) < 0 {
					break
				}
			}
			if len(out) != want {
				t.Fatalf("%d answers to %d requests", len(out), want)
			}
			if err == nil {
				t.Fatal("a connection ended with no reason")
			}
		}
	})
}
