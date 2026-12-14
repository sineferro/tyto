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
	return copyOf(reflect.ValueOf(&v).Elem()).Interface().(T)
}

func copyOf(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(copyOf(it.Key()), copyOf(it.Value()))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(copyOf(v.Index(i)))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(copyOf(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(copyOf(v.Field(i)))
			}
		}
		return out
	}
	return v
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
