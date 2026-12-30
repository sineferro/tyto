// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"maps"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/unixsocket"
)

func TestSlotsCheck(t *testing.T) {
	with := func(count int, socket string) Slots {
		return Slots{1: {Socket: "/r/a", Functions: Functions{count, socket}}}
	}
	longest := "/" + strings.Repeat("a", unixsocket.MaxPath-1)
	for _, c := range []struct {
		name string
		s    Slots
		ok   bool
	}{
		{"none", nil, true},
		{"the first and the last", Slots{1: {Socket: "/r/a"}, MaxSlots: {Socket: "/r/b"}}, runtime.GOOS == "linux"},
		{"a slot before the first", Slots{0: {Socket: "/r/a"}}, false},
		{"a slot past the last", Slots{MaxSlots + 1: {Socket: "/r/a"}}, false},
		{"a part each, and none for two", Slots{1: {Socket: "/r/a", Part: "c"}, 2: {Socket: "/r/b", Part: "d"},
			3: {Socket: "/r/c"}, 4: {Socket: "/r/d"}}, runtime.GOOS == "linux"},
		{"no socket", Slots{1: {Socket: ""}}, false},
		{"a socket by no whole path", Slots{1: {Socket: "a"}}, false},
		{"a path of as many characters as there may be", Slots{1: {Socket: longest}}, runtime.GOOS == "linux"},
		{"a path that is too long", Slots{1: {Socket: longest + "a"}}, false},
		{"the number of a virtual function in the slot's own path", Slots{1: {Socket: "/r/a%f"}}, false},
		{"as many virtual functions as there may be", with(MaxFunctions-1, "/r/a.%f"), runtime.GOOS == "linux"},
		{"one virtual function more", with(MaxFunctions, "/r/a.%f"), false},
		{"as many functions in two slots as there may be", Slots{1: {Socket: "/r/a", Functions: Functions{63, "/r/a.%f"}},
			2: {Socket: "/r/b", Functions: Functions{63, "/r/b.%f"}}}, runtime.GOOS == "linux"},
		{"one function more in two slots", Slots{1: {Socket: "/r/a", Functions: Functions{63, "/r/a.%f"}},
			2: {Socket: "/r/b", Functions: Functions{64, "/r/b.%f"}}}, false},
		{"no virtual function, with a socket", with(0, "/r/a.%f"), false},
		{"fewer than no virtual functions", with(-1, "/r/a.%f"), false},
		{"one virtual function at a path without its number", with(1, "/r/b"), runtime.GOOS == "linux"},
		{"two virtual functions at a path without their numbers", with(2, "/r/b"), false},
		{"virtual functions without a socket", with(1, ""), false},
		{"virtual functions by no whole path", with(2, "a%f"), false},
		{"virtual functions at a path that JSON cannot hold", with(2, "/r/\xff%f"), false},
		{"a path that the last virtual function's number fills", with(10, longest[:len(longest)-2]+"%f"),
			runtime.GOOS == "linux"},
		{"a path that the last virtual function's number makes too long", with(10, longest[:len(longest)-1]+"%f"), false},
		{"a path that a node's number of two digits makes too long", Slots{1: {Socket: longest[:len(longest)-1] + "%n"}}, false},
		{"a path that JSON cannot hold", Slots{1: {Socket: "/r/\xff"}}, false},
		{"a control socket of a part", Slots{1: {Socket: "/r/a", Part: "c", Control: longest}}, runtime.GOOS == "linux"},
		{"a control socket of no part", Slots{1: {Socket: "/r/a", Control: "/r/b"}}, false},
		{"a control socket by no whole path", Slots{1: {Socket: "/r/a", Part: "c", Control: "b"}}, false},
		{"a control socket whose path a node's number makes too long", Slots{1: {Socket: "/r/a", Part: "c",
			Control: longest[:len(longest)-1] + "%n"}}, false},
		{"the number of a virtual function in the path of a control socket", Slots{1: {Socket: "/r/a", Part: "c",
			Control: "/r/b%f"}}, false},
	} {
		if err := c.s.Check(); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrSettings) {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
}

// Slots may have one part, of which one has a control socket: a second is told with the first.
func TestSlotsOfOnePart(t *testing.T) {
	s := Slots{5: {Socket: "/r/a", Part: "c"}, 3: {Socket: "/r/b", Part: "c", Control: "/r/d"}, 8: {Socket: "/r/c", Part: "c"},
		1: {Socket: "/r/e", Part: "e", Control: "/r/f"}}
	if err := s.Check(); (err == nil) != (runtime.GOOS == "linux") {
		t.Errorf("one control socket: Check = %v", err)
	}
	s[5] = Slot{Socket: "/r/a", Part: "c", Control: "/r/g"}
	err := s.Check()
	part, ok := errors.AsType[*PartError](err)
	if runtime.GOOS == "linux" && (!ok || *part != PartError{"c", 3, 5} || !errors.Is(err, ErrSettings)) {
		t.Errorf("Check = %v", err)
	}
}

func TestSlotsFor(t *testing.T) {
	s := Slots{1: {Socket: "/r/%n/a%n", Control: "/r/c%n"}, 2: {Socket: "/r/b", Functions: Functions{2, "/r/%n/b%f"}}}
	if got := s.For(7); !maps.Equal(got, Slots{1: {Socket: "/r/7/a7", Control: "/r/c7"},
		2: {Socket: "/r/b", Functions: Functions{2, "/r/7/b%f"}}}) {
		t.Errorf("for node 7: %v", got)
	}
	if s[1].Socket != "/r/%n/a%n" {
		t.Errorf("the settings now have %q", s[1].Socket)
	}
}

// Each virtual function past the physical one at 0.0 is at the place of its number on the one bus.
func TestFunctionAddress(t *testing.T) {
	for n, want := range map[int]string{0: "0x0.0", 1: "0x0.1", 7: "0x0.7", 8: "0x1.0", 9: "0x1.1", MaxFunctions - 1: "0xf.7"} {
		if got := functionAddress(n); got != want {
			t.Errorf("function %d is at %s, want %s", n, got, want)
		}
	}
}

func TestSlotWithout(t *testing.T) {
	for _, c := range []struct {
		absent []int
		want   string
	}{
		{[]int{0}, "slot 1 with no program at its socket"},
		{[]int{9}, "slot 1 with no program at the socket of its virtual function 9"},
		{[]int{2, 5, 16}, "slot 1 with no program at the sockets of 3 of its 16 virtual functions: 2, 5, 16"},
		{[]int{13, 14, 15, 16}, "slot 1 with no program at the sockets of 4 of its 16 virtual functions: 13, 14, 15 and 1 more"},
	} {
		if got := slotWithout(1, 16, c.absent); got != c.want {
			t.Errorf("without %v: %q, want %q", c.absent, got, c.want)
		}
	}
}

// Of the line that the program has for each virtual function past the seventh the first few are kept, which leaves room for the
// reason that it ends for, none of what it has for each connection of the guest that nobody takes, and every other line, the last
// one also where it is not ended.
func TestFewWarnings(t *testing.T) {
	var out strings.Builder
	w := &fewWarnings{to: &out}
	want := ""
	say := func(line string, kept bool) {
		t.Helper()
		for _, part := range []string{line[:12], line[12:]} {
			if n, err := w.Write([]byte(part)); n != len(part) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		if kept {
			want += line
		}
	}
	for i := range maxWarnings + 2 {
		say("program: warning: "+strconv.Itoa(i)+" is not valid for it\n", i < maxWarnings)
		_, _ = w.Write([]byte("\n")) // which is a part of the warning
		say("program: warning: of another kind\n\n", true)
		say("program: Slirp: open_unix(): Connection refused\n", false)
	}
	say("program: the reason", true)
	w.flush()
	w.flush()
	if out.String() != want {
		t.Errorf("kept %q, want %q", out.String(), want)
	}
}
