// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/arm"
	"github.com/sineferro/tyto/operator"
)

// updating is the node's firmware updates as the operator API sees them: what it was asked, and what it answers.
type updating struct {
	expects []controller.Expectation
	armed   []controller.Arming
	stalled []controller.Stalling
	cleared []int
	all     int
	err     error
	report  controller.UpdateReport
	counts  controller.UpdateCounts
}

func (u *updating) Expect(e controller.Expectation) (int, error) {
	u.expects = append(u.expects, e)
	return 5, u.err
}

func (u *updating) ClearExpect(id int) error {
	u.cleared = append(u.cleared, id)
	return u.err
}

func (u *updating) Refuse(a controller.Arming) (int, error) {
	u.armed = append(u.armed, a)
	return 6, u.err
}

func (u *updating) ClearRefuse(id int) error {
	u.cleared = append(u.cleared, id)
	return u.err
}

func (u *updating) Stall(s controller.Stalling) (int, error) {
	u.stalled = append(u.stalled, s)
	return 7, u.err
}

func (u *updating) ClearStall(id int) error {
	u.cleared = append(u.cleared, id)
	return u.err
}

func (u *updating) ClearStalls() error              { u.all++; return u.err }
func (u *updating) ClearRefuses() error             { u.all++; return u.err }
func (u *updating) ClearExpects() error             { u.all++; return u.err }
func (u *updating) Report() controller.UpdateReport { return u.report }
func (u *updating) Counts() controller.UpdateCounts { return u.counts }
func (u *updating) backend() operator.Backend {
	return operator.Backend{Updates: u, Validity: func() operator.Validity { return operator.Validity{} }}
}

