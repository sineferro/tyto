// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"strings"
	"testing"
)

// FuzzObject holds what a machine file is made of: any body the parser accepts is written as YAML that reads back.
func FuzzObject(f *testing.F) {
	for _, s := range []string{`{"a":1}`, `{"a":{"b":[1,2.5,null,"x",true]}}`, `{}`, `[1]`, `{"a":1} x`, `{"a":1e400}`,
		strings.Repeat(`{"a":`, 100) + "1" + strings.Repeat("}", 100), `{"k":"\u0000\ud800"}`, `{"a":1,"b":{"c":1,"c":2}}`,
		"{\"a\":\"\xff\"}"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		m, ok := object(body)
		if !ok {
			return
		}
		if _, order := readBack(t, Emit(Map{{"body", m}})); len(order) == 0 {
			t.Fatal("the body reads back with no members")
		}
	})
}
