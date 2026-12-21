// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"testing"
)

func TestSchemaVersioned(t *testing.T) {
	t.Run("T-ROOST-124", func(t *testing.T) {
		t.Run("a registry's version written as a schema's is a form, and a prefix", func(t *testing.T) {
			for _, c := range []struct {
				names []string
				want  string
			}{
				{[]string{"Base.v1_4_0.GeneralError"}, "Base.v1_4_0."},
				{[]string{"Base.v1_4_0.A", "Base.v1_4_0.B"}, "Base.v1_4_0."},
				{[]string{"Base.v1_4_0.A", "Base.v1_4_1.B"}, ""},
				{[]string{"Base.v1_4.A"}, ""},
				{[]string{"Base.1_4_0.A"}, ""},
				{[]string{"Base.v1_4_0_1.A"}, ""},
			} {
				v, notes := prefixed(c.names, "codes")
				got, _ := v.(Map)
				if c.want == "" && (v != nil || len(notes) != 1) || c.want != "" && (len(got) != 2 || got[0].Val != c.want) {
					t.Errorf("%v: %v, %v, want %q", c.names, v, notes, c.want)
				}
			}
			for body, want := range map[string]string{
				`{"code":"Base.v1_4_0.GeneralError","id":"Base.v1_4_0.Unauthorized"}`: `{"code":"Base.v1_4_0.GeneralError",` +
					`"id":"Base.v1_4_0.Unauthorized"}`,
				`{"code":"Base.v1_4.GeneralError","id":"lab7.v1_4_0"}`: `{"code":"","id":""}`,
			} {
				if got, _ := formedBody([]byte(body)); got != want {
					t.Errorf("%s: %s, want %s", body, got, want)
				}
			}
		})
	})
}
