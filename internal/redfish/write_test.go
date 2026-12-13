// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func sets(pairs ...string) []redfish.Set {
	out := []redfish.Set{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, redfish.Set{Pointer: pairs[i], Value: []byte(pairs[i+1])})
	}
	return out
}

// nestedObject is an object nesting depth objects deep, its innermost holding one value.
func nestedObject(depth int) string {
	return strings.Repeat(`{"a":`, depth) + "1" + strings.Repeat("}", depth)
}

// wideObject is an object setting n values.
func wideObject(n int) string {
	var b strings.Builder
	b.WriteString("{")
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"p` + strconv.Itoa(i) + `":1`)
	}
	return b.String() + "}"
}

func wideSets(n int) []redfish.Set {
	out := []redfish.Set{}
	for i := range n {
		out = append(out, redfish.Set{Pointer: "/p" + strconv.Itoa(i), Value: []byte("1")})
	}
	return out
}

// sameSets says whether a and b set the same values in the same order.
func sameSets(a, b []redfish.Set) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Pointer != b[i].Pointer || string(a[i].Value) != string(b[i].Value) {
			return false
		}
	}
	return true
}

func TestSets(t *testing.T) {
	t.Run("an object's values are handed over in order, each by its pointer, as the text sent", func(t *testing.T) {
		long := strings.Repeat("k", redfish.MaxSetPointer-1)
		arrays := strings.Repeat("[", redfish.MaxSetDepth-1) + strings.Repeat("]", redfish.MaxSetDepth-1)
		for _, c := range []struct {
			body string
			want []redfish.Set
		}{
			{``, sets()},
			{`{}`, sets()},
			{" \t\r\n{\"A\":1}\n ", sets("/A", "1")},
			{`{"Boot":{"T":"Pxe","E":"Once"},"AssetTag":"x"}`,
				sets("/Boot/T", `"Pxe"`, "/Boot/E", `"Once"`, "/AssetTag", `"x"`)},
			{`{"B":"2","A":"1"}`, sets("/B", `"2"`, "/A", `"1"`)},
			{`{"BootOrder":["B1","B2"],"R":[]}`, sets("/BootOrder", `["B1","B2"]`, "/R", `[]`)},
			{`{"L":[{"x":1},{"x":2}]}`, sets("/L", `[{"x":1},{"x":2}]`)},
			{`{"Oem":{}}`, sets("/Oem", `{}`)},
			{`{"a/b":{"c~d":true}}`, sets("/a~1b/c~0d", "true")},
			{`{"\u0041":null}`, sets("/A", "null")},
			{`{"N":18446744073709551617,"F":1.50}`, sets("/N", "18446744073709551617", "/F", "1.50")},
			{`{"":0}`, sets("/", "0")},
			{`{"Attributes":{"x":"\u00e9\u0001"}}`, sets("/Attributes/x", `"\u00e9\u0001"`)},
			{`{"\ud83d\ude00":1}`, sets("/\U0001F600", "1")},
			{`{"S":"\ud83d\ude00","L":["\ud83d\ude00"]}`, sets("/S", `"\ud83d\ude00"`, "/L", `["\ud83d\ude00"]`)},
			{`{"\u00a0":1,"\u2029":2,"\u202f":3,"\u2065":4,"\u206a":5}`,
				sets("/\u00a0", "1", "/\u2029", "2", "/\u202f", "3", "/\u2065", "4", "/\u206a", "5")},
			{nestedObject(redfish.MaxSetDepth),
				sets("/"+strings.TrimSuffix(strings.Repeat("a/", redfish.MaxSetDepth), "/"), "1")},
			{wideObject(redfish.MaxSets), wideSets(redfish.MaxSets)},
			{`{"` + long + `":1}`, sets("/"+long, "1")},
			{`{"A":` + arrays + `}`, sets("/A", arrays)},
		} {
			got, ok := redfish.Sets([]byte(c.body))
			if !ok || !sameSets(got, c.want) {
				t.Errorf("Sets(%.80q) = %+v, %v; want %+v", c.body, got, ok, c.want)
			}
		}
	})
	t.Run("anything but one object within the bounds is refused", func(t *testing.T) {
		for what, body := range map[string]string{
			"only white space":                  " \n\t",
			"an array":                          `[]`,
			"a string":                          `"x"`,
			"null":                              `null`,
			"a number":                          `1`,
			"two objects":                       `{"A":1}{"B":2}`,
			"an object and more":                `{"A":1} x`,
			"an open object":                    `{"A":1`,
			"a key twice":                       `{"A":1,"A":2}`,
			"a key twice, once escaped":         `{"A":1,"\u0041":2}`,
			"one key twice, different pointers": `{"B":{"A":1},"B":{"C":2}}`,
			"a key twice in a nested array":     `{"L":[[{"y":{"x":1,"x":2}}]]}`,
			"a control character in an array's object key": `{"L":[{"a\u0001":1}]}`,
			"a key with a control character":               `{"a\u0001":1}`,
			"a key with a delete":                          `{"a\u007f":1}`,
			"a key with a lone surrogate":                  `{"\ud800":1}`,
			"a key with a reversed pair":                   `{"\ude00\ud83d":1}`,
			"a value with a lone surrogate":                `{"A":"\ud800"}`,
			"a lone surrogate in an array object's key":    `{"L":[{"\ud800":1}]}`,
			"a key with the first C1 control":              `{"a\u0080":1}`,
			"a key with the last C1 control":               `{"\u009f":1}`,
			"a key with a raw C1 control":                  "{\"a\u0085\":1}",
			"a key with a left-to-right embedding":         `{"\u202a":1}`,
			"a key with a right-to-left override":          `{"a\u202eb":1}`,
			"a key with a left-to-right isolate":           `{"\u2066":1}`,
			"a key with a pop directional isolate":         `{"\u2069":1}`,
			"bytes that are not UTF-8":                     "{\"A\":\"\xff\"}",
			"a key that is not UTF-8":                      "{\"\xc3\":1}",
			"a byte order mark":                            "\xef\xbb\xbf{\"A\":1}",
			"a trailing comma":                             `{"A":1,}`,
			"objects too deep":                             nestedObject(redfish.MaxSetDepth + 1),
			"arrays too deep": `{"A":` + strings.Repeat("[", redfish.MaxSetDepth) +
				strings.Repeat("]", redfish.MaxSetDepth) + `}`,
			"objects in arrays too deep": `{"A":` + strings.Repeat(`[{"b":`, redfish.MaxSetDepth/2) + "1" +
				strings.Repeat("}]", redfish.MaxSetDepth/2) + `}`,
			"too many values":               wideObject(redfish.MaxSets + 1),
			"a pointer too long":            `{"` + strings.Repeat("k", redfish.MaxSetPointer) + `":1}`,
			"a pointer too long by escapes": `{"` + strings.Repeat("/", redfish.MaxSetPointer/2) + `":1}`,
		} {
			if got, ok := redfish.Sets([]byte(body)); ok || got != nil {
				t.Errorf("Sets of %s = %+v, %v; want it refused", what, got, ok)
			}
		}
	})
}

func TestSettable(t *testing.T) {
	for _, c := range []struct {
		value string
		want  bool
	}{
		{`1`, true}, {`"x"`, true}, {`null`, true}, {`{}`, true}, {`{"a":[1,{"b":2}]}`, true},
		{strings.Repeat("[", redfish.MaxSetDepth-1) + strings.Repeat("]", redfish.MaxSetDepth-1), true},
		{strings.Repeat("[", redfish.MaxSetDepth) + strings.Repeat("]", redfish.MaxSetDepth), false},
		{``, false}, {`1,"w":2`, false}, {`1}{"w":2`, false}, {`{"a":1,"a":2}`, false}, {`"\ud800"`, false},
		{`{"a\u202e":1}`, false}, {"\"\xff\"", false},
	} {
		if got := redfish.Settable([]byte(c.value)); got != c.want {
			t.Errorf("Settable(%q) = %v, want %v", c.value, got, c.want)
		}
	}
}
