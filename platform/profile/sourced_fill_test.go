// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"fmt"
	"reflect"
	"time"
)

// filled is a Profile with every value set to something non-zero, from source from, and every map holding entries,
// but for the answer to every query, which would silence the other query rows, and an invalid form for the reports,
// which no family holds.
func filled(from From) Profile {
	var p Profile
	fill(reflect.ValueOf(&p).Elem(), from)
	p.Queries.All.V = Refusal{}
	delete(p.Bodies.Invalid, Report)
	for _, r := range p.Relays {
		delete(r.Bodies.Invalid, Report)
	}
	return p
}

func fill(v reflect.Value, from From) {
	switch t := v.Type(); {
	case t == reflect.TypeFor[From]():
		v.SetString(string(from))
	case t == reflect.TypeFor[time.Duration]():
		v.SetInt(int64(3 * time.Second))
	case t == reflect.TypeFor[Level]():
		v.Set(reflect.ValueOf(Callback)) // one that a session may have
	case t == reflect.TypeFor[[][]string]():
		v.Set(reflect.ValueOf([][]string{{"WWW-Authenticate", "Basic"}}))
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i), from)
			}
		}
	case v.Kind() == reflect.Map:
		v.Set(reflect.MakeMap(t))
		for _, k := range heldKeys(t.Key()) {
			e := reflect.New(t.Elem()).Elem()
			fill(e, from)
			v.SetMapIndex(k, e)
		}
	case v.Kind() == reflect.String:
		v.SetString("s")
	case v.Kind() == reflect.Bool:
		v.SetBool(true)
	case v.CanInt():
		v.SetInt(1)
	case v.CanUint():
		v.SetUint(1)
	case v.Kind() == reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		fill(v.Elem(), from)
	case v.Kind() == reflect.Slice:
		v.Set(reflect.MakeSlice(t, 1, 1))
		fill(v.Index(0), from)
	}
}

// heldKeys are the keys a filled map holds.
func heldKeys(t reflect.Type) []reflect.Value {
	if t.Kind() == reflect.String {
		return []reflect.Value{reflect.ValueOf("PortCollection").Convert(t), reflect.ValueOf("rly").Convert(t)}
	}
	var out []reflect.Value
	for i := 1; i <= 4; i++ {
		// An enumeration of fewer values names the rest none, which no family can key a map by.
		if k := reflect.ValueOf(i).Convert(t); fmt.Sprint(k.Interface()) != "none" {
			out = append(out, k)
		}
	}
	return out
}
