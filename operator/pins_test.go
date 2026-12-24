// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/operator"
)

// pinDesk is a Backend that keeps the pins and targets it is handed, and refuses them while refuse is set.
type pinDesk struct {
	pins    []pins.Pin
	cleared []pins.Target
	refuse  bool
}

func (d *pinDesk) backend() operator.Backend {
	return operator.Backend{
		Pin: func(p pins.Pin) error {
			if d.refuse {
				return errRefused
			}
			d.pins = append(d.pins, p)
			return nil
		},
		Unpin: func(t pins.Target) error {
			if d.refuse {
				return errRefused
			}
			d.cleared = append(d.cleared, t)
			return nil
		},
	}
}

func TestPinsAPI(t *testing.T) {
	t.Parallel()
	t.Run("a pin is handed to the node with its target and value, and a clear with its target", func(t *testing.T) {
		d := &pinDesk{}
		h := handler(secret, d.backend())
		w := send(h, "POST", "/admin/v1/pins/set",
			`{"controller":"satellite","path":"/redfish/v1/r","metricProperty":"/p#/a","metricId":"T","value": "4 0"}`)
		want := pins.Pin{Target: pins.Target{Controller: "satellite", Path: "/redfish/v1/r", MetricProperty: "/p#/a",
			MetricID: "T"}, Value: json.RawMessage(`"4 0"`)}
		if w.Code != 204 || len(d.pins) != 1 || d.pins[0].Target != want.Target || string(d.pins[0].Value) != `"4 0"` {
			t.Errorf("set = %d with %+v, want 204 and %+v", w.Code, d.pins, want)
		}
		w = send(h, "POST", "/admin/v1/pins/clear", `{"controller":"bmc","path":"/redfish/v1/s","pointer":"/A~1b"}`)
		if wantT := (pins.Target{Controller: "bmc", Path: "/redfish/v1/s", Pointer: "/A~1b"}); w.Code != 204 ||
			len(d.cleared) != 1 || d.cleared[0] != wantT {
			t.Errorf("clear = %d with %+v, want 204 and %+v", w.Code, d.cleared, wantT)
		}
	})
	t.Run("a pin's value is handed on as it was written, for the node to keep", func(t *testing.T) {
		for _, v := range []string{`40.50`, `{ "a" : [ 1 ] }`, `"\u0041"`, `1e3`} {
			d := &pinDesk{}
			body := `{"controller":"bmc","path":"/r","pointer":"/A","value":` + v + `}`
			if w := send(handler(secret, d.backend()), "POST", "/admin/v1/pins/set", body); w.Code != 204 ||
				len(d.pins) != 1 || string(d.pins[0].Value) != v {
				t.Errorf("a pin of %s = %d, handed %+v, want 204 and the value as written", v, w.Code, d.pins)
			}
		}
	})
	t.Run("a malformed body, or one the node refuses, is a 400 and the node keeps nothing", func(t *testing.T) {
		// What each body must be is the parsers' table; here one refused body per route.
		for _, c := range []struct{ path, body string }{
			{"/admin/v1/pins/set", `{"controller":"bmc","path":"/r","pointer":"/A","value":1,"at":"2026-01-01T00:00:00Z"}`},
			{"/admin/v1/pins/clear", `{"controller":"bmc","path":"/r","pointer":"/A","value":1}`},
		} {
			d := &pinDesk{}
			if w := send(handler(secret, d.backend()), "POST", c.path, c.body); w.Code != 400 || len(d.pins) != 0 ||
				len(d.cleared) != 0 {
				t.Errorf("POST %s %s = %d, %d pins, %d clears; want 400 and none", c.path, c.body, w.Code, len(d.pins),
					len(d.cleared))
			}
		}
		full := handler(secret, operator.Backend{Pin: func(pins.Pin) error {
			return fmt.Errorf("the node: %w", operator.ErrConflict)
		}})
		const fits = `{"controller":"bmc","path":"/r","pointer":"/A","value":1}`
		if w := send(full, "POST", "/admin/v1/pins/set", fits); w.Code != 409 {
			t.Errorf("a pin the table has no room for = %d, want 409", w.Code)
		}
		d := &pinDesk{refuse: true}
		h := handler(secret, d.backend())
		for path, body := range map[string]string{
			"/admin/v1/pins/set":   `{"controller":"bmc","path":"/r","pointer":"/A","value":1}`,
			"/admin/v1/pins/clear": `{"controller":"bmc","path":"/r","pointer":"/A"}`,
		} {
			if w := send(h, "POST", path, body); w.Code != 400 {
				t.Errorf("POST %s refused by the node = %d, want 400", path, w.Code)
			}
			if w := send(h, "GET", path, ""); w.Code != 405 {
				t.Errorf("GET %s = %d, want 405", path, w.Code)
			}
		}
	})
	t.Run("status lists every pin, and the log marks each answer a pin touched", func(t *testing.T) {
		at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		h := handler(secret, operator.Backend{
			Validity: func() operator.Validity {
				return operator.Validity{Mode: operator.Mode{Run: "R-replay"}, Pins: []pins.Pin{
					{Target: pins.Target{Controller: "bmc", Path: "/s", Pointer: "/A"}, Value: json.RawMessage(`"Lit"`),
						At: at},
					{Target: pins.Target{Controller: "satellite", Path: "/r", MetricProperty: "/p#/a", MetricID: "T"},
						Value: json.RawMessage(`40`), At: at.Add(time.Second)}}}
			},
			Requests: func() ([]controller.LogEntry, error) {
				return []controller.LogEntry{{Method: "GET", Path: "/s", Auth: "basic", Status: 200, At: at, Done: at,
					Pinned: true}, {Method: "GET", Path: "/t", Auth: "basic", Status: 200, At: at, Done: at}}, nil
			},
		})
		var got struct {
			Block map[string]json.RawMessage `json:"runValidity"`
		}
		if err := json.Unmarshal(send(h, "GET", "/admin/v1/status", "").Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		const pins = `[{"controller":"bmc","path":"/s","pointer":"/A","value":"Lit","at":"2026-03-04T05:06:07Z"},` +
			`{"controller":"satellite","path":"/r","metricProperty":"/p#/a","metricId":"T","value":40,` +
			`"at":"2026-03-04T05:06:08Z"}]`
		if string(got.Block["pins"]) != pins {
			t.Errorf("pins %s, want %s", got.Block["pins"], pins)
		}
		const log = `[{"method":"GET","path":"/s","query":"","auth":"basic","status":200,"at":"2026-03-04T05:06:07Z",` +
			`"done":"2026-03-04T05:06:07Z","pinned":true},{"method":"GET","path":"/t","query":"","auth":"basic",` +
			`"status":200,"at":"2026-03-04T05:06:07Z","done":"2026-03-04T05:06:07Z"}]`
		if w := send(h, "GET", "/admin/v1/requests", ""); strings.TrimSpace(w.Body.String()) != log {
			t.Errorf("requests %s, want %s", w.Body.String(), log)
		}
	})
}
