// SPDX-License-Identifier: BSD-3-Clause

package strictjson

import (
	"fmt"
	"reflect"
	"testing"
)

// TestPresentNamesTheFirstMiss holds which missing field a refusal names: the first in the type's order, not the
// file's, a field's own miss before the misses nested in later fields, and the first bad element of a list.
func TestPresentNamesTheFirstMiss(t *testing.T) {
	type inner struct {
		X int `json:"x"`
		Y int `json:"y,omitempty"`
	}
	type outer struct {
		A int     `json:"a"`
		N inner   `json:"n"`
		B int     `json:"b"`
		L []inner `json:"l"`
	}
	for _, c := range []struct{ data, want string }{
		{`{"n":{"x":1},"l":[]}`, "no /a"},
		{`{"l":[],"n":{"x":1}}`, "no /a"},
		{`{"n":{},"l":[]}`, "no /a"},
		{`{"a":1,"n":{},"l":[]}`, "no /n/x"},
		{`{"a":1,"n":{"y":1},"l":[]}`, "no /n/x"},
		{`{"a":1,"n":{"x":1},"b":1,"l":[{"x":1},{},{}]}`, "no /l/1/x"},
		{`{"a":1,"n":{"x":1},"b":1,"l":[{"x":1},{"x":1},{"y":2}]}`, "no /l/2/x"},
		{`{"a":1,"n":{"x":1},"b":1,"l":[{"x":1}]}`, "<nil>"},
	} {
		if got := fmt.Sprint(present([]byte(c.data), reflect.TypeFor[outer](), "")); got != c.want {
			t.Errorf("%s: %s, want %s", c.data, got, c.want)
		}
	}
}
