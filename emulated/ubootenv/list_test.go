// SPDX-License-Identifier: BSD-3-Clause

package ubootenv

import (
	"bytes"
	"slices"
	"testing"
)

var lists = []struct {
	name, in string
	want     Vars // nil for a list that is refused
}{
	{"variables to the empty one that ends them", "a=1\x00bootcmd=run x=y\x00\x00", Vars{{"a", "1"}, {"bootcmd", "run x=y"}}},
	{"what follows the end is no part of it", "a=1\x00\x00b=2\x00\x00", Vars{{"a", "1"}}},
	{"a later entry of a name replaces the first", "a=1\x00b=2\x00a=3\x00\x00", Vars{{"a", "3"}, {"b", "2"}}},
	{"an empty value", "a=\x00\x00", Vars{{"a", ""}}},
	{"no empty entry within its size", "a=1\x00b=2\x00", nil},
	{"a last entry cut short", "a=1\x00b=2", nil},
	{"an entry with no equals sign", "a=1\x00bootcmd\x00\x00", nil},
	{"an entry of no name", "=1\x00\x00", nil},
	{"no entry at all", "\x00\x00a=1\x00\x00", nil},
	{"nothing", "", nil},
	{"erased flash", "\xff\xff\xff\xff", nil},
}

func TestList(t *testing.T) {
	for _, c := range lists {
		t.Run(c.name, func(t *testing.T) {
			got, ok := List([]byte(c.in))
			if ok != (c.want != nil) || !slices.Equal(got, c.want) {
				t.Errorf("List(%q) = %q, %v, want %q", c.in, got, ok, c.want)
			}
		})
	}
}

func FuzzList(f *testing.F) {
	for _, c := range lists {
		f.Add([]byte(c.in))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, ok := List(b)
		if !ok {
			return
		}
		if len(got) == 0 {
			t.Fatal("a list of no variable was read")
		}
		// What was read is a list that reads the same.
		var out bytes.Buffer
		for _, v := range got {
			out.WriteString(v.Name + "=" + v.Value + "\x00")
		}
		out.WriteByte(0)
		if again, ok := List(out.Bytes()); !ok || !slices.Equal(again, got) {
			t.Fatalf("List read %q back as %q, %v", got, again, ok)
		}
	})
}
