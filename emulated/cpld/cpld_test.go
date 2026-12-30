// SPDX-License-Identifier: BSD-3-Clause

package cpld

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
)

const (
	chipHC = "lcmxo2-4000hc"
	chipLF = "lcmxo3lf-4300c"
)

func cpldOf(t testing.TB, chip string) *Port {
	t.Helper()
	n := new(int)
	c, ok := New(chip, func() { *n++ })
	reconfigures.Store(c, n)
	if !ok {
		t.Fatalf("no part for %s", chip)
	}
	return c
}

// xfer writes the bytes of send, in hexadecimal, then reads n bytes after a repeated start where n is over 0, and stops.
// It returns the bytes read, and "!" for each byte refused.
func xfer(d i2c.Device, send string, n int) string {
	b, err := hex.DecodeString(strings.ReplaceAll(send, " ", ""))
	if err != nil {
		panic(err)
	}
	var out strings.Builder
	d.Start(false)
	for _, v := range b {
		if !d.Write(v) {
			out.WriteByte('!')
		}
	}
	if n > 0 {
		d.Start(true)
		for range n {
			fmt.Fprintf(&out, "%02x", d.Read())
		}
	}
	if s, ok := d.(i2c.Stopper); ok {
		s.Stop()
	}
	return out.String()
}

type exchange struct {
	send string
	n    int
	want string
}

func page(b byte) string { return strings.Repeat(fmt.Sprintf("%02x", b), 16) }

const (
	enable    = "74 08 00 00"
	erase     = "0e 0c 00 00"
	rewind    = "46 00 00 00"
	setDone   = "5e 00 00 00"
	disable   = "26 00 00"
	askStatus = "3c 00 00 00"
	busy      = "f0 00 00 00"
	code      = "c0 00 00 00"
)

func replay(t *testing.T, d i2c.Device, steps []exchange) {
	t.Helper()
	for i, s := range steps {
		if got := xfer(d, s.send, s.n); got != s.want {
			t.Fatalf("step %d, %s: read %q, want %q", i, s.send, got, s.want)
		}
	}
}

// program is the steps that write usercode and one page and set DONE, the busy polls answered.
func program(usercode string) []exchange {
	return []exchange{
		{enable, 0, ""}, {erase, 0, ""}, {busy, 1, "80"}, {busy, 1, "80"}, {busy, 1, "00"}, {rewind, 0, ""},
		{"70 00 00 01" + page(0xa5), 0, ""}, {busy, 1, "00"},
		{"c2 00 00 00" + usercode, 0, ""}, {setDone, 0, ""}, {busy, 1, "80"}, {busy, 1, "00"}, {disable, 0, ""},
	}
}

func wantRunning(t *testing.T, c *Port, usercode uint32, valid bool) {
	t.Helper()
	if u, v := c.Running(); u != usercode || v != valid {
		t.Errorf("running %08x, %v, want %08x, %v", u, v, usercode, valid)
	}
}

// reconfigures counts the reconfigures each part told of, and told of since the last look.
var reconfigures sync.Map

func signalled(c *Port) bool {
	n, _ := reconfigures.Load(c)
	count := n.(*int)
	was := *count > 0
	*count = 0
	return was
}

