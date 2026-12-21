// SPDX-License-Identifier: BSD-3-Clause

package ubootenv

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"slices"
	"testing"
)

// block builds a region by hand, independent of Write: the entries as given, an empty entry to end them (zero padding is one),
// zero padding to size, and the CRC of all that follows it.
func block(size int, entries ...string) []byte {
	b := make([]byte, size)
	at := 4
	for _, e := range entries {
		at += copy(b[at:], e) + 1
	}
	binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(b[4:]))
	return b
}

func vars(kv ...string) Vars {
	var v Vars
	for i := 0; i < len(kv); i += 2 {
		v = append(v, Var{kv[i], kv[i+1]})
	}
	return v
}

func TestRead(t *testing.T) {
	bad := block(32, "a=1")
	bad[10] ^= 1
	unterminated := bytes.Repeat([]byte{'x'}, 32)
	copy(unterminated[4:], "a=1\x00b=2")
	binary.LittleEndian.PutUint32(unterminated, crc32.ChecksumIEEE(unterminated[4:]))
	full := make([]byte, 4+len("a=1\x00\x00"))
	copy(full[4:], "a=1\x00")
	binary.LittleEndian.PutUint32(full, crc32.ChecksumIEEE(full[4:]))
	cases := []struct {
		name string
		in   []byte
		want Vars
		ok   bool
	}{
		{"valid", block(64, "bootcmd=run x", "a=1"), vars("bootcmd", "run x", "a", "1"), true},
		{"valid and empty", block(16), nil, true},
		{"nothing but the end", block(5), nil, true},
		{"an empty value", block(32, "a="), vars("a", ""), true},
		{"a value holding an equals sign", block(32, "a=b=c"), vars("a", "b=c"), true},
		{"the CRC does not hold", bad, nil, false},
		{"blank flash", bytes.Repeat([]byte{0xff}, 64), nil, false},
		{"no terminator", unterminated, nil, false},
		{"entries without an equals sign are skipped", block(64, "junk", "a=1", "more"), vars("a", "1"), true},
		{"a later duplicate wins and keeps the first place", block(64, "a=1", "b=2", "a=3"),
			vars("a", "3", "b", "2"), true},
		{"exactly full", full, vars("a", "1"), true},
		{"shorter than a CRC", []byte{1, 2, 3}, nil, false},
		{"nothing", nil, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := Read(c.in)
			if ok != c.ok || !slices.Equal(got, c.want) {
				t.Errorf("Read = %v, %v; want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestWrite(t *testing.T) {
	t.Run("the bytes are the CRC, the entries, the end and zero padding", func(t *testing.T) {
		got, err := Write(vars("bootcmd", "run x", "a", "1"), 64)
		if err != nil {
			t.Fatal(err)
		}
		if want := block(64, "bootcmd=run x", "a=1"); !bytes.Equal(got, want) {
			t.Errorf("Write = %x, want %x", got, want)
		}
	})
	t.Run("exactly full is written", func(t *testing.T) {
		v := vars("a", "1", "bc", "23")
		size := 4 + len("a=1\x00bc=23\x00\x00")
		got, err := Write(v, size)
		if err != nil || len(got) != size {
			t.Fatalf("Write = %d bytes, %v", len(got), err)
		}
		if back, ok := Read(got); !ok || !slices.Equal(back, v) {
			t.Errorf("read back %v, %v", back, ok)
		}
	})
	t.Run("one byte too many is ErrFull, and no bytes", func(t *testing.T) {
		got, err := Write(vars("a", "1", "bc", "23"), 4+len("a=1\x00bc=23\x00\x00")-1)
		if !errors.Is(err, ErrFull) || got != nil {
			t.Errorf("Write = %d bytes, %v", len(got), err)
		}
	})
	t.Run("a size that holds not even the end is ErrFull", func(t *testing.T) {
		if _, err := Write(nil, 4); !errors.Is(err, ErrFull) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("an empty set of variables is the CRC and zeros", func(t *testing.T) {
		got, err := Write(nil, 16)
		if err != nil || !bytes.Equal(got, block(16)) {
			t.Errorf("Write = %x, %v", got, err)
		}
	})
	t.Run("the error names no value", func(t *testing.T) {
		_, err := Write(vars("secretname", "secretvalue"), 8)
		if err == nil || bytes.Contains([]byte(err.Error()), []byte("secret")) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestMerge(t *testing.T) {
	have := vars("a", "1", "b", "2", "fw", "x")
	cases := []struct {
		name string
		want []Var
		out  Vars
	}{
		{"nothing wanted", nil, vars("a", "1", "b", "2", "fw", "x")},
		{"a value is replaced in place", []Var{{"b", "9"}}, vars("a", "1", "b", "9", "fw", "x")},
		{"a new name is appended in order", []Var{{"z", "1"}, {"y", "2"}},
			vars("a", "1", "b", "2", "fw", "x", "z", "1", "y", "2")},
		{"both at once", []Var{{"z", "1"}, {"a", "0"}}, vars("a", "0", "b", "2", "fw", "x", "z", "1")},
		{"what is already so is unchanged", []Var{{"a", "1"}, {"b", "2"}}, vars("a", "1", "b", "2", "fw", "x")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := slices.Clone(have)
			if got := Merge(in, c.want); !slices.Equal(got, c.out) {
				t.Errorf("Merge = %v, want %v", got, c.out)
			}
			if !slices.Equal(in, have) {
				t.Errorf("Merge changed what it was given: %v", in)
			}
		})
	}
	t.Run("from nothing it is what is wanted", func(t *testing.T) {
		if got := Merge(nil, []Var{{"a", "1"}}); !slices.Equal(got, vars("a", "1")) {
			t.Errorf("Merge = %v", got)
		}
	})
}

// seeds are the cases above as bytes, for the fuzz target.
func seeds() [][]byte {
	bad := block(32, "a=1")
	bad[10] ^= 1
	return [][]byte{block(64, "bootcmd=run x", "a=1"), block(16), block(64, "junk", "a=1", "a=3"), bad,
		bytes.Repeat([]byte{0xff}, 64), {1, 2, 3}, nil, block(32, "=x", "a=b=c")}
}