const digest64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestUpdateActs(t *testing.T) {
	t.Run("T-MODEL-350", func(t *testing.T) {
		t.Run("a node no controller of which takes updates answers a conflict, and expects nothing", func(t *testing.T) {
			u := &updating{err: operator.ErrConflict}
			bareAnswer(t, "expect", send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect",
				`{"sha256":"`+digest64+`","sets":{"gpu.firmware":"v1"}}`), 409)
			bareAnswer(t, "clear", send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect/clear", `{"id":1}`), 409)
			bareAnswer(t, "clear all", send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect/clear",
				`{"all":true}`), 409)
		})
		t.Run("a request the node refuses is a bad request", func(t *testing.T) {
			u := &updating{err: errRefused}
			bareAnswer(t, "expect", send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect",
				`{"sha256":"`+digest64+`","refuse":"nowhere"}`), 400)
		})
		t.Run("the acts are in the vocabulary a scenario names", func(t *testing.T) {
			names := map[string]bool{}
			for _, a := range operator.Acts() {
				names[a.Name] = true
			}
			if !names["update-expect"] || !names["update-expect-clear"] {
				t.Errorf("acts %v, want update-expect and update-expect-clear", operator.Acts())
			}
			for body, ok := range map[string]bool{
				`{"sha256":"` + digest64 + `","sets":{"gpu.firmware":"v1"}}`:    true,
				`{"sha256":"` + digest64 + `","refuse":"bad-image"}`:            true,
				`{"sha256":"` + digest64 + `"}`:                                 false,
				`{"sha256":"` + digest64 + `","sets":{"a.b":"1"},"refuse":"x"}`: false,
				`{"sha256":"` + digest64 + `","sets":{}}`:                       false,
				`{"sha256":"` + strings.ToUpper(digest64) + `","refuse":"x"}`:   false,
				`{"sha256":"abc","refuse":"x"}`:                                 false,
				`{"sets":{"a.b":"1"}}`:                                          false,
				`{"sha256":"` + digest64 + `","refuse":"x","extra":1}`:          false,
			} {
				if err := operator.Check("update-expect", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(update-expect, %s) = %v, want ok %v", body, err, ok)
				}
			}
			for body, ok := range map[string]bool{`{"id":3}`: true, `{"all":true}`: true, `{}`: false, `{"id":0}`: false,
				`{"id":1,"all":true}`: false} {
				if err := operator.Check("update-expect-clear", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(update-expect-clear, %s) = %v, want ok %v", body, err, ok)
				}
			}
		})
	})

	t.Run("an expectation answers its id and is handed to the node whole", func(t *testing.T) {
		for _, c := range []struct {
			body string
			want controller.Expectation
		}{
			{`{"sha256":"` + digest64 + `","sets":{"gpu.firmware":"v1","bmc.image":"2"}}`,
				controller.Expectation{SHA256: digest64, Sets: map[string]string{"gpu.firmware": "v1", "bmc.image": "2"}}},
			{`{"sha256":"` + digest64 + `","refuse":"bad-image"}`, controller.Expectation{SHA256: digest64, Refuse: "bad-image"}},
		} {
			u := &updating{}
			w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect", c.body)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"id":5}` {
				t.Errorf("POST %s = %d %s, want 200 and the id", c.body, w.Code, w.Body)
			}
			if want := []controller.Expectation{c.want}; !reflect.DeepEqual(u.expects, want) {
				t.Errorf("POST %s expected %+v, want %+v", c.body, u.expects, want)
			}
		}
	})
	t.Run("a body that holds both a version and a refusal, or neither, is refused before the node is asked", func(t *testing.T) {
		for _, body := range []string{``, `[]`, `{}`, `{"sha256":"` + digest64 + `"}`,
			`{"sha256":"` + digest64 + `","sets":{"a.b":"1"},"refuse":"x"}`, `{"sha256":"` + digest64 + `","refuse":""}`} {
			u := &updating{}
			bareAnswer(t, body, send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect", body), 400)
			if len(u.expects) != 0 {
				t.Errorf("POST %s asked the node for %+v, want nothing", body, u.expects)
			}
		}
	})
	t.Run("a clear is by id or of all", func(t *testing.T) {
		u := &updating{}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect/clear", `{"id":4}`); w.Code != 204 {
			t.Errorf("clear by id = %d, want 204", w.Code)
		}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/expect/clear", `{"all":true}`); w.Code != 204 {
			t.Errorf("clear of all = %d, want 204", w.Code)
		}
		if !reflect.DeepEqual(u.cleared, []int{4}) || u.all != 1 {
			t.Errorf("the node was asked to clear %v and all %d times, want [4] and once", u.cleared, u.all)
		}
	})
	t.Run("the updates read as the ledger holds them, empty lists as lists", func(t *testing.T) {
		u := &updating{report: controller.UpdateReport{Expected: []controller.Expectation{}, Armed: []controller.ArmedRefusal{},
			Stalls: []controller.ArmedStall{}, Runs: []controller.Run{}}}
		w := send(handler(secret, u.backend()), "GET", "/admin/v1/updates", "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"expected":[],"armed":[],"stalls":[],"runs":[],"dropped":0}` {
			t.Errorf("GET updates = %d %s, want empty lists", w.Code, w.Body)
		}
		u.report = controller.UpdateReport{Expected: []controller.Expectation{{ID: 1, SHA256: digest64, Refuse: "x"}},
			Runs: []controller.Run{{ID: 2, Controller: "bmc", Target: "push", State: "refused", Phase: "verify"}}, Dropped: 3}
		w = send(handler(secret, u.backend()), "GET", "/admin/v1/updates", "")
		var got controller.UpdateReport
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Dropped != 3 || len(got.Runs) != 1 ||
			got.Runs[0].Target != "push" || got.Expected[0].Refuse != "x" {
			t.Errorf("GET updates = %d %s (%v), want what the ledger holds", w.Code, w.Body, err)
		}
	})
	t.Run("status carries the counts of updates, and none where nothing is counted", func(t *testing.T) {
		u := &updating{}
		status := func() map[string]json.RawMessage {
			w := send(handler(secret, u.backend()), "GET", "/admin/v1/status", "")
			var m map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != 200 {
				t.Fatalf("GET status = %d %s (%v)", w.Code, w.Body, err)
			}
			return m
		}
		if _, there := status()["updates"]; there {
			t.Error("status holds an updates member with nothing counted")
		}
		u.counts = controller.UpdateCounts{Refused: 2, Unmapped: 1}
		if got := string(status()["updates"]); got != `{"refused":2,"unmapped":1}` {
			t.Errorf("status updates = %s, want the counts, each left out at zero", got)
		}
	})
}

