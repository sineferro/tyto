// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func TestWalk(t *testing.T) {
	deep := func(n int) string { return strings.Repeat(`{"x":`, n-1) + "{}" + strings.Repeat("}", n-1) }
	// pointerOf is a body whose one leaf, 1, sits at a pointer of n bytes escaped, through names
	// holding ~ and / and an array index: /a~0~1b/0/ and then x's.
	pointerOf := func(n int) string { return `{"a~/b":[{"` + strings.Repeat("x", n-10) + `":1}]}` }
	for _, c := range []struct {
		name  string
		body  string
		most  int
		room  int64
		taken bool
	}{
		// {} is one value of no bytes; "a" is pointer /a (2) and text 1 (1).
		{"one member at its bytes", `{"a":1}`, 2, 3, true},
		{"one member a byte short", `{"a":1}`, 2, 2, false},
		{"one member a value short", `{"a":1}`, 1, 3, false},
		{"many small values at their bytes", `[1,1,1,1,1,1,1,1,1,1]`, 11, 30, true},
		{"names of / and ~ escaped", `{"a/b":1,"c~d":2}`, 3, 12, true},
		{"names of / and ~ a byte short", `{"a/b":1,"c~d":2}`, 3, 11, false},
		{"literals by their text", `[true,false,null]`, 4, 19, true},
		{"a number by its literal", `{"n":1.0e3}`, 2, 7, true},
		{"a number a byte short", `{"n":1.0e3}`, 2, 6, false},
		{"a string by its decoded bytes", `{"e":"A\/B"}`, 2, 5, true},
		{"a member twice counts twice", `{"a":1,"a":2}`, 3, 6, true},
		{"a member twice a value short", `{"a":1,"a":2}`, 2, 6, false},
		{"a member twice a byte short", `{"a":1,"a":2}`, 3, 5, false},
		{"a pointer of 2048 bytes", pointerOf(2048), 5, math.MaxInt64, true},
		{"a pointer of 2049 bytes", pointerOf(2049), 5, math.MaxInt64, false},
		{"64 levels", deep(64), math.MaxInt, math.MaxInt64, true},
		{"65 levels", deep(65), math.MaxInt, math.MaxInt64, false},
		{"more after the value", `{} {}`, math.MaxInt, math.MaxInt64, false},
		{"a name not UTF-8", "{\"\xff\":1}", math.MaxInt, math.MaxInt64, false},
		{"a string not UTF-8", "{\"a\":\"\xfe\"}", math.MaxInt, math.MaxInt64, false},
		{"a lone surrogate", `{"a":"\ud800"}`, math.MaxInt, math.MaxInt64, false},
		{"not JSON", `<html/>`, math.MaxInt, math.MaxInt64, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := redfish.Walk([]byte(c.body), c.most, c.room); (err == nil) != c.taken {
				t.Errorf("Walk(%.60q, %d, %d) = %v; want taken %v", c.body, c.most, c.room, err, c.taken)
			}
		})
	}
	t.Run("the top-level @odata.type, when a string", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"@odata.type":"#Sensor.v1_0_0.Sensor"}`:                        "#Sensor.v1_0_0.Sensor",
			`{"@odata.type":"#Fan.v1_0_0.Fan","@odata.type":"#Sensor.v1.S"}`: "#Sensor.v1.S",
			`{"@odata.type":5}`:                        "",
			`{"@odata.type":{"x":"#Sensor.v1.S"}}`:     "",
			`{"Inner":{"@odata.type":"#Sensor.v1.S"}}`: "",
			`["#Sensor.v1.S"]`:                         "",
		} {
			tree, err := redfish.Walk([]byte(body), math.MaxInt, math.MaxInt64)
			if err != nil {
				t.Errorf("Walk(%s) = %v", body, err)
			} else if tree.Type != want {
				t.Errorf("Walk(%s) type %q, want %q", body, tree.Type, want)
			}
		}
	})
}

func TestCompare(t *testing.T) {
	ch := func(pointer, kind string) redfish.Change { return redfish.Change{Pointer: pointer, Kind: kind} }
	val := func(pointer, was, now string) redfish.Change {
		return redfish.Change{Pointer: pointer, Kind: "value", Was: was, Now: now}
	}
	for _, c := range []struct {
		name string
		a, b string
		want []redfish.Change
	}{
		{"equal decoded strings", `{"e":"A\/B","u":"\u00e9"}`, "{\"e\":\"A/B\",\"u\":\"\u00e9\"}", nil},
		{"member order and space", `{"a":1, "b":2}`, `{"b":2,"a":1}`, nil},
		{"a member twice as given last", `{"a":1,"a":2}`, `{"a":2}`, nil},
		{"a boolean", `{"b":true}`, `{"b":false}`, []redfish.Change{val("/b", "true", "false")}},
		{"a boolean and a string", `{"b":true}`, `{"b":"true"}`, []redfish.Change{ch("/b", "type")}},
		{"null and a number", `{"b":null}`, `{"b":0}`, []redfish.Change{ch("/b", "type")}},
		{"numbers by their literal", `{"a":1.0,"b":1e2}`, `{"a":1,"b":100}`,
			[]redfish.Change{val("/a", "1.0", "1"), val("/b", "1e2", "100")}},
		{"a member gone, nothing below it", `{"a":{"x":1},"k":1}`, `{"k":1}`, []redfish.Change{ch("/a", "presence")}},
		{"a member new, nothing below it", `{}`, `{"n":[1,{"y":2}]}`, []redfish.Change{ch("/n", "presence")}},
		{"an object become an array, nothing below it", `{"o":{"x":1}}`, `{"o":[1]}`, []redfish.Change{ch("/o", "type")}},
		{"an array grown: its length alone", `{"l":[1,2]}`, `{"l":[1,2,{"z":3}]}`, []redfish.Change{ch("/l", "length")}},
		{"an array shrunk, a shared index changed", `{"l":[1,2,3]}`, `{"l":[1,9]}`,
			[]redfish.Change{ch("/l", "length"), val("/l/1", "2", "9")}},
		{"array indexes as pointers", `[[0,1],[2]]`, `[[0,5],[3]]`,
			[]redfish.Change{val("/0/1", "1", "5"), val("/1/0", "2", "3")}},
		{"names of / and ~ escaped", `{"a/b":1,"c~d":1}`, `{"a/b":2,"c~d":2}`,
			[]redfish.Change{val("/a~1b", "1", "2"), val("/c~0d", "1", "2")}},
		{"pointers by byte, not folded", `{"a":1,"B":1}`, `{"a":2,"B":2}`,
			[]redfish.Change{val("/B", "1", "2"), val("/a", "1", "2")}},
		{"the whole document", `{}`, `[]`, []redfish.Change{ch("", "type")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, errA := redfish.Walk([]byte(c.a), math.MaxInt, math.MaxInt64)
			b, errB := redfish.Walk([]byte(c.b), math.MaxInt, math.MaxInt64)
			if errA != nil || errB != nil {
				t.Fatalf("the bodies do not walk: %v, %v", errA, errB)
			}
			if got, capped := redfish.Compare(a, b, math.MaxInt); !slices.Equal(got, c.want) || capped {
				t.Errorf("Compare = %v, capped %v; want %v, not capped", got, capped, c.want)
			}
		})
	}
}
