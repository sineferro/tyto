// SPDX-License-Identifier: BSD-3-Clause

package clone_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sineferro/tyto/internal/clone"
	"github.com/sineferro/tyto/platform/profile"
)

const family = `apiVersion: tyto/v1
kind: Family
baseline: dmtf
roles: {image: /redfish/v1/Image, system: /redfish/v1/Systems/1, chassis: /redfish/v1/Chassis/1}
key:
  image: {role: image, pointer: /Version, pattern: '^IMG-(?P<version>L[0-9]+)$'}
  model: {role: system, pointer: /Model}
  board: {role: chassis, pointer: /Model}
`

// A copy of a table of families is deeply equal to the table it copies: the comparison tells a nil map or slice
// from an empty one and compares unexported fields, and the table holds each of them.
func TestOf(t *testing.T) {
	t.Parallel()
	table, err := profile.Families(fstest.MapFS{"fam.yaml": {Data: []byte(family)}})
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Map:
			held["nil map"] = held["nil map"] || v.IsNil()
			for it := v.MapRange(); it.Next(); {
				walk(it.Value())
			}
		case reflect.Slice:
			held["nil slice"] = held["nil slice"] || v.IsNil()
			held["empty slice"] = held["empty slice"] || !v.IsNil() && v.Len() == 0
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Pointer:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Struct:
			for i := range v.NumField() {
				held["unexported"] = held["unexported"] || !v.Type().Field(i).IsExported() && !v.Field(i).IsZero()
				walk(v.Field(i))
			}
		}
	}
	walk(reflect.ValueOf(table))
	for _, shape := range []string{"nil map", "nil slice", "empty slice", "unexported"} {
		if !held[shape] {
			t.Fatalf("the families hold no %s: the comparison below cannot tell it apart", shape)
		}
	}
	if !reflect.DeepEqual(clone.Of(table), table) {
		t.Error("the copy of the families differs from the table it copies")
	}
}

// A memo keeps at most its count and its bytes, as Size measures them, letting the oldest go first, and gives each
// caller a copy of its own.
func TestMemo(t *testing.T) {
	t.Parallel()
	copies := &clone.Memo[map[string][]int]{Most: 1, Bytes: 1 << 10}
	copies.Put("a", map[string][]int{"x": {1}})
	got, _ := copies.Get("a")
	got["x"][0], got["y"] = 2, nil
	if again, _ := copies.Get("a"); !reflect.DeepEqual(again, map[string][]int{"x": {1}}) {
		t.Errorf("a value got again is %v after another caller changed its copy", again)
	}
	of := func(n int) string { return strings.Repeat("x", n-clone.Size("")) } // a string Size measures as n
	m := &clone.Memo[string]{Most: 2, Bytes: 100}
	held := func(keys ...string) []string {
		var in []string
		for _, k := range keys {
			if _, ok := m.Get(k); ok {
				in = append(in, k)
			}
		}
		return in
	}
	m.Put("a", of(40))
	m.Put("b", of(40))
	m.Put("c", of(40))
	if in := held("a", "b", "c"); !slices.Equal(in, []string{"b", "c"}) {
		t.Errorf("three values over a count of two keep %v, want the last two", in)
	}
	if kept := m.Put("d", of(70)); !kept {
		t.Error("a value within the bytes is said not kept")
	}
	if in := held("b", "c", "d"); !slices.Equal(in, []string{"d"}) {
		t.Errorf("a value that takes the bytes to 150 of 100 keeps %v, want it alone", in)
	}
	if kept := m.Put("e", of(101)); kept {
		t.Error("a value over the bytes alone is said kept")
	}
	if in := held("d", "e"); !slices.Equal(in, []string{"d"}) {
		t.Errorf("a value over the bytes alone keeps %v, want it not kept", in)
	}
	if kept := m.Put("d", of(30)); kept {
		t.Error("a value for a key already held is said kept")
	}
}

// Size counts a value's own bytes and what it reaches: a string's text, a slice's room, a map's entries at twice their
// size, and what a pointer points at, through unexported fields too.
func TestSize(t *testing.T) {
	t.Parallel()
	type inner struct{ s string }
	type outer struct {
		B []int64
		M map[int64]int64
		P *inner
	}
	v := outer{B: make([]int64, 1, 3), M: map[int64]int64{1: 2}, P: &inner{s: "abcd"}}
	want := (24 + 8 + 8) + 3*8 + 2*16 + 16 + 4
	if got := clone.Size(v); got != want {
		t.Errorf("Size = %d, want %d", got, want)
	}
}