func TestPort(t *testing.T) {
	t.Run("T-EMUC-150", func(t *testing.T) {
		for chip, id := range map[string]string{chipHC: "012bc043", chipLF: "612bc043"} {
			c := cpldOf(t, chip)
			replay(t, c, []exchange{
				{"e0 00 00 00", 6, id + "ffff"},
				{code, 4, "00000000"},
				{askStatus, 4, "00000000"},
				{"ff ff ff ff", 0, ""},
				{"e0 00 00", 4, "ffffffff"},
				{"", 2, "ffff"},
			})
			// A command ends at its stop: a read on its own gets nothing of it.
			xfer(c, "e0 00 00 00", 0)
			c.Start(true)
			if got := c.Read(); got != 0xff {
				t.Errorf("read after the stop gave %#x", got)
			}
		}
		if _, ok := New("lcmxo2-9999", nil); ok {
			t.Error("a part for a chip off the list")
		}
	})
	t.Run("T-EMUC-151", func(t *testing.T) {
		// Both forms of Enable, and the status bytes: busy and fail are bits 4 and 5 of the third.
		for _, en := range []string{"74 08 00", "74 08 00 00", "c6 08 00", "c6 08 00 00"} {
			replay(t, cpldOf(t, chipLF), []exchange{
				{en, 0, ""}, {askStatus, 4, "00000200"}, {disable, 0, ""}, {askStatus, 4, "00000000"},
			})
		}
		replay(t, cpldOf(t, chipLF), []exchange{
			{erase, 0, ""},
			{askStatus, 4, "10002000"}, // outside configuration mode: invalid command and fail
			{enable, 0, ""}, {askStatus, 4, "00000200"},
			{"12 00 00 00", 0, ""}, {askStatus, 4, "10002200"}, // no such command
			{disable, 0, ""}, {askStatus, 4, "00000000"},
			{"70 00 00 01" + page(1), 0, ""}, {askStatus, 4, "10002000"},
			{"79 00 00", 0, ""}, {askStatus, 4, "00000000"},
		})
	})
	t.Run("T-EMUC-152", func(t *testing.T) {
		c := cpldOf(t, chipLF)
		replay(t, c, []exchange{
			{enable, 0, ""}, {erase, 0, ""}, {busy, 1, "80"}, {busy, 2, "80ff"}, {busy, 1, "00"}, {askStatus, 4, "00000200"},
			// A poll of the status counts as one of the busy flag does.
			{erase, 0, ""}, {askStatus, 4, "00001200"}, {askStatus, 4, "00001200"}, {askStatus, 4, "00000200"},
			{erase, 0, ""}, {askStatus, 4, "00001200"}, {busy, 1, "80"}, {busy, 1, "00"},
			// A page is programmed by the first poll.
			{rewind, 0, ""}, {"70 00 00 01 44", 0, ""}, {askStatus, 4, "00000200"}, {busy, 1, "00"},
			{rewind, 0, ""}, {"70 00 00 01" + page(0x11), 0, ""}, {"70 00 00 01 22 23", 0, ""},
			{rewind, 0, ""}, {"73 00 00 01", 16, page(0x11)}, {"73 00 00 01", 16, "2223" + strings.Repeat("00", 14)},
			{"b4 00 00 00 00 00 00 01", 0, ""}, {"73 00 00 01", 2, "2223"},
			{"c2 00 00 00 01 02 03 04", 0, ""}, {code, 4, "01020304"},
			{askStatus, 4, "00000200"},
			// A short page over a written one leaves its rest erased.
			{rewind, 0, ""}, {"70 00 00 01 33", 0, ""}, {rewind, 0, ""}, {"73 00 00 01", 16, "33" + strings.Repeat("00", 15)},
		})
		wantRunning(t, c, 0, false) // nothing is in force until a reconfigure
		if signalled(c) {
			t.Error("programming signalled a reconfigure")
		}
		replay(t, c, []exchange{{setDone, 0, ""}, {busy, 1, "80"}, {askStatus, 4, "00000300"}, {disable, 0, ""}})
		if signalled(c) {
			t.Error("leaving transparent mode reconfigured")
		}
		c.PowerCycle()
		wantRunning(t, c, 0x01020304, true)
	})
	t.Run("T-EMUC-153", func(t *testing.T) {
		c := cpldOf(t, chipLF)
		c.Load(7, true)
		replay(t, c, []exchange{{enable, 0, ""}, {"70 00 00 01" + page(9), 0, ""}, {disable, 0, ""}})
		c.Load(9, false)
		wantRunning(t, c, 0, false)
		// A design given replaces what was written.
		replay(t, c, []exchange{{enable, 0, ""}, {rewind, 0, ""}, {"73 00 00 01", 16, page(0)}, {disable, 0, ""}})
		replay(t, c, []exchange{{code, 4, "00000000"}})
		c.Load(7, true)
		wantRunning(t, c, 7, true)
		replay(t, c, []exchange{{code, 4, "00000007"}, {askStatus, 4, "00000100"}})
		replay(t, c, program("0000000a"))
		wantRunning(t, c, 7, true)
		replay(t, c, []exchange{{code, 4, "0000000a"}, {"79 00 00", 0, ""}})
		wantRunning(t, c, 10, true)
		if !signalled(c) || signalled(c) {
			t.Error("REFRESH signals once")
		}
		// Offline mode reconfigures when it is left.
		replay(t, c, []exchange{{"c6 08 00", 0, ""}, {erase, 0, ""}, {code, 4, "00000000"}})
		wantRunning(t, c, 10, true)
		replay(t, c, []exchange{{disable, 0, ""}})
		wantRunning(t, c, 0, false)
		if !signalled(c) {
			t.Error("leaving offline mode did not signal")
		}
	})
	t.Run("T-EMUC-154", func(t *testing.T) {
		cuts := map[string][]exchange{
			"after the erase":    {{enable, 0, ""}, {erase, 0, ""}},
			"among the pages":    {{enable, 0, ""}, {erase, 0, ""}, {"70 00 00 01" + page(1), 0, ""}},
			"before DONE":        append(program("00000009")[:9:9], exchange{disable, 0, ""}),
			"DONE with no pages": {{enable, 0, ""}, {erase, 0, ""}, {setDone, 0, ""}},
		}
		for name, steps := range cuts {
			t.Run(name, func(t *testing.T) {
				c := cpldOf(t, chipLF)
				c.Load(7, true)
				replay(t, c, steps)
				wantRunning(t, c, 7, true)
				if name == "DONE with no pages" {
					replay(t, c, []exchange{{busy, 1, "80"}, {askStatus, 4, "00000300"}})
				}
				c.PowerCycle()
				wantRunning(t, c, 0, false)
				// A blank part answers its configuration port, so that another attempt recovers it.
				replay(t, c, program("00000002"))
				c.PowerCycle()
				wantRunning(t, c, 2, true)
			})
		}
		// A power cycle leaves configuration mode and clears what it did not finish.
		c := cpldOf(t, chipLF)
		replay(t, c, []exchange{{enable, 0, ""}, {erase, 0, ""}})
		c.PowerCycle()
		replay(t, c, []exchange{{askStatus, 4, "00000000"}, {busy, 1, "00"}, {"73 00 00 01", 1, "ff"}})
	})
	t.Run("T-EMUC-155", func(t *testing.T) {
		c := cpldOf(t, chipLF)
		// Bytes past what a command takes are acknowledged and ignored.
		replay(t, c, []exchange{
			{enable + "ff", 0, ""}, {askStatus, 4, "00000200"},
			{"70 00 00 01" + page(1) + "02 03", 0, ""}, {"c2 00 00 00 01 02 03 04 05", 0, ""}, {code, 4, "01020304"},
			{rewind, 0, ""}, {"73 00 00 01", 16, page(1)}, {"73 00 00 01", 16, page(0)},
			{"b4 00 00 00 00 00 00 00 05", 0, ""}, {"73 00 00 01", 1, "01"}, {askStatus, 4, "00000200"},
			// So with a command there is none of.
			{"12 00 00 00 00 00", 0, ""}, {askStatus, 4, "10002200"}, {enable, 0, ""},
		})
		// A write that a repeated start to write ends is dropped, not run.
		c.Start(false)
		for _, b := range []byte{0x26, 0, 0} {
			c.Write(b)
		}
		replay(t, c, []exchange{{askStatus, 4, "00000200"}})
		// A command short of what it takes is not run: it fails.
		for _, send := range []string{"70 00 00 01", "c2 00 00 00 01", "b4 00 00 00 00 00", "f8 00 00 00 01", "0e 0c", "74 08"} {
			replay(t, c, []exchange{{send, 0, ""}, {askStatus, 4, "10002200"}, {enable, 0, ""}, {askStatus, 4, "00000200"}})
		}
	})
	t.Run("T-EMUC-156", func(t *testing.T) {
		// The page past the last: LCMXO2-4000 has 5758, the last is 0x167d.
		for _, chip := range []string{chipHC, chipLF} {
			c := cpldOf(t, chip)
			replay(t, c, []exchange{
				{enable, 0, ""},
				{"b4 00 00 00 00 00 16 7d", 0, ""}, {"70 00 00 01" + page(3), 0, ""}, {askStatus, 4, "00000200"},
				{"70 00 00 01" + page(3), 0, ""}, {askStatus, 4, "00002200"}, // the pointer ran past
				{enable, 0, ""}, {"b4 00 00 00 00 00 16 7e", 0, ""}, {"73 00 00 01", 2, "ffff"}, {askStatus, 4, "00002200"},
				{enable, 0, ""}, {rewind, 0, ""}, {"73 00 00 02", 2, "ffff"}, {askStatus, 4, "00002200"}, // one page a read
			})
		}
	})
	t.Run("T-EMUC-157", func(t *testing.T) {
		// UFM, the feature row and the security commands are kept or accepted, and change nothing of the configuration.
		c := cpldOf(t, chipLF)
		c.Load(7, true)
		replay(t, c, []exchange{
			{enable, 0, ""},
			{"47 00 00 00", 0, ""}, {"c9 00 00 01" + page(0x44), 0, ""}, {busy, 1, "00"}, {"47 00 00 00", 0, ""},
			{"ca 00 00 01", 16, page(0x44)},
			{"b4 00 00 00 40 00 00 00", 0, ""}, {"ca 00 00 01", 1, "44"},
			{"e4 00 00 00 01 02 03 04 05 06 07 08", 0, ""}, {"e7 00 00 00", 8, "0102030405060708"},
			{"f8 00 00 00 aa bb", 0, ""}, {"fb 00 00 00", 2, "aabb"},
			{"ce 00 00 00", 0, ""}, {"cf 00 00 00", 0, ""}, {"f9 00 00 00 01 02", 0, ""},
			{askStatus, 4, "00000300"}, {rewind, 0, ""}, {"73 00 00 01", 16, page(0)},
			{"cb 00 00 00", 0, ""}, {"47 00 00 00", 0, ""}, {"ca 00 00 01", 16, page(0)},
			{"0e 02 00 00", 0, ""}, {"e7 00 00 00", 8, "0000000000000000"}, {disable, 0, ""},
		})
		c.PowerCycle()
		wantRunning(t, c, 7, true)
		// The configuration and the user flash are erased apart.
		kept := []exchange{
			{enable, 0, ""}, {rewind, 0, ""}, {"70 00 00 01" + page(0x55), 0, ""},
			{"47 00 00 00", 0, ""}, {"c9 00 00 01" + page(0x66), 0, ""},
		}
		replay(t, c, kept)
		replay(t, c, []exchange{{"0e 04 00 00", 0, ""},
			{rewind, 0, ""}, {"73 00 00 01", 16, page(0)}, {"47 00 00 00", 0, ""}, {"ca 00 00 01", 16, page(0x66)}})
		replay(t, c, kept)
		replay(t, c, []exchange{{"0e 08 00 00", 0, ""},
			{rewind, 0, ""}, {"73 00 00 01", 16, page(0x55)}, {"47 00 00 00", 0, ""}, {"ca 00 00 01", 16, page(0)}})
	})
	t.Run("T-EMUC-158", func(t *testing.T) {
		c := cpldOf(t, chipLF)
		reset := c.Reset()
		replay(t, c, []exchange{{enable, 0, ""}, {"12 00 00 00", 0, ""}, {askStatus, 4, "10002200"}})
		c.Start(false)
		for _, b := range []byte{0x3c, 0, 0, 0} {
			c.Write(b)
		}
		c.Start(true)
		if got := c.Read(); got != 0x10 {
			t.Fatalf("read %#x", got)
		}
		// Any write at the address three up resets the command interpreter and flushes what was queued.
		if got := xfer(reset, "00", 2); got != "ffff" {
			t.Errorf("the reset address answered %q", got)
		}
		if got := c.Read(); got != 0xff {
			t.Errorf("a queued read survived the reset: %#x", got)
		}
		replay(t, c, []exchange{{askStatus, 4, "00000000"}})
		// A start to read alone resets nothing.
		replay(t, c, []exchange{{enable, 0, ""}})
		reset.Start(true)
		replay(t, c, []exchange{{askStatus, 4, "00000200"}})
	})
	t.Run("T-EMUC-159", func(t *testing.T) {
		r := i2c.NewRegisters()
		r.SetSilent(true)
		if r.Start(false) || r.Start(true) {
			t.Error("a silenced register file answers")
		}
		r.SetSilent(false)
		if !r.Start(false) {
			t.Error("a register file no longer silenced refuses")
		}
		c := cpldOf(t, chipLF)
		c.Load(7, true)
		var got bytes.Buffer
		c.SetPresent(false)
		if c.Start(false) || c.Reset().Start(false) {
			got.WriteString("answered")
		}
		c.SetPresent(true)
		if !c.Start(false) || !c.Reset().Start(false) || got.Len() != 0 {
			t.Error("an absent part answers, or a present one does not")
		}
	})
}