func TestRefuseActs(t *testing.T) {
	t.Run("T-MODEL-370", func(t *testing.T) {
		t.Run("a node no controller of which takes updates answers a conflict, and arms nothing", func(t *testing.T) {
			u := &updating{err: operator.ErrConflict}
			bareAnswer(t, "refuse", send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse",
				`{"form":"bad-image"}`), 409)
			bareAnswer(t, "clear", send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse/clear", `{"id":1}`), 409)
			bareAnswer(t, "clear all", send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse/clear",
				`{"all":true}`), 409)
		})
		t.Run("a form the node does not state, or an id it does not hold, is a bad request", func(t *testing.T) {
			u := &updating{err: errRefused}
			bareAnswer(t, "refuse", send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse",
				`{"form":"nowhere"}`), 400)
			bareAnswer(t, "clear", send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse/clear", `{"id":9}`), 400)
		})
		t.Run("the acts are in the vocabulary a scenario names, and check the body the route takes", func(t *testing.T) {
			names := map[string]bool{}
			for _, a := range operator.Acts() {
				names[a.Name] = true
			}
			if !names["update-refuse"] || !names["update-refuse-clear"] {
				t.Errorf("acts %v, want update-refuse and update-refuse-clear", operator.Acts())
			}
			for body, ok := range map[string]bool{
				`{"form":"bad-image"}`: true,
				`{"form":"x","controller":"bmc","component":"gpu1","count":0,"window":{"after":"1m","for":"5m"}}`: true,
				`{"form":"x","count":3}`:                true,
				`{}`:                                    false,
				`{"form":""}`:                           false,
				`{"form":"x","count":-1}`:               false,
				`{"form":"x","controller":""}`:          false,
				`{"form":"x","window":{"after":"1h"}}`:  true,
				`{"form":"x","window":{"after":"-1m"}}`: false,
				`{"form":"x","window":{"for":"soon"}}`:  false,
				`{"form":"x","extra":1}`:                false,
			} {
				if err := operator.Check("update-refuse", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(update-refuse, %s) = %v, want ok %v", body, err, ok)
				}
			}
			for body, ok := range map[string]bool{`{"id":3}`: true, `{"all":true}`: true, `{}`: false, `{"id":0}`: false,
				`{"id":1,"all":true}`: false} {
				if err := operator.Check("update-refuse-clear", []byte(body)); (err == nil) != ok {
					t.Errorf("Check(update-refuse-clear, %s) = %v, want ok %v", body, err, ok)
				}
			}
		})
	})

	t.Run("an arming answers its id and is handed to the node with the count and window read", func(t *testing.T) {
		for _, c := range []struct {
			body string
			want controller.Arming
		}{
			{`{"form":"bad-image"}`, controller.Arming{Form: "bad-image", Count: 1}},
			{`{"form":"x","controller":"bmc","component":"gpu1","count":0,"window":{"after":"1m","for":"5m"}}`,
				controller.Arming{Form: "x", Controller: "bmc", Component: "gpu1", After: time.Minute, For: 5 * time.Minute}},
			{`{"form":"x","count":7}`, controller.Arming{Form: "x", Count: 7}},
		} {
			u := &updating{}
			w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse", c.body)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"id":6}` {
				t.Errorf("POST %s = %d %s, want 200 and the id", c.body, w.Code, w.Body)
			}
			if want := []controller.Arming{c.want}; !reflect.DeepEqual(u.armed, want) {
				t.Errorf("POST %s armed %+v, want %+v", c.body, u.armed, want)
			}
		}
	})
	t.Run("a window that is not a duration is refused before the node is asked", func(t *testing.T) {
		for _, body := range []string{`{"form":"x","window":{"after":"1 minute"}}`, `{"form":"x","window":{"for":"-5s"}}`} {
			u := &updating{}
			bareAnswer(t, body, send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse", body), 400)
			if len(u.armed) != 0 {
				t.Errorf("POST %s asked the node for %+v, want nothing", body, u.armed)
			}
		}
	})
	t.Run("a clear is by id or of all", func(t *testing.T) {
		u := &updating{}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse/clear", `{"id":4}`); w.Code != 204 {
			t.Errorf("clear by id = %d, want 204", w.Code)
		}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/refuse/clear", `{"all":true}`); w.Code != 204 {
			t.Errorf("clear of all = %d, want 204", w.Code)
		}
		if !reflect.DeepEqual(u.cleared, []int{4}) || u.all != 1 {
			t.Errorf("the node was asked to clear %v and all %d times, want [4] and once", u.cleared, u.all)
		}
	})
	t.Run("the updates list what is armed", func(t *testing.T) {
		u := &updating{report: controller.UpdateReport{Expected: []controller.Expectation{}, Armed: []controller.ArmedRefusal{
			{ID: 2, Form: "x", Controller: "bmc", Count: 3, Window: &arm.Window{After: "1m0s"}, Applied: 1}},
			Stalls: []controller.ArmedStall{{ID: 3, Phase: "apply", Component: "gpu1", Applied: 2}},
			Runs:   []controller.Run{}}}
		w := send(handler(secret, u.backend()), "GET", "/admin/v1/updates", "")
		const want = `{"expected":[],"armed":[{"id":2,"form":"x","controller":"bmc","count":3,"window":{"after":"1m0s"},` +
			`"applied":1}],"stalls":[{"id":3,"phase":"apply","component":"gpu1","applied":2}],"runs":[],"dropped":0}`
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("GET updates = %d %s, want %s", w.Code, w.Body, want)
		}
	})
	t.Run("a stall answers its id and is handed to the node with its phase, count and window read", func(t *testing.T) {
		for _, c := range []struct {
			body string
			want controller.Stalling
		}{
			{`{"phase":"verify"}`, controller.Stalling{Phase: "verify", Count: 1}},
			{`{"phase":"activate","controller":"bmc","component":"gpu1","count":0,"window":{"after":"1m","for":"5m"}}`,
				controller.Stalling{Phase: "activate", Controller: "bmc", Component: "gpu1", After: time.Minute,
					For: 5 * time.Minute}},
		} {
			u := &updating{}
			w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/stall", c.body)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"id":7}` {
				t.Errorf("POST %s = %d %s, want 200 and the id", c.body, w.Code, w.Body)
			}
			if want := []controller.Stalling{c.want}; !reflect.DeepEqual(u.stalled, want) {
				t.Errorf("POST %s stalled %+v, want %+v", c.body, u.stalled, want)
			}
		}
		u := &updating{}
		for _, body := range []string{`{}`, `{"phase":"later"}`, `{"phase":"verify","count":-1}`, `{"phase":"apply","x":1}`} {
			bareAnswer(t, body, send(handler(secret, u.backend()), "POST", "/admin/v1/update/stall", body), 400)
		}
		if len(u.stalled) != 0 {
			t.Errorf("a stall not well formed asked the node for %+v, want nothing", u.stalled)
		}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/stall/clear", `{"id":4}`); w.Code != 204 {
			t.Errorf("clear by id = %d, want 204", w.Code)
		}
		if w := send(handler(secret, u.backend()), "POST", "/admin/v1/update/stall/clear", `{"all":true}`); w.Code != 204 {
			t.Errorf("clear of all = %d, want 204", w.Code)
		}
		if !reflect.DeepEqual(u.cleared, []int{4}) || u.all != 1 {
			t.Errorf("the node was asked to clear %v and all %d times, want [4] and once", u.cleared, u.all)
		}
		if err := operator.Check("update-stall", []byte(`{"phase":"apply","count":2}`)); err != nil {
			t.Errorf("Check(update-stall) = %v, want the act a scenario may name", err)
		}
	})
}
