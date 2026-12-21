// SPDX-License-Identifier: BSD-3-Clause

// Package ubootenv reads and writes the boot environment that U-Boot keeps in a flash region: four bytes of CRC-32 (IEEE,
// little endian) of the rest, then each variable as name=value and a zero byte, an empty entry to end them, and zero
// padding to the region's size. Errors are fixed words; none quotes the bytes.
package ubootenv

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"slices"
	"strings"
)

// ErrFull is the refusal to write variables that do not fit the region.
var ErrFull = errors.New("ubootenv: variables do not fit")

// Var is one variable.
type Var struct{ Name, Value string }

// Vars are variables in the order they were kept, each name once.
type Vars []Var

// Read returns the variables in b, which is ok only where the CRC holds and the entries end in an empty one. An entry without
// an equals sign is skipped, and a later entry of a name replaces the value of the first, which keeps its place.
func Read(b []byte) (Vars, bool) {
	if len(b) < 5 || binary.LittleEndian.Uint32(b) != crc32.ChecksumIEEE(b[4:]) {
		return nil, false
	}
	var out Vars
	at := map[string]int{} // the place of each name in out
	rest := b[4:]
	for {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, false
		}
		if end == 0 {
			return out, true
		}
		if name, value, ok := strings.Cut(string(rest[:end]), "="); ok {
			if i, seen := at[name]; seen {
				out[i].Value = value
			} else {
				at[name] = len(out)
				out = append(out, Var{name, value})
			}
		}
		rest = rest[end+1:]
	}
}

// set puts v in its place in vs, which it may append to.
func set(vs Vars, v Var) Vars {
	if i := slices.IndexFunc(vs, func(o Var) bool { return o.Name == v.Name }); i >= 0 {
		vs[i].Value = v.Value
		return vs
	}
	return append(vs, v)
}

// Write returns exactly size bytes holding v, or ErrFull where it does not fit.
func Write(v Vars, size int) ([]byte, error) {
	need := 5
	for _, e := range v {
		need += len(e.Name) + len(e.Value) + 2
	}
	if need > size {
		return nil, ErrFull
	}
	b := make([]byte, size)
	at := 4
	for _, e := range v {
		at += copy(b[at:], e.Name+"="+e.Value) + 1
	}
	binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(b[4:]))
	return b, nil
}

// Merge returns have with each of want put in its place: a value replaced where its name is, else appended in want's order.
// It does not change have.
func Merge(have Vars, want []Var) Vars {
	out := slices.Clone(have)
	for _, w := range want {
		out = set(out, w)
	}
	return out
}
