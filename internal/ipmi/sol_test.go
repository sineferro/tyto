// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"reflect"
	"testing"
)

func TestSOL(t *testing.T) {
	t.Parallel()
	wire := []byte{3, 4, 5, 0x68, 'a', 'b'}
	want := SOL{Sequence: 3, Acked: 4, Accepted: 5, Status: SOLNACK | SOLUnavailable | SOLOverrun, Data: []byte("ab")}
	if b, err := want.MarshalBinary(); err != nil || !bytes.Equal(b, wire) {
		t.Errorf("written as %x, %v, want %x", b, err, wire)
	}
	wire[0], wire[1] = 0xf3, 0xf4 // what is reserved is no part of the numbers
	if got, err := ParseSOL(wire); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read as %+v, %v, want %+v", got, err, want)
	}
	if _, err := ParseSOL(wire[:3]); err == nil {
		t.Error("read a payload cut in its header")
	} else {
		wantKnown(t, err)
	}
	for _, p := range []SOL{{Sequence: 16}, {Acked: 16}} {
		if _, err := p.MarshalBinary(); err == nil {
			t.Errorf("wrote %+v", p)
		}
	}
}

func TestSOLSettingsValid(t *testing.T) {
	t.Parallel()
	good := SOLSettings{Level: PrivilegeUser, Accumulate: 1, Threshold: 1, Retries: MaxSOLRetries}
	for name, c := range map[string]struct {
		change func(s *SOLSettings)
		valid  bool
	}{
		"as it is":             {func(*SOLSettings) {}, true},
		"of the highest level": {func(s *SOLSettings) { s.Level = PrivilegeOEM }, true},
		"of a level over it":   {func(s *SOLSettings) { s.Level = PrivilegeOEM + 1 }, false},
		"of a level under":     {func(s *SOLSettings) { s.Level = PrivilegeCallback }, false},
		"no accumulation":      {func(s *SOLSettings) { s.Accumulate = 0 }, false},
		"no threshold":         {func(s *SOLSettings) { s.Threshold = 0 }, false},
		"too many retries":     {func(s *SOLSettings) { s.Retries++ }, false},
	} {
		s := good
		if c.change(&s); s.Valid() != c.valid {
			t.Errorf("%s: valid is %v, want %v", name, !c.valid, c.valid)
		}
	}
}

// FuzzParseSOL reads any bytes as a payload. What is read is written again as it was but for the reserved bits.
func FuzzParseSOL(f *testing.F) {
	for _, b := range [][]byte{nil, {1, 2, 3}, {1, 2, 3, 4}, {0xff, 0xff, 0xff, 0xff, 'a'}} {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := ParseSOL(b)
		if err != nil {
			wantKnown(t, err)
			return
		}
		want := bytes.Clone(b)
		want[0] &= 0x0f
		want[1] &= 0x0f
		if got, err := p.MarshalBinary(); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%x is written as %x, %v", b, got, err)
		}
	})
}
