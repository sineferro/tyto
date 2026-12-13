// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
)

// encoded is v as EncodeBody gives it, for a scenario that declares the roles given.
func encoded(t *testing.T, v any, roles []string, with map[string]roost.Param) (body string, settled bool, err error) {
	t.Helper()
	s := &roost.Scenario{Roles: roles}
	b, settled, err := roost.EncodeBody(v, s.Values(with, map[string]string{"system": "/redfish/v1/Systems/1", "other": "/o"}))
	return string(b), settled, err
}

// escaped is "<&>" as v1 JSON writes it, which escapes what a browser could take for markup.
const escaped = `\u00` + `3c\u00` + `26\u00` + `3e`

func TestEncodeBody(t *testing.T) {
	with := map[string]roost.Param{"n": {Scalar: roost.Number("5")}, "t": {Scalar: true}, "s": {Scalar: "<&>"},
		"l": {IsList: true, List: []string{"a", "b"}}, "empty": {IsList: true}, "z": {}}
	t.Run("a placeholder that is the whole string takes its value's own type", func(t *testing.T) {
		for _, c := range []struct{ in, want string }{
			{"{n}", `5`}, {"{t}", `true`}, {"{l}", `["a","b"]`}, {"{empty}", `[]`}, {"{z}", `null`},
			{"{system}", `"/redfish/v1/Systems/1"`}, {"{root}", `"/redfish/v1"`}, {"{s}", `"` + escaped + `"`},
		} {
			if got, settled, err := encoded(t, c.in, []string{"system"}, with); got != c.want || !settled || err != nil {
				t.Errorf("%s = %q, %v, %v; want %q", c.in, got, settled, err, c.want)
			}
		}
	})
	t.Run("a placeholder among text, a member or an element is put in as text", func(t *testing.T) {
		v := roost.Object{{Name: "a", Value: "x{n}y"}, {Name: "b", Value: []any{"{t}", roost.Number("1.50"), nil, false}},
			{Name: "c", Value: "{s}!"}}
		got, settled, err := encoded(t, v, nil, with)
		if want := `{"a":"x5y","b":[true,1.50,null,false],"c":"` + escaped + `!"}`; got != want || !settled || err != nil {
			t.Errorf("body = %q, %v, %v; want %q", got, settled, err, want)
		}
	})
	t.Run("a name the lookup does not know leaves the body unsettled, and none of it", func(t *testing.T) {
		saved := roost.Object{{Name: "k", Value: "{$saved}"}}
		for _, v := range []any{"{missing}", "a{missing}", []any{"{n}", "{other}"}, "{system}", saved} {
			if got, settled, err := encoded(t, v, nil, with); got != "" || settled || err != nil {
				t.Errorf("%v = %q, %v, %v; want it unsettled", v, got, settled, err)
			}
		}
		if _, settled, _ := encoded(t, "{system}", []string{"system"}, with); !settled {
			t.Error("a role the scenario declares is not known")
		}
	})
	t.Run("a body of 64 KiB as encoded is encoded, and one byte more is past its bound", func(t *testing.T) {
		const limit = 64 << 10
		if got, settled, err := encoded(t, strings.Repeat("a", limit-2), nil, with); len(got) != limit || !settled || err != nil {
			t.Errorf("a body of the bound = %d bytes, %v, %v", len(got), settled, err)
		}
		got, settled, err := encoded(t, strings.Repeat("a", limit-1), nil, with)
		if !errors.Is(err, roost.ErrBodyBound) || got != "" || settled {
			t.Errorf("a body past the bound = %d bytes, %v, %v", len(got), settled, err)
		}
	})
}
