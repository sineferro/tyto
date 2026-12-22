// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var readings = []struct {
	name, answer string
	want         time.Time // zero for no reading
}{
	{"the two counters", "000000001e781000: 0x14090000 0x00141a0c\r\n", time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)},
	{"the last second of a century", "000000001e781000: 0x1f173b3b 0x0013630c\r\n",
		time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC)},
	{"an hour past the day", "000000001e781000: 0x14180000 0x00141a0c\r\n", time.Time{}},
	{"a minute past the hour", "000000001e781000: 0x14003c00 0x00141a0c\r\n", time.Time{}},
	{"a second past the minute", "000000001e781000: 0x1400003c 0x00141a0c\r\n", time.Time{}},
	{"a year past the century", "000000001e781000: 0x14000000 0x0014640c\r\n", time.Time{}},
	{"a year before any clock's", "000000001e781000: 0x01000000 0x0013450c\r\n", time.Time{}},
	{"one word", "000000001e781000: 0x14090000\r\n", time.Time{}},
	{"three words", "000000001e781000: 0x14090000 0x00141a0c 0x00000000\r\n", time.Time{}},
	{"a word past 32 bits", "000000001e781000: 0x114090000 0x00141a0c\r\n", time.Time{}},
	{"no address", "0x14090000 0x00141a0c", time.Time{}},
	{"an answer longer than any", "a: 0x14090000 0x00141a0c" + strings.Repeat(" ", 300), time.Time{}},
}

func TestReading(t *testing.T) {
	for _, c := range readings {
		t.Run(c.name, func(t *testing.T) {
			b, _ := json.Marshal(c.answer)
			got, ok := parseRTC(b)
			if ok != !c.want.IsZero() || !got.Equal(c.want) {
				t.Errorf("read %v, %v, want %v", got, ok, c.want)
			}
		})
	}
	t.Run("an answer that is no text", func(t *testing.T) {
		if _, ok := parseRTC([]byte("{}")); ok {
			t.Error("read a time of an object")
		}
	})
}

func FuzzReading(f *testing.F) {
	for _, c := range readings {
		b, _ := json.Marshal(c.answer)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		at, ok := parseRTC(b)
		if ok && (at.Year() < 1970 || at.Year() > 25599 || at.Location() != time.UTC) || !ok && !at.IsZero() {
			t.Fatalf("read %v, %v", at, ok)
		}
	})
}
