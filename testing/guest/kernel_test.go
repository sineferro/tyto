// SPDX-License-Identifier: BSD-3-Clause

package guest

import (
	"encoding/binary"
	"errors"
	"testing"
)

// image makes the head of a boot image that names release at a given offset.
func image(release string, off int) []byte {
	b := make([]byte, 0x4000)
	copy(b[0x202:], "HdrS")
	binary.LittleEndian.PutUint16(b[0x20e:], uint16(off))
	copy(b[0x200+off:], release)
	return b
}

func TestKernelVersion(t *testing.T) {
	got, err := kernelVersion(image("7.3.5-arch1-1 (builder@host) #1 SMP\x00junk", 0x1d00))
	if err != nil || got != "7.3.5-arch1-1" {
		t.Fatalf("got %q, %v", got, err)
	}
	for name, b := range map[string][]byte{
		"empty":    nil,
		"no magic": make([]byte, 0x4000),
		"offset beyond": func() []byte {
			b := image("x", 0x100)
			binary.LittleEndian.PutUint16(b[0x20e:], 0x7fff)
			return b
		}(),
		"nothing at offset": image("", 0x100),
	} {
		if v, err := kernelVersion(b); !errors.Is(err, errNotKernel) {
			t.Errorf("%s: got %q, %v", name, v, err)
		}
	}
}

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		less bool
	}{
		{"7.2.11-arch1-1", "7.3.5-arch1-1", true},
		{"7.3.5-arch1-1", "7.2.11-arch1-1", false},
		{"7.9.0", "7.10.0", true},
		{"7.10.0", "7.9.0", false},
		{"7.0.0-48-generic", "7.0.0-9-generic", false},
		{"7.0.0-9-generic", "7.0.0-48-generic", true},
		{"7.3", "7.3.1", true},
		{"7.3.1", "7.3.1", false},
		{"6.1", "7.3.5-arch1-1", true},
		{"7.03.0", "7.3.1", true},
	} {
		if got := versionLess(c.a, c.b); got != c.less {
			t.Errorf("versionLess(%q, %q) = %v, want %v", c.a, c.b, got, c.less)
		}
	}
}
