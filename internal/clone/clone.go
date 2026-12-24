// SPDX-License-Identifier: BSD-3-Clause

// Package clone copies a value deeply, which no standard function does.
package clone

import (
	"reflect"
	"sync"
)

// Of is v with every map, slice and pointer in its exported fields copied: a value read once and kept goes to many
// callers, and none may see another's edits. Unexported fields stay shared, and nothing outside a type's package can
// edit them. Arrays and interfaces are shared too: no value kept holds one.
func Of[T any](v T) T {
	own(reflect.ValueOf(&v).Elem())
	return v
}

// own gives v, a copy that shares everything it reaches, its own of what its exported fields reach.
func own(v reflect.Value) {
	if v.Kind() == reflect.Struct {
		for _, i := range deep(v.Type()) {
			own(v.Field(i))
		}
		return
	}
	if flat(v.Type()) || v.IsNil() {
		return
	}
	switch v.Kind() {
	case reflect.Map:
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		for it := v.MapRange(); it.Next(); {
			key.SetIterKey(it)
			elem.SetIterValue(it)
			own(key)
			own(elem)
			out.SetMapIndex(key, elem)
		}
		v.Set(out)
	case reflect.Slice:
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(out, v)
		if !flat(v.Type().Elem()) {
			for i := range out.Len() {
				own(out.Index(i))
			}
		}
		v.Set(out)
	case reflect.Pointer:
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(v.Elem())
		own(out.Elem())
		v.Set(out)
	}
}

// flat says whether a copy of a value of type t shares nothing that Of copies.
func flat(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Map, reflect.Slice, reflect.Pointer:
		return false
	case reflect.Struct:
		return len(deep(t)) == 0
	}
	return true
}

// deeps holds what deep answered for each struct type: asking reflect for a type's fields costs more than copying them.
var deeps sync.Map

// deep is the exported fields of the struct type t that are not flat.
func deep(t reflect.Type) []int {
	if is, ok := deeps.Load(t); ok {
		return is.([]int)
	}
	var is []int
	for i := range t.NumField() {
		if f := t.Field(i); f.IsExported() && !flat(f.Type) {
			is = append(is, i)
		}
	}
	deeps.Store(t, is)
	return is
}

// Memo keeps values by key, within Most of them and Bytes of memory as Size measures them, the oldest let go first;
// each caller gets a copy of its own.
type Memo[T any] struct {
	Most, Bytes int

	mu    sync.Mutex
	held  map[string]held[T]
	order []string
	size  int
}

type held[T any] struct {
	v    T
	size int
}

// Get is a copy of the value kept for key, if one is.
func (m *Memo[T]) Get(key string) (T, bool) {
	m.mu.Lock()
	h, ok := m.held[key]
	m.mu.Unlock()
	if !ok {
		var zero T
		return zero, false
	}
	return Of(h.v), true
}

// Put keeps v for key, and says whether it did: not when v alone is over the bytes, or key already has a value. A caller
// whose v was kept gives it up and must not change it after; one whose v was not keeps it.
func (m *Memo[T]) Put(key string, v T) bool {
	size := Size(v)
	if size > m.Bytes {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.held[key]; ok {
		return false
	}
	if m.held == nil {
		m.held = map[string]held[T]{}
	}
	m.held[key] = held[T]{v, size}
	m.order = append(m.order, key)
	for m.size += size; len(m.order) > m.Most || m.size > m.Bytes; m.order = m.order[1:] {
		m.size -= m.held[m.order[0]].size
		delete(m.held, m.order[0])
	}
	return true
}

// Size is about the bytes of memory v holds: its own, and those of everything it reaches, a map's at twice its
// entries'. Memory two parts of v share is counted for each.
func Size[T any](v T) int {
	x := reflect.ValueOf(&v).Elem()
	return int(x.Type().Size()) + reached(x)
}

// reached is the bytes v reaches beyond its own.
func reached(v reflect.Value) int {
	n := 0
	switch v.Kind() {
	case reflect.String:
		n = v.Len()
	case reflect.Map:
		if v.IsNil() {
			return 0
		}
		n = 2 * v.Len() * int(v.Type().Key().Size()+v.Type().Elem().Size())
		for it := v.MapRange(); it.Next(); {
			n += reached(it.Key()) + reached(it.Value())
		}
	case reflect.Slice:
		n = v.Cap() * int(v.Type().Elem().Size())
		for i := range v.Len() {
			n += reached(v.Index(i))
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			n = int(v.Elem().Type().Size()) + reached(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			n += reached(v.Field(i))
		}
	case reflect.Array:
		for i := range v.Len() {
			n += reached(v.Index(i))
		}
	}
	return n
}
