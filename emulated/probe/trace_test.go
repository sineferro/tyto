// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode"
)

// line is a line of the trace as the emulator writes it.
func line(bus string, addr, recv int) string {
	return fmt.Sprintf("i2c_start_unanswered bus=%s address=0x%02x recv=%d\n", bus, addr, recv)
}

var traceCases = []struct {
	name string
	in   string
	want trace
}{
	{"nothing", "", trace{}},
	{"a send and a receive of one address are two", line("b.4", 0x0b, 0) + line("b.4", 0x0b, 1) + line("b.4", 0x0b, 1),
		trace{asked: []Address{{"b.4", 0x0b, false, 1}, {"b.4", 0x0b, true, 2}}}},
	{"the prefix of a time stamp is dropped", "812@1734829200.000123:" + line("b.4", 0x4a, 0) + line("b.4", 0x4a, 0),
		trace{asked: []Address{{"b.4", 0x4a, false, 2}}}},
	{"by bus, then address", line("b.5", 1, 0) + line("b.4", 2, 0) + line("b.4", 1, 0),
		trace{asked: []Address{{"b.4", 1, false, 1}, {"b.4", 2, false, 1}, {"b.5", 1, false, 1}}}},
	{"other lines are counted", "noise\n\n" + "x " + line("b.4", 1, 0) + "i2c_start_unanswered bus=b.4 address=0x01 recv=2\n" +
		"i2c_start_unanswered bus=b.4 address=0x100 recv=0\n" + "i2c_start_unanswered bus=b c address=0x01 recv=0\n" +
		strings.TrimSuffix(line("b.4", 1, 0), "\n") + " x\n" + "i2c_start_unanswered bus=b.4 address=0x01 recv=",
		trace{unparsed: 8}},
	{"a last line with no end is read where it is whole", strings.TrimSuffix(line("b.4", 1, 1), "\n"),
		trace{asked: []Address{{"b.4", 1, true, 1}}}},
	{"a line too long is counted once and the next is read", strings.Repeat("y", 100<<10) + "\n" + line("b.4", 1, 0),
		trace{asked: []Address{{"b.4", 1, false, 1}}, unparsed: 1}},
	{"the end of a line too long is no line", strings.Repeat("y", 4096) + line("b.4", 1, 0), trace{unparsed: 1}},
	{"a line too long that nothing ends is counted", strings.Repeat("y", 8192), trace{unparsed: 1}},
	{"a bus name of nothing that prints", line("\x01", 1, 0), trace{unparsed: 1}},
	{"a bus name is printable and cut", line("b\x01"+strings.Repeat("x", 100), 1, 0),
		trace{asked: []Address{{"b" + strings.Repeat("x", 63), 1, false, 1}}}},
}

func TestTrace(t *testing.T) {
	t.Run("the trace's addresses", func(t *testing.T) {
		for _, c := range traceCases {
			t.Run(c.name, func(t *testing.T) {
				got := readTrace(strings.NewReader(c.in))
				if !slices.Equal(got.asked, c.want.asked) || got.unparsed != c.want.unparsed || got.more || got.cut {
					t.Errorf("%+v, want %+v", got, c.want)
				}
			})
		}
		t.Run("at most 64 are kept, which go on being counted", func(t *testing.T) {
			var in strings.Builder
			for i := range maxItems + 1 {
				in.WriteString(line("b", i, 0))
			}
			got := readTrace(strings.NewReader(in.String() + line("b", 0, 0)))
			if len(got.asked) != maxItems || !got.more || got.asked[0].Count != 2 || got.cut {
				t.Errorf("%d kept, more %t, %+v", len(got.asked), got.more, got.asked)
			}
		})
		one := line("b", 1, 0)
		for name, c := range map[string]struct {
			in          string
			count, junk int
			cut         bool
		}{
			"as many lines as are read":   {strings.Repeat(one, traceLines), traceLines, 0, false},
			"a line more":                 {strings.Repeat(one, traceLines+1), traceLines, 0, true},
			"a line of all the bytes":     {strings.Repeat("y", traceBytes+1) + "\n" + one, 0, 0, true},
			"all the bytes that are read": {strings.Repeat("y", traceBytes-1) + "\n", 0, 1, false},
		} {
			t.Run(name, func(t *testing.T) {
				got := readTrace(strings.NewReader(c.in))
				n := 0
				for _, a := range got.asked {
					n += a.Count
				}
				if n != c.count || got.unparsed != c.junk || got.cut != c.cut {
					t.Errorf("%d counted, %d unparsed, cut %t", n, got.unparsed, got.cut)
				}
			})
		}
	})
}

func TestTraceReadFailed(t *testing.T) {
	got := readTrace(io.MultiReader(strings.NewReader(line("b", 1, 0)), iotest.ErrReader(errors.New("broken"))))
	if len(got.asked) != 1 || !got.cut {
		t.Errorf("%+v", got)
	}
}

func FuzzTrace(f *testing.F) {
	for _, c := range traceCases {
		f.Add(c.in)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := readTrace(strings.NewReader(in))
		n := got.unparsed
		for i, a := range got.asked {
			n += a.Count
			if a.Bus == "" || len(a.Bus) > maxName || strings.IndexFunc(a.Bus, func(r rune) bool {
				return r > unicode.MaxASCII || !unicode.IsPrint(r)
			}) >= 0 || a.Addr < 0 || a.Addr > 0xff || a.Count < 1 {
				t.Errorf("kept %+v", a)
			}
			if i > 0 && compareAsked(got.asked[i-1], a) >= 0 {
				t.Errorf("out of order or twice: %+v, %+v", got.asked[i-1], a)
			}
		}
		if len(got.asked) > maxItems || n > strings.Count(in, "\n")+1 {
			t.Errorf("%d kept, %d lines counted", len(got.asked), n)
		}
	})
}
