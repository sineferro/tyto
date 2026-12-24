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

// A request's body written as null is a JSON null to send, however YAML spells it; one not written is no body.
func TestScenarioNullBody(t *testing.T) {
	const post = "{login: admin, method: POST, path: /redfish/v1"
	for _, c := range []struct {
		name, request string
		set           bool
	}{
		{"null", post + ", body: null}", true},
		{"a tilde", post + ", body: ~}", true},
		{"nothing", post + ", body: }", true},
		{"no body", post + "}", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			inSession := strings.Replace(c.request, "login: admin, ", "", 1)
			// A null list item is dropped as the file is decoded, so the steps after it move up.
			s, err := roost.ReadScenario([]byte(scHead + "steps:\n  - ~\n  - request: " + c.request +
				"\n  - session: {login: admin, requests: [~, " + inSession + "]}\n"))
			if err != nil {
				t.Fatalf("ReadScenario = %v", err)
			}
			for _, r := range []roost.Request{s.Steps[0].Session.Requests[0], s.Steps[1].Session.Requests[0]} {
				if r.Body != (roost.Doc{Set: c.set}) {
					t.Errorf("the body read as %+v, want set %v", r.Body, c.set)
				}
			}
		})
	}
	for _, c := range []struct{ name, step, why string }{
		{"on a GET", "request: {login: admin, method: GET, path: /redfish/v1, body: null}",
			"a body on a request that takes none"},
		{"on a DELETE", "session: {login: admin, requests: [{method: DELETE, path: /redfish/v1, body: null}]}",
			"a body on a request that takes none"},
		{"on a wait's read", "wait: {request: {method: GET, path: /redfish/v1, body: null}, every: 1s, polls: 1, " +
			"expect: {outcome: ok}}", "a wait's request that is not a plain read"},
		{"on a read before the steps", "request: {login: admin, method: GET, path: /redfish/v1}\nrequire:\n" +
			"  - request: {login: admin, method: GET, path: /redfish/v1, body: null, expect: {status: 200}}",
			"a body on a request that takes none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := roost.ReadScenario([]byte(scHead + "steps:\n  - " + c.step + "\n"))
			if err == nil || err.Error() != bad+c.why {
				t.Errorf("ReadScenario = %v, want %q", err, bad+c.why)
			}
		})
	}
}
