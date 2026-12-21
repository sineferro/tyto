// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"bytes"
	"strconv"
	"testing"
)

// readCpio is a reader of what writeCpio writes, as strict as a kernel's: 4-byte alignment of names and data.
func readCpio(t *testing.T, b []byte) []entry {
	t.Helper()
	var out []entry
	for {
		if len(b) < 110 || string(b[:6]) != "070701" {
			t.Fatalf("bad header at %d bytes left", len(b))
		}
		field := func(i int) int {
			v, err := strconv.ParseUint(string(b[6+8*i:14+8*i]), 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			return int(v)
		}
		mode, size, nlen := field(1), field(6), field(11)
		if field(2) != 0 || field(3) != 0 || field(5) != 0 || field(12) != 0 {
			t.Fatal("owner, time or checksum is not zero")
		}
		name := string(b[110 : 110+nlen-1])
		off := (110 + nlen + 3) &^ 3
		if name == "TRAILER!!!" {
			if len(b) != off {
				t.Fatalf("%d bytes after the trailer", len(b)-off)
			}
			return out
		}
		out = append(out, entry{name, uint32(mode), b[off : off+size]})
		b = b[(off+size+3)&^3:]
	}
}

func TestCpio(t *testing.T) {
	in := []entry{
		{"mod", modeDir, nil},
		{"init", modeFile, []byte("abc")},
		{"mod/order", modeFile, []byte("12345678")},
		{"mod/x", modeFile, nil},
	}
	var buf bytes.Buffer
	if err := writeCpio(&buf, in); err != nil {
		t.Fatal(err)
	}
	if buf.Len()%4 != 0 {
		t.Fatalf("archive is %d bytes, not a multiple of 4", buf.Len())
	}
	got := readCpio(t, buf.Bytes())
	if len(got) != len(in) {
		t.Fatalf("%d entries, want %d", len(got), len(in))
	}
	for i := range in {
		if got[i].name != in[i].name || got[i].mode != in[i].mode || !bytes.Equal(got[i].data, in[i].data) {
			t.Fatalf("entry %d: got %+v, want %+v", i, got[i], in[i])
		}
	}
	var again bytes.Buffer
	if err := writeCpio(&again, in); err != nil || !bytes.Equal(buf.Bytes(), again.Bytes()) {
		t.Fatal("the same entries gave other bytes")
	}
}
