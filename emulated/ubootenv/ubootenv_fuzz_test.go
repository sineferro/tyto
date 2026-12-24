// SPDX-License-Identifier: BSD-3-Clause

package ubootenv

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"slices"
	"testing"
)

// Whatever Read accepts, Write puts back as bytes that read the same; and Read never panics.
func FuzzEnvironment(f *testing.F) {
	for _, s := range seeds() {
		f.Add(s)
		// The same with a right CRC, so that the fuzzer starts from regions that are accepted.
		if len(s) >= 4 {
			b := bytes.Clone(s)
			binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(b[4:]))
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 4 {
			c := bytes.Clone(b)
			binary.LittleEndian.PutUint32(c, crc32.ChecksumIEEE(c[4:]))
			check(t, c)
		}
		check(t, b)
	})
}

func check(t *testing.T, b []byte) {
	t.Helper()
	v, ok := Read(b)
	if !ok {
		return
	}
	out, err := Write(v, len(b))
	if err != nil {
		t.Fatalf("Write of what Read accepted: %v", err)
	}
	if len(out) != len(b) {
		t.Fatalf("Write gave %d bytes for size %d", len(out), len(b))
	}
	if back, ok := Read(out); !ok || !slices.Equal(back, v) {
		t.Fatalf("read back %v, %v; want %v", back, ok, v)
	}
}
