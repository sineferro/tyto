// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"reflect"
	"testing"
)

func TestSchemaNames(t *testing.T) {
	t.Parallel()
	type unnamed struct{ X int }
	t.Run("a struct the table does not name fails the build of the API", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("a struct with no name in the table was named")
			}
		}()
		namer(reflect.TypeFor[unnamed](), "")
	})
	t.Run("a type that takes no schema of its own needs no name", func(t *testing.T) {
		for _, v := range []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[[]Mode](), reflect.TypeFor[*int]()} {
			if n := namer(v, ""); n != "" {
				t.Errorf("%v named %q", v, n)
			}
		}
		if namer(reflect.TypeFor[*Mode](), "") != "Mode" {
			t.Error("a pointer to a named struct is not named as the struct is")
		}
	})
}
