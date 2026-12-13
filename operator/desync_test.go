// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/operator"
)

// armed is one call of the operator's arm.
type armed struct {
	controller string
	arm        belief.Arm
}

// desyncing is the node's desync as the operator API sees it: what it was asked, and what it answers.
type desyncing struct {
	arms    []armed
	cleared []int
	all     int
	err     error
	reports []belief.Report
}

func (d *desyncing) Arm(c string, a belief.Arm) (int, error) {
	d.arms = append(d.arms, armed{c, a})
	return 7, d.err
}

func (d *desyncing) Clear(id int) error {
	d.cleared = append(d.cleared, id)
	return d.err
}

func (d *desyncing) ClearAll()               { d.all++ }
func (d *desyncing) Report() []belief.Report { return d.reports }
func (d *desyncing) backend() operator.Backend {
	return operator.Backend{Desync: d, Validity: func() operator.Validity { return operator.Validity{} }}
}

func TestDesyncActs(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-382", func(t *testing.T) {
		t.Run("a controller that cannot desync is a conflict, and nothing is armed", func(t *testing.T) {
			d := &desyncing{err: operator.ErrConflict}
			bareAnswer(t, "arm", send(handler(secret, d.backend()), "POST", "/admin/v1/desync/arm",
				`{"controller":"bmc","effect":"boot-order"}`), 409)
			bareAnswer(t, "clear", send(handler(secret, d.backend()), "POST", "/admin/v1/desync/clear", `{"id":1}`), 409)
		})
		t.Run("a request the node refuses is a bad request", func(t *testing.T) {
			d := &desyncing{err: errRefused}
			bareAnswer(t, "arm", send(handler(secret, d.backend()), "POST", "/admin/v1/desync/arm",
				`{"controller":"bmc","effect":"nothing"}`), 400)
		})
		t.Run("the acts are in the vocabulary a scenario names", func(t *testing.T) {
			names := map[string]bool{}
			for _, a := range operator.Acts() {
				names[a.Name] = true
			}
			if !names["desync-arm"] || !names["desync-clear"] {
				t.Errorf("acts %v, want desync-arm and desync-clear", operator.Acts())
			}
			if err := operator.Check("desync-arm",
				[]byte(`{"controller":"bmc","effect":"boot-order","count":2,"window":{"after":"1m"}}`)); err != nil {
				t.Errorf("a full arm body: %v", err)
			}
			for _, body := range []string{`{}`, `{"controller":"bmc"}`, `{"effect":"x"}`,
				`{"controller":"bmc","effect":"x","count":-1}`,
				`{"controller":"bmc","effect":"x","window":{"after":"soon"}}`, `{"controller":"bmc","effect":"x","extra":1}`} {
				if err := operator.Check("desync-arm", []byte(body)); err == nil {
					t.Errorf("Check(desync-arm, %s) = nil, want it refused", body)
				}
			}
			for body, ok := range map[string]bool{`{"id":3}`: true, `{"all":true}`: true, `{}`: false, `{"id":0}`: false,
				`{"id":1,"all":true}`: false, `{"all":false}`: false} {
				if err := operator.Check("desync-clear", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(desync-clear, %s) = %v, want ok %v", body, err, ok)
				}
			}
		})
	})

	t.Run("arming answers its id, and an absent count is one attempt", func(t *testing.T) {
		for _, c := range []struct {
			body string
			want belief.Arm
		}{
			{`{"controller":"bmc","effect":"power-on"}`, belief.Arm{Effect: "power-on", Count: 1}},
			{`{"controller":"bmc","effect":"power-on","count":0}`, belief.Arm{Effect: "power-on"}},
			{`{"controller":"bmc","effect":"power-on","count":3}`, belief.Arm{Effect: "power-on", Count: 3}},
			{`{"controller":"bmc","effect":"power-on","window":{"after":"1m","for":"2m"}}`,
				belief.Arm{Effect: "power-on", Count: 1, After: time.Minute, For: 2 * time.Minute}},
			{`{"controller":"bmc","effect":"power-on","window":{"for":"30s"}}`,
				belief.Arm{Effect: "power-on", Count: 1, For: 30 * time.Second}},
			{`{"controller":"bmc","effect":"power-on","window":{}}`, belief.Arm{Effect: "power-on", Count: 1}},
		} {
			d := &desyncing{}
			w := send(handler(secret, d.backend()), "POST", "/admin/v1/desync/arm", c.body)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"id":7}` {
				t.Errorf("POST %s = %d %s, want 200 and the id", c.body, w.Code, w.Body)
			}
			if want := []armed{{"bmc", c.want}}; !reflect.DeepEqual(d.arms, want) {
				t.Errorf("POST %s armed %+v, want %+v", c.body, d.arms, want)
			}
		}
	})
	t.Run("a body that is not an arm is refused before the node is asked", func(t *testing.T) {
		for _, body := range []string{``, `[]`, `{}`, `{"controller":"","effect":"x"}`, `{"controller":"bmc","effect":""}`,
			`{"controller":"bmc","effect":"x","count":-1}`, `{"controller":"bmc","effect":"x","count":1.5}`,
			`{"controller":"bmc","effect":"x","count":null}`, `{"controller":"bmc","effect":"x","window":{"after":"-1s"}}`,
			`{"controller":"bmc","effect":"x","window":{"for":"x"}}`, `{"controller":"bmc","effect":"x","window":{"until":"1s"}}`,
			`{"controller":"bmc","effect":"x","probability":0.5}`} {
			d := &desyncing{}
			bareAnswer(t, body, send(handler(secret, d.backend()), "POST", "/admin/v1/desync/arm", body), 400)
			if len(d.arms) != 0 {
				t.Errorf("POST %s reached the node: %+v", body, d.arms)
			}
		}
	})
	t.Run("clearing is by id or all", func(t *testing.T) {
		d := &desyncing{}
		h := handler(secret, d.backend())
		bareAnswer(t, "clear one", send(h, "POST", "/admin/v1/desync/clear", `{"id":4}`), 204)
		bareAnswer(t, "clear all", send(h, "POST", "/admin/v1/desync/clear", `{"all":true}`), 204)
		if !reflect.DeepEqual(d.cleared, []int{4}) || d.all != 1 {
			t.Errorf("cleared %v and all %d, want 4 and one all", d.cleared, d.all)
		}
		for _, body := range []string{`{}`, `{"id":0}`, `{"id":1,"all":true}`, `{"all":false}`} {
			bareAnswer(t, body, send(h, "POST", "/admin/v1/desync/clear", body), 400)
		}
		if !reflect.DeepEqual(d.cleared, []int{4}) || d.all != 1 {
			t.Errorf("a refused body reached the node: cleared %v, all %d", d.cleared, d.all)
		}
		d.err = errRefused
		bareAnswer(t, "an unknown id", send(h, "POST", "/admin/v1/desync/clear", `{"id":9}`), 400)
	})
	t.Run("a node with nothing to desync has no routes", func(t *testing.T) {
		for _, path := range []string{"/admin/v1/desync/arm", "/admin/v1/desync/clear"} {
			bareAnswer(t, path, send(handler(secret, operator.Backend{}), "POST", path, `{}`), 404)
		}
	})
	t.Run("the routes are POST alone, behind the token", func(t *testing.T) {
		d := &desyncing{}
		for _, path := range []string{"/admin/v1/desync/arm", "/admin/v1/desync/clear"} {
			bareAnswer(t, path, send(handler(secret, d.backend()), "GET", path, ""), 405)
			if w := ask(handler(secret, d.backend()), "POST", path, ""); w.Code != 401 {
				t.Errorf("POST %s without the token = %d, want 401", path, w.Code)
			}
		}
	})
}

func TestDesyncStatus(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	truth, asked := `["a","b"]`, `["b","a"]`
	report := belief.Report{Controller: "bmc",
		Armed:    []belief.Armed{{ID: 1, Effect: "boot-order", Count: 2, Window: &belief.Window{After: "1m0s"}, Applied: 1}},
		Deferred: []belief.Deferred{{ID: 2, Effect: "boot-order", Until: "dc-cycle", At: at}},
		Differs: []belief.Differ{{Key: "host.boot-order", Truth: &truth, Belief: &asked, Surface: "redfish",
			Cause: belief.Cause{ID: 1, Effect: "boot-order", Outcome: "dropped", By: "act", At: at}}},
		Refused: []belief.Refusal{{ID: 3, Effect: "boot-order", Outcome: "invalid", At: at}},
		Dropped: 1}
	t.Run("status carries the desync block, and only where a controller can desync", func(t *testing.T) {
		d := &desyncing{reports: []belief.Report{report}}
		w := send(handler(secret, d.backend()), "GET", "/admin/v1/status", "")
		var got struct {
			Desync json.RawMessage `json:"desync"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		const want = `{"controllers":[{"controller":"bmc","armed":[{"id":1,"effect":"boot-order","count":2,` +
			`"window":{"after":"1m0s"},"applied":1}],"deferred":[{"id":2,"effect":"boot-order","until":"dc-cycle",` +
			`"at":"2026-03-04T05:06:07Z"}],"differs":[{"key":"host.boot-order","truth":"[\"a\",\"b\"]",` +
			`"belief":"[\"b\",\"a\"]","surface":"redfish","cause":{"id":1,"effect":"boot-order","outcome":"dropped",` +
			`"by":"act","at":"2026-03-04T05:06:07Z"}}],"refused":[{"id":3,"effect":"boot-order","outcome":"invalid",` +
			`"at":"2026-03-04T05:06:07Z"}],"dropped":1,"overflow":0}]}`
		if string(got.Desync) != want {
			t.Errorf("desync block %s, want %s", got.Desync, want)
		}
		for name, b := range map[string]operator.Backend{"no controller can": {Validity: d.backend().Validity,
			Desync: &desyncing{}},
			"no part of the node": {Validity: d.backend().Validity}} {
			w := send(handler(secret, b), "GET", "/admin/v1/status", "")
			if strings.Contains(w.Body.String(), "desync") {
				t.Errorf("%s: status %s names desync, want the member left out", name, w.Body)
			}
		}
	})
	t.Run("a difference of no value is null", func(t *testing.T) {
		r := report
		r.Differs = []belief.Differ{{Key: "k", Surface: "redfish"}}
		d := &desyncing{reports: []belief.Report{r}}
		if w := send(handler(secret, d.backend()), "GET", "/admin/v1/status", ""); !strings.Contains(w.Body.String(),
			`"truth":null,"belief":null`) {
			t.Errorf("status %s, want null truth and belief", w.Body)
		}
	})
}
