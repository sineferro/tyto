// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"strings"
	"testing"
	"time"
)

// Wednesday, at a fraction of a second that a set must carry, lest it lose a second.
var chipStart = time.Date(2026, 3, 11, 14, 37, 52, 750e6, time.UTC)

// chip is a clock whose time is at, moved by each set as the controller's is, with the sets it was given.
type chip struct {
	*Clock
	at   time.Time
	sets []time.Time
}

func newChip() *chip {
	c := &chip{at: chipStart}
	c.Clock = NewClock(func() time.Time { return c.at }, func(t time.Time) {
		c.at = t
		c.sets = append(c.sets, t)
	})
	return c
}

func (c *chip) play(t *testing.T, script, want string) {
	t.Helper()
	got, _ := drive(t, c.Clock, script)
	if got != want {
		t.Fatalf("%q answered %s, want %s", script, got, want)
	}
}

func TestClock(t *testing.T) {
	t.Run("T-EMUC-035", func(t *testing.T) {
		t.Run("the time registers in BCD, the weekday in binary, over the pointer that moves on", func(t *testing.T) {
			c := newChip()
			c.at = c.at.In(time.FixedZone("east", 3*3600)) // the chip keeps UTC
			c.play(t, "W w00 R "+reads(10)+" p", "000000"+"52003700"+"14000311"+"0326")
			c.play(t, "W w04 R r r p", "000000"+"1400")
		})
		t.Run("a read holds the time of its start", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w00 p", "0000")
			if !c.Start(true) {
				t.Fatal("refused")
			}
			first := c.Read()
			c.at = c.at.Add(8 * time.Second)
			c.Read()
			if minute := c.Read(); first != 0x52 || minute != 0x37 {
				t.Errorf("read %02x then minute %02x", first, minute)
			}
		})
		t.Run("the driver's set is taken at each transfer, and keeps the fraction of the second", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w00 w05 p", "000000")
			c.play(t, "W w02 w45 p", "000000")
			c.play(t, "W w04 w09 p", "000000")
			c.play(t, "W w06 w04 w31 w12 w30 p", "000000000000")
			want := time.Date(2030, 12, 31, 9, 45, 5, 750e6, time.UTC)
			if !c.at.Equal(want) {
				t.Errorf("the time is %v, want %v", c.at, want)
			}
			c.play(t, "W w00 R r r r r r r r r r r p", "000000"+"05004500"+"09000231"+"1230")
		})
		t.Run("a date that no write alone makes is taken once the rest of the transfer makes one", func(t *testing.T) {
			c := newChip()
			c.at = time.Date(2026, 4, 11, 10, 0, 0, 0, time.UTC)
			c.play(t, "W w07 w31 w05 w27 p", "0000000000")
			want := time.Date(2027, 5, 31, 10, 0, 0, 0, time.UTC)
			if len(c.sets) != 1 || !c.sets[0].Equal(want) {
				t.Errorf("sets of %v, want one of %v", c.sets, want)
			}
		})
		t.Run("a repeated start ends a write as the stop does, and what follows it reads the time set", func(t *testing.T) {
			for _, next := range []string{"W w00 R r r r p", "W w01 w00 p W w00 R r r r p"} {
				c := newChip()
				got, _ := drive(t, c.Clock, "W w00 w05 "+next)
				want := time.Date(2026, 3, 11, 14, 37, 5, 750e6, time.UTC)
				if len(c.sets) != 1 || !c.sets[0].Equal(want) || !strings.HasSuffix(got, "050037") {
					t.Errorf("%s: answered %s, sets of %v, want one of %v", next, got, c.sets, want)
				}
			}
		})
		t.Run("a seconds write keeps the date", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w00 w05 p", "000000")
			want := time.Date(2026, 3, 11, 14, 37, 5, 750e6, time.UTC)
			if len(c.sets) != 1 || !c.sets[0].Equal(want) {
				t.Errorf("sets of %v, want one of %v", c.sets, want)
			}
		})
		t.Run("a transfer that leaves no date, or is cut off, takes nothing and reads the clock again", func(t *testing.T) {
			for name, script := range map[string]string{
				"30 February": "W w07 w30 w02 w27 p",
				"cut off":     "W w07 w15 w04 w27",
			} {
				c := newChip()
				drive(t, c.Clock, script)
				if len(c.sets) != 0 {
					t.Errorf("%s: sets of %v", name, c.sets)
				}
				if got, _ := drive(t, c.Clock, "W w07 R r r r p"); got != "000000"+"110326" {
					t.Errorf("%s: the date then reads %s", name, got)
				}
			}
		})
		t.Run("the bits the chip ignores are ignored", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w00 w85 p W w02 wc5 p W w04 w49 p", "000000"+"000000"+"000000")
			c.play(t, "W w07 wd5 we4 w27 p", "0000000000")
			if want := time.Date(2027, 4, 15, 9, 45, 5, 750e6, time.UTC); !c.at.Equal(want) {
				t.Errorf("the time is %v, want %v", c.at, want)
			}
		})
		t.Run("a read with no pointer written reads the time of its start where the last left off", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w00 p", "0000")
			c.at = c.at.Add(3 * time.Second)
			c.play(t, "R r r r p", "00"+"550037")
		})
		t.Run("the pointer moves on from 0xff to the seconds", func(t *testing.T) {
			c := newChip()
			c.play(t, "W wff R r r p", "000000"+"0052")
			c.play(t, "W wff w00 w05 p", "00000000")
			if want := time.Date(2026, 3, 11, 14, 37, 5, 750e6, time.UTC); len(c.sets) != 1 || !c.sets[0].Equal(want) {
				t.Errorf("sets of %v, want one of %v", c.sets, want)
			}
		})
		t.Run("a chip with no setter drops a write", func(t *testing.T) {
			at := chipStart
			c := NewClock(func() time.Time { return at }, nil)
			if got, _ := drive(t, c, "W w00 w05 p W w00 R r p"); got != "000000"+"000000"+"52" {
				t.Errorf("answered %s", got)
			}
		})
		t.Run("bytes that are no time are not taken", func(t *testing.T) {
			for name, script := range map[string]string{
				"a second of no BCD digit": "W w00 w1a p",
				"a minute of 60":           "W w02 w60 p",
				"an hour of 24":            "W w04 w24 p",
				"a month of 13":            "W w08 w13 p",
				"a day of 0":               "W w07 w00 p",
				"a day its month has not":  "W w07 w32 p",
				"a year of no BCD digit":   "W w09 wa0 p",
				"the weekday, derived":     "W w06 w06 p",
			} {
				c := newChip()
				got, _ := drive(t, c.Clock, script)
				if got != "000000" || len(c.sets) != 0 {
					t.Errorf("%s: answered %s, the time set to %v", name, got, c.sets)
				}
			}
		})
		t.Run("the battery bits read set after the driver's probe writes 0 over them", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w0b R r p", "00000007")
			c.play(t, "W w0b w00 p W w0b R r p", "000000"+"00000007")
			c.play(t, "W w0b w40 p W w0b R r p", "000000"+"00000047")
			if len(c.sets) != 0 {
				t.Errorf("a set of %v", c.sets)
			}
		})
		t.Run("control, alarm and clock-out keep what is written and set nothing", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w01 w11 p W w03 w22 p W w05 w33 p W w0a w44 p W w0c w55 p", "000000"+"000000"+"000000"+"000000"+"000000")
			c.play(t, "W w01 R r p W w03 R r p W w05 R r p W w0a R r p W w0c R r p",
				"000000"+"11"+"000000"+"22"+"000000"+"33"+"000000"+"44"+"000000"+"55")
			if len(c.sets) != 0 {
				t.Errorf("a set of %v", c.sets)
			}
		})
		t.Run("the part register reads 0, whatever was written", func(t *testing.T) {
			c := newChip()
			c.play(t, "W w21 wee p W w21 R r p", "000000"+"00000000")
		})
		t.Run("a chip with no time does not answer", func(t *testing.T) {
			got, _ := drive(t, NewClock(nil, nil), "W w00 p R r p")
			if got != "01"+"01"+"01ff" {
				t.Errorf("answered %s", got)
			}
		})
	})
}
