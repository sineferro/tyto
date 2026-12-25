// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu"
)

func TestSlotsCheck(t *testing.T) {
	longest := "/" + strings.Repeat("a", qemu.MaxSocket-1)
	for _, c := range []struct {
		name string
		s    Slots
		ok   bool
	}{
		{"none", nil, true},
		{"the first and the last", Slots{1: "/r/a", MaxSlots: "/r/b"}, runtime.GOOS == "linux"},
		{"a slot before the first", Slots{0: "/r/a"}, false},
		{"a slot past the last", Slots{MaxSlots + 1: "/r/a"}, false},
		{"no socket", Slots{1: ""}, false},
		{"a socket by no whole path", Slots{1: "a"}, false},
		{"a path of as many characters as there may be", Slots{1: longest}, runtime.GOOS == "linux"},
		{"a path that is too long", Slots{1: longest + "a"}, false},
		{"a path that JSON cannot hold", Slots{1: "/r/\xff"}, false},
	} {
		if err := c.s.Check(); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrSettings) {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
}

func TestSlotsFor(t *testing.T) {
	s := Slots{1: "/r/%n/a%n", 2: "/r/b"}
	if got := s.For(7); len(got) != 2 || got[1] != "/r/7/a7" || got[2] != "/r/b" {
		t.Errorf("for node 7: %v", got)
	}
	if s[1] != "/r/%n/a%n" {
		t.Errorf("the settings now have %q", s[1])
	}
}
