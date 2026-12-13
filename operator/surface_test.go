// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/operator"
)

// surfacing is the node's surfaces as the operator API sees them: what it was set to, and what it lists.
type surfacing struct {
	sets []setting
	rows []operator.Surface
	err  error
	n    *int
}

type setting struct {
	controller, surface, state string
	end                        time.Duration
}

func (s *surfacing) Set(c, surf, state string, end time.Duration) error {
	if s.n != nil {
		*s.n++
	}
	s.sets = append(s.sets, setting{c, surf, state, end})
	return s.err
}

func (s *surfacing) List() []operator.Surface { return s.rows }

func TestSurfaceActs(t *testing.T) {
	t.Parallel()
	t.Run("the surface act", func(t *testing.T) {
		const head = `{"controller":"bmc","surface":"redfish","state":`
		t.Run("a body is taken with its state and end, and refused for the end of a state that has none", func(t *testing.T) {
			for body, c := range map[string]struct {
				ok   bool
				want setting
			}{
				head + `"stuck"}`:                          {true, setting{"bmc", "redfish", "stuck", 0}},
				head + `"crashed","for":"90s"}`:            {true, setting{"bmc", "redfish", "crashed", 90 * time.Second}},
				head + `"stale","for":"24h"}`:              {true, setting{"bmc", "redfish", "stale", 24 * time.Hour}},
				head + `"up"}`:                             {true, setting{"bmc", "redfish", "up", 0}},
				head + `"restarting"}`:                     {true, setting{"bmc", "redfish", "restarting", 0}},
				head + `"up","for":"1m"}`:                  {},
				head + `"restarting","for":"1m"}`:          {},
				head + `"stuck","for":"0s"}`:               {},
				head + `"stuck","for":"-1s"}`:              {},
				head + `"stuck","for":"24h1s"}`:            {},
				head + `"stuck","for":"soon"}`:             {},
				head + `"stuck","for":null}`:               {},
				head + `"asleep"}`:                         {},
				head + `""}`:                               {},
				`{"controller":"bmc","surface":"redfish"}`: {},
				`{"surface":"redfish","state":"stuck"}`:    {},
				`{"controller":"bmc","state":"stuck"}`:     {},
				head + `"stuck","extra":1}`:                {},
			} {
				s := &surfacing{}
				h := handler(secret, operator.Backend{Surfaces: s, Validity: validity})
				w := send(h, "POST", "/admin/v1/surface/set", body)
				if (w.Code == 204) != c.ok || (c.ok && (len(s.sets) != 1 || s.sets[0] != c.want)) ||
					(!c.ok && (w.Code != 400 || len(s.sets) != 0)) {
					t.Errorf("%s = %d with sets %+v, want ok %v and %+v", body, w.Code, s.sets, c.ok, c.want)
				}
			}
		})
		t.Run("a refusal of the node is a bad request, and a conflict a conflict", func(t *testing.T) {
			bareAnswer(t, "refused", send(handler(secret, operator.Backend{Surfaces: &surfacing{err: errRefused},
				Validity: validity}), "POST", "/admin/v1/surface/set", head+`"stuck"}`), 400)
			bareAnswer(t, "conflict", send(handler(secret, operator.Backend{Surfaces: &surfacing{err: operator.ErrConflict},
				Validity: validity}), "POST", "/admin/v1/surface/set", head+`"stuck"}`), 409)
		})
		t.Run("the act is in the vocabulary a scenario names, with its members", func(t *testing.T) {
			for body, ok := range map[string]bool{
				head + `"stuck","for":"1m"}`: true, head + `"up"}`: true, head + `"up","for":"1m"}`: false,
				head + `"stuck","for":"25h"}`: false, `{"controller":"bmc","surface":"redfish"}`: false,
			} {
				if err := operator.Check("surface-set", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(surface-set, %s) = %v, want ok %v", body, err, ok)
				}
			}
		})
	})
	t.Run("the surfaces status", func(t *testing.T) {
		t.Run("status lists the surfaces the node has, and names none where it has none", func(t *testing.T) {
			until, trig := time.Date(2026, 3, 4, 6, 0, 0, 0, time.UTC), 1
			rows := []operator.Surface{{Controller: "bmc", Surface: "redfish", State: "stuck", Since: until.Add(-time.Hour),
				Until: &until, By: "trigger", Trigger: &trig}}
			w := send(handler(secret, operator.Backend{Surfaces: &surfacing{rows: rows}, Validity: validity}), "GET",
				"/admin/v1/status", "")
			var got struct{ Surfaces []operator.Surface }
			err := json.Unmarshal(w.Body.Bytes(), &got)
			if err != nil || len(got.Surfaces) != 1 || got.Surfaces[0].Trigger == nil || *got.Surfaces[0].Trigger != 1 ||
				got.Surfaces[0].By != "trigger" || !got.Surfaces[0].Until.Equal(until) {
				t.Errorf("status = %d %s (%v), want the surface listed", w.Code, w.Body.String(), err)
			}
			for name, b := range map[string]operator.Backend{"no surfaces": {Validity: validity},
				"none held": {Surfaces: &surfacing{}, Validity: validity}} {
				if w := send(handler(secret, b), "GET", "/admin/v1/status", ""); strings.Contains(w.Body.String(), "surfaces") {
					t.Errorf("status of a node with %s names surfaces: %s", name, w.Body.String())
				}
			}
		})
	})
}

func validity() operator.Validity { return operator.Validity{} }