func FuzzPort(f *testing.F) {
	for _, s := range []string{
		enable, erase, askStatus, busy, code, "70 00 00 01" + page(1), "73 00 00 01", "b4 00 00 00 00 00 16 7d", "c2 00 00 00 01",
		"79 00 00", "c6 08 00", disable,
	} {
		b, _ := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
		f.Add(b, byte(4))
		f.Add(append([]byte{byte(len(b))}, b...), byte(1))
	}
	f.Fuzz(func(t *testing.T, in []byte, reads byte) {
		c, _ := New(chipLF, func() {})
		reset := c.Reset()
		// The input is transfers, each led by its length.
		for len(in) > 0 {
			n := min(int(in[0]), len(in)-1)
			d := i2c.Device(c)
			if in[0]&0x80 != 0 {
				d = reset
			}
			d.Start(false)
			for _, b := range in[1 : 1+n] {
				d.Write(b)
			}
			if len(c.data) > maxTransfer {
				t.Fatalf("holds %d bytes of a transfer", len(c.data))
			}
			d.Start(true)
			for range int(reads) % 32 {
				d.Read()
			}
			c.Stop()
			if len(c.flash.cf) > c.chip.cf*pageSize || len(c.flash.ufm) > c.chip.ufm*pageSize {
				t.Fatal("the flash grew")
			}
			in = in[1+n:]
		}
	})
}
