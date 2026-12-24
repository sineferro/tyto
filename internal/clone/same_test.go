// SPDX-License-Identifier: BSD-3-Clause

package clone_test

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"unsafe"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/clone"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// plainly is what Of must give, written with nothing kept between calls and nothing copied whole.
func plainly(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	switch v.Kind() {
	case reflect.Map:
		if !v.IsNil() {
			out.Set(reflect.MakeMap(v.Type()))
			for it := v.MapRange(); it.Next(); {
				out.SetMapIndex(plainly(it.Key()), plainly(it.Value()))
			}
		}
	case reflect.Slice:
		if !v.IsNil() {
			out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
			for i := range v.Len() {
				out.Index(i).Set(plainly(v.Index(i)))
			}
		}
	case reflect.Pointer:
		if !v.IsNil() {
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(plainly(v.Elem()))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(plainly(v.Field(i)))
			}
		}
	}
	return out
}

// filler fills values at random, nil, empty and shared maps, slices and pointers among them, unexported fields too.
type filler struct {
	*rand.Rand
	made map[reflect.Type][]reflect.Value
}

func (f filler) fill(v reflect.Value, depth int) {
	t := v.Type()
	switch v.Kind() {
	case reflect.Map, reflect.Slice, reflect.Pointer:
		old := f.made[t]
		if n := f.IntN(8); n == 0 || depth == 0 {
			return
		} else if n == 1 && len(old) > 0 {
			v.Set(old[f.IntN(len(old))])
			return
		}
		switch v.Kind() {
		case reflect.Map:
			v.Set(reflect.MakeMap(t))
			for range f.IntN(3) {
				key, elem := reflect.New(t.Key()).Elem(), reflect.New(t.Elem()).Elem()
				f.fill(key, depth-1)
				f.fill(elem, depth-1)
				v.SetMapIndex(key, elem)
			}
		case reflect.Slice:
			n := f.IntN(3)
			v.Set(reflect.MakeSlice(t, n, n+f.IntN(2)))
			for i := range n {
				f.fill(v.Index(i), depth-1)
			}
		default:
			v.Set(reflect.New(t.Elem()))
			f.fill(v.Elem(), depth-1)
		}
		f.made[t] = append(old, reflect.ValueOf(v.Interface()))
	case reflect.Struct:
		for i := range v.NumField() {
			f.fill(reflect.NewAt(t.Field(i).Type, unsafe.Pointer(v.Field(i).UnsafeAddr())).Elem(), depth)
		}
	case reflect.Array:
		for i := range v.Len() {
			f.fill(v.Index(i), depth)
		}
	case reflect.String:
		v.SetString(fmt.Sprint("s", f.IntN(100)))
	case reflect.Bool:
		v.SetBool(f.IntN(2) == 0)
	default:
		if v.CanInt() {
			v.SetInt(int64(f.IntN(100)))
		} else if v.CanUint() {
			v.SetUint(uint64(f.IntN(100)))
		}
	}
}

// places lists the maps, slices and pointers v reaches, in a fixed order, each by the number ids first gave its memory,
// a slice with its room: two values whose lists agree share the same parts, with each other and with what ids has met.
func places(v reflect.Value, ids map[unsafe.Pointer]int) []int {
	var out []int
	var walk func(v reflect.Value)
	at := func(v reflect.Value) {
		p := v.UnsafePointer()
		if _, ok := ids[p]; !ok {
			ids[p] = len(ids)
		}
		out = append(out, ids[p])
	}
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Map:
			at(v)
			keys := v.MapKeys()
			slices.SortFunc(keys, func(a, b reflect.Value) int {
				return cmp.Compare(fmt.Sprintf("%#v", a), fmt.Sprintf("%#v", b))
			})
			for _, k := range keys {
				walk(v.MapIndex(k))
			}
		case reflect.Slice:
			if out = append(out, v.Cap()); v.Cap() > 0 {
				at(v)
			}
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Pointer:
			if at(v); !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Struct:
			for i := range v.NumField() {
				walk(v.Field(i))
			}
		case reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		}
	}
	walk(v)
	return out
}

// shapes holds what the types kept today do not: an array, embedded structs, and structs with nothing to copy.
type shapes struct {
	embedded
	Embedded
	Flat     []struct{ A, B int }
	Unseen   []struct{ in []int }
	Array    [2][]int
	Structs  map[struct{ A string }]*Embedded
	Nested   [][][]string
	Pointers **int
}

type embedded struct{ S []int }

type Embedded struct {
	Next *Embedded
	M    map[string][]string
	in   map[string]*int
}

func same[T any](t *testing.T, seed uint64) {
	var v T
	f := filler{rand.New(rand.NewPCG(seed, 0)), map[reflect.Type][]reflect.Value{}}
	f.fill(reflect.ValueOf(&v).Elem(), 7)
	was := places(reflect.ValueOf(v), map[unsafe.Pointer]int{})
	want, got := plainly(reflect.ValueOf(&v).Elem()), reflect.ValueOf(clone.Of(v))
	// The original numbers its parts first, so a copy's numbers say which of them it shares.
	shares := func(c reflect.Value) []int {
		ids := map[unsafe.Pointer]int{}
		if !slices.Equal(places(reflect.ValueOf(v), ids), was) {
			t.Errorf("%T, seed %d: the value copied was changed", v, seed)
		}
		return places(c, ids)
	}
	if !reflect.DeepEqual(got.Interface(), want.Interface()) || !reflect.DeepEqual(got.Interface(), any(v)) {
		t.Errorf("%T, seed %d: the copy is not equal to its original", v, seed)
	}
	if !slices.Equal(shares(got), shares(want)) {
		t.Errorf("%T, seed %d: the copy does not share with its original just what a plain one does", v, seed)
	}
}

// FuzzOf holds a copy of each type the program copies, however it is filled, to what a plain copy of it is: equal to its
// original, nil and empty told apart, and sharing with it only what unexported fields and arrays hold.
func FuzzOf(f *testing.F) {
	for seed := range uint64(64) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		same[profile.Table](t, seed)
		same[*roost.Oracle](t, seed)
		same[struct { // what the machines read are kept in
			M     *roost.Oracle
			Shape []struct {
				Kind yaml.Kind
				N    int
			}
		}](t, seed)
		same[shapes](t, seed)
	})
}
