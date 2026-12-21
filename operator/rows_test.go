// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

var advanceCases = []struct {
	body string
	want time.Duration
	ok   bool
}{
	{`{"by":"90s"}`, 90 * time.Second, true},
	{` {"by" : "1h2m3.5s"} `, time.Hour + 2*time.Minute + 3500*time.Millisecond, true},
	{`{"by":"1ns"}`, time.Nanosecond, true},
	{`{"by":"24h"}`, 24 * time.Hour, true},
	{`{"by":"24h0m0.000000001s"}`, 0, false},
	{`{"by":"720h"}`, 0, false},
	{"", 0, false},
	{`{}`, 0, false},
	{`{"by":""}`, 0, false},
	{`{"by":"0s"}`, 0, false},
	{`{"by":"-1s"}`, 0, false},
	{`{"by":90}`, 0, false},
	{`{"by":"90"}`, 0, false},
	{`{"by":"9999999999h"}`, 0, false},
	{`{"by":"90s","x":1}`, 0, false},
	{`{"by":"90s","by":"90s"}`, 0, false},
	{`{"By":"90s"}`, 0, false},
	{"{\"by\":\"9\xff0s\"}", 0, false},
	{`{"by":"90s"}{}`, 0, false},
	{`{"by":"90s"}` + strings.Repeat(" ", 4<<10), 0, false},
	{`null`, 0, false},
}

var scaleCases = []struct {
	body string
	want float64
	ok   bool
}{
	{`{"scale":10}`, 10, true},
	{`{"scale":0.25}`, 0.25, true},
	{`{"scale":1}`, 1, true},
	{`{"scale":0}`, 0, false},
	{`{"scale":-2}`, 0, false},
	{`{"scale":"2"}`, 0, false},
	{`{"scale":1e999}`, 0, false},
	{`{"scale":null}`, 0, false},
	{`{}`, 0, false},
	{`[2]`, 0, false},
	{`{"scale":2,"x":1}`, 0, false},
	{`{"scale":2,"scale":2}`, 0, false},
	{`{"Scale":2}`, 0, false},
	{`{"scale":2} 3`, 0, false},
}

var timeoutCases = []struct {
	body string
	want time.Duration
	ok   bool
}{
	{`{"seconds":45}`, 45 * time.Second, true},
	{`{"seconds":86400}`, 86400 * time.Second, true},
	{`{"seconds":0}`, 0, false},
	{`{"seconds":-5}`, 0, false},
	{`{"seconds":1.5}`, 0, false},
	{`{"seconds":"45"}`, 0, false},
	{`{"seconds":9223372037}`, 0, false},
	{`{"seconds":45,"x":1}`, 0, false},
	{`{"seconds":45,"seconds":45}`, 0, false},
	{`{"Seconds":45}`, 0, false},
	{`{"seconds":null}`, 0, false},
	{`{"seconds":45}{}`, 0, false},
	{``, 0, false},
}

var faultCases = []struct {
	body string
	want fault.Fault
	ok   bool
}{
	{`{"kind":"reset"}`, https.Fault{Kind: https.Reset, Rule: fault.Rule{Probability: 1}}, true},
	{`{"kind":"tls","method":"GET","path":"/redfish/v1/*","probability":0.25,"count":3,` +
		`"window":{"after":"10s","for":"1m"}}`,
		https.Fault{Kind: https.TLS, Method: "GET", Path: "/redfish/v1/*", Rule: fault.Rule{Probability: 0.25, Count: 3,
			After: 10 * time.Second, For: time.Minute}}, true},
	{`{"kind":"latency","delay":"1.5s"}`, https.Fault{Kind: https.Latency, Rule: fault.Rule{Probability: 1},
		Delay: 1500 * time.Millisecond},
		true},
	{`{"kind":"status","status":503}`, https.Fault{Kind: https.Status, Rule: fault.Rule{Probability: 1}, Code: 503,
		Body: https.ErrorBody}, true},
	{`{"kind":"status","status":429,"retryAfter":"5","body":"empty"}`, https.Fault{Kind: https.Status,
		Rule: fault.Rule{Probability: 1}, Code: 429, RetryAfter: "5", Body: https.EmptyBody}, true},
	{`{"kind":"status","status":503,"body":"given","given":"{\"a\":1}"}`, https.Fault{Kind: https.Status,
		Rule: fault.Rule{Probability: 1}, Code: 503, Body: https.GivenBody, Given: []byte(`{"a":1}`)}, true},
	{`{"kind":"truncate","bytes":7}`, https.Fault{Kind: https.Truncate, Rule: fault.Rule{Probability: 1}, Bytes: 7}, true},
	{`{"kind":"truncate"}`, https.Fault{Kind: https.Truncate, Rule: fault.Rule{Probability: 1}}, true},
	{`{"kind":"hang"}`, https.Fault{Kind: https.Hang, Rule: fault.Rule{Probability: 1}, Bytes: -1}, true},
	{`{"kind":"hang","bytes":0}`, https.Fault{Kind: https.Hang, Rule: fault.Rule{Probability: 1}}, true},
	{`{"kind":"expire","window":{"for":"30s"}}`, https.Fault{Kind: https.Expire, Rule: fault.Rule{Probability: 1,
		For: 30 * time.Second}},
		true},
	{`{"kind":"stale-etag","path":"/redfish/v1/Systems/1"}`, https.Fault{Kind: https.StaleETag,
		Rule: fault.Rule{Probability: 1}, Path: "/redfish/v1/Systems/1"}, true},
	{`{"kind":"ipmi-latency","netFn":6,"command":1,"delay":"2s","count":3,"probability":0.5,` +
		`"window":{"after":"10s","for":"1m"}}`,
		ipmi.Fault{Kind: ipmi.FaultLatency, NetFn: new(uint8(6)), Command: new(uint8(1)), Rule: fault.Rule{Probability: 0.5,
			Count: 3, After: 10 * time.Second, For: time.Minute}, Delay: 2 * time.Second}, true},
	{`{"kind":"ipmi-drop","netFn":0}`, ipmi.Fault{Kind: ipmi.FaultDrop, NetFn: new(uint8), Rule: fault.Rule{Probability: 1}},
		true},
	{`{"kind":"ipmi-code","code":192}`, ipmi.Fault{Kind: ipmi.FaultCode, Rule: fault.Rule{Probability: 1}, Code: 0xc0}, true},
	{`{"kind":"ipmi-truncate","bytes":2}`, ipmi.Fault{Kind: ipmi.FaultTruncate, Rule: fault.Rule{Probability: 1}, Bytes: 2},
		true},
	{`{"kind":"ipmi-truncate"}`, ipmi.Fault{Kind: ipmi.FaultTruncate, Rule: fault.Rule{Probability: 1}}, true},
	{`{"kind":"ipmi-expire"}`, ipmi.Fault{Kind: ipmi.FaultExpire, Rule: fault.Rule{Probability: 1}}, true},
	{"", https.Fault{}, false},
	{`{}`, https.Fault{}, false},
	{`null`, https.Fault{}, false},
	{`[]`, https.Fault{}, false},
	{`{"kind":"melt"}`, https.Fault{}, false},
	{`{"kind":"reset","x":1}`, https.Fault{}, false},
	{`{"kind":"reset"}{}`, https.Fault{}, false},
	{`{"kind":"reset"} x`, https.Fault{}, false},
	{`{"kind":"reset","kind":"tls"}`, https.Fault{}, false},
	{`{"kind":"reset","probability":0}`, https.Fault{}, false},
	{`{"kind":"reset","probability":"1"}`, https.Fault{}, false},
	{`{"kind":"reset","count":-1}`, https.Fault{}, false},
	{`{"kind":"reset","count":1.5}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"after":"soon"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"after":"-1s"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"until":"1s"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"After":"1s"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"FOR":"1s"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"after":"1s","after":"2s"}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{"after":1}}`, https.Fault{}, false},
	{`{"kind":"reset","window":{},"window":{}}`, https.Fault{}, false},
	{`{"kind":"reset","window":null}`, https.Fault{}, false},
	{"{\"kind\":\"status\",\"status\":503,\"body\":\"given\",\"given\":\"\xff\"}", https.Fault{}, false},
	{`{"kind":"reset","window":[]}`, https.Fault{}, false},
	{`{"kind":"reset","window":{}}`, https.Fault{Kind: https.Reset, Rule: fault.Rule{Probability: 1}}, true},
	{`{"kind":"reset","Kind":"tls"}`, https.Fault{}, false},
	{`{"kind":"reset","delay":"1s"}`, https.Fault{}, false},
	{`{"kind":"reset","status":503}`, https.Fault{}, false},
	{`{"kind":"reset","bytes":1}`, https.Fault{}, false},
	{`{"kind":"reset","bytes":0}`, https.Fault{}, false},
	{`{"kind":"reset","body":""}`, https.Fault{}, false},
	{`{"kind":"latency","delay":"1s","retryAfter":""}`, https.Fault{}, false},
	{`{"kind":"reset","body":"empty"}`, https.Fault{}, false},
	{`{"kind":"latency"}`, https.Fault{}, false},
	{`{"kind":"latency","delay":"0s"}`, https.Fault{}, false},
	{`{"kind":"latency","delay":5}`, https.Fault{}, false},
	{`{"kind":"status"}`, https.Fault{}, false},
	{`{"kind":"status","status":503,"body":"given"}`, https.Fault{}, false},
	{`{"kind":"status","status":503,"given":"x"}`, https.Fault{}, false},
	{`{"kind":"status","status":503,"retryAfter":"later"}`, https.Fault{}, false},
	{`{"kind":"status","status":503,"retryAfter":5}`, https.Fault{}, false},
	{`{"kind":"truncate","bytes":-1}`, https.Fault{}, false},
	{`{"kind":"hang","bytes":-1}`, https.Fault{}, false},
	{`{"kind":"reset","method":"get"}`, https.Fault{}, false},
	{`{"kind":"reset","path":"/["}`, https.Fault{}, false},
	{`{"kind":"reset","id":1}`, https.Fault{}, false},
	{`{"kind":"reset","applied":0}`, https.Fault{}, false},
	{`{"kind":"reset"}` + strings.Repeat(" ", 4<<10), https.Fault{}, false},
}

var clearCases = []struct {
	body string
	id   int
	all  bool
	ok   bool
}{
	{`{"id":3}`, 3, false, true},
	{`{"all":true}`, 0, true, true},
	{`{"id":0}`, 0, false, false},
	{`{"id":-1}`, 0, false, false},
	{`{"id":"3"}`, 0, false, false},
	{`{"all":false}`, 0, false, false},
	{`{"all":1}`, 0, false, false},
	{`{"id":3,"all":true}`, 0, false, false},
	{`{}`, 0, false, false},
	{"", 0, false, false},
}

// refused says w is a refusal of a request that never reached the node: a 400, or a 413 for a body too long, with no
// Content-Type and no body.
func refused(t *testing.T, what string, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != 400 && w.Code != 413 || w.Header().Get("Content-Type") != "" || w.Body.Len() != 0 {
		t.Errorf("%s = %d %q %q, want a bare 400 or 413", what, w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
}

func TestClockBodies(t *testing.T) {
	t.Parallel()
	t.Run("an advance is a duration up to a day, and nothing else steps the clock", func(t *testing.T) {
		for _, c := range advanceCases {
			clk := &steered{now: noon, scale: 1}
			w := send(handler(secret, operator.Backend{Clock: clk}), "POST", "/admin/v1/clock/advance", c.body)
			if c.ok && (w.Code != 200 || !reflect.DeepEqual(clk.advanced, []time.Duration{c.want})) {
				t.Errorf("advance %.40q = %d, advanced %v; want 200 and %v", c.body, w.Code, clk.advanced, c.want)
			}
			if !c.ok {
				refused(t, "advance "+c.body[:min(len(c.body), 40)], w)
				if len(clk.advanced) != 0 {
					t.Errorf("advance %.40q reached the clock: %v", c.body, clk.advanced)
				}
			}
		}
	})
	t.Run("a scale is a positive finite number", func(t *testing.T) {
		for _, c := range scaleCases {
			clk := &steered{now: noon, scale: 1}
			w := send(handler(secret, operator.Backend{Clock: clk}), "POST", "/admin/v1/clock/scale", c.body)
			if c.ok && (w.Code != 200 || !reflect.DeepEqual(clk.scaled, []float64{c.want})) {
				t.Errorf("scale %.40q = %d, scaled %v; want 200 and %v", c.body, w.Code, clk.scaled, c.want)
			}
			if !c.ok {
				refused(t, "scale "+c.body, w)
				if len(clk.scaled) != 0 {
					t.Errorf("scale %.40q reached the clock: %v", c.body, clk.scaled)
				}
			}
		}
	})
	t.Run("a session timeout is whole positive seconds", func(t *testing.T) {
		for _, c := range timeoutCases {
			var set []time.Duration
			h := handler(secret, operator.Backend{SessionTimeout: func(d time.Duration) error {
				set = append(set, d)
				return nil
			}})
			w := send(h, "PUT", "/admin/v1/controller/session-timeout", c.body)
			if c.ok && (w.Code != 204 || !reflect.DeepEqual(set, []time.Duration{c.want})) {
				t.Errorf("timeout %.40q = %d, set %v; want 204 and %v", c.body, w.Code, set, c.want)
			}
			if !c.ok {
				refused(t, "timeout "+c.body, w)
				if len(set) != 0 {
					t.Errorf("timeout %.40q reached the controller: %v", c.body, set)
				}
			}
		}
	})
}

// kept is a fault table that keeps what it is asked, and refuses nothing.
type kept struct {
	added    []fault.Fault
	cleared  []int
	allClear int
}

func (k *kept) Add(f fault.Fault) (fault.Listed, error) {
	k.added = append(k.added, f)
	return fault.Listed{ID: len(k.added), Fault: f}, nil
}
func (k *kept) List() []fault.Listed { return nil }
func (k *kept) Clear(id int) error   { k.cleared = append(k.cleared, id); return nil }
func (k *kept) ClearAll()            { k.allClear++ }

func TestFaultBodies(t *testing.T) {
	t.Parallel()
	t.Run("a fault is read with its kind's members and no other", func(t *testing.T) {
		for _, c := range faultCases {
			k := &kept{}
			w := send(handler(secret, operator.Backend{Faults: k}), "POST", "/admin/v1/protocol/faults/add", c.body)
			switch {
			case c.ok && (w.Code != 200 || len(k.added) != 1 || !reflect.DeepEqual(k.added[0], c.want)):
				t.Errorf("fault %.60q = %d, added %+v; want 200 and %+v", c.body, w.Code, k.added, c.want)
			case !c.ok:
				refused(t, "fault "+c.body[:min(len(c.body), 60)], w)
				if len(k.added) != 0 {
					t.Errorf("fault %.60q reached the table: %+v", c.body, k.added)
				}
			}
		}
	})
	t.Run("faults are cleared by id or all, never both and never none", func(t *testing.T) {
		for _, c := range clearCases {
			k := &kept{}
			w := send(handler(secret, operator.Backend{Faults: k}), "POST", "/admin/v1/protocol/faults/clear", c.body)
			switch {
			case c.ok && c.all && (w.Code != 204 || k.allClear != 1 || len(k.cleared) != 0),
				c.ok && !c.all && (w.Code != 204 || !reflect.DeepEqual(k.cleared, []int{c.id}) || k.allClear != 0):
				t.Errorf("clear %q = %d, cleared %v, all %d; want 204 and id %d, all %v", c.body, w.Code, k.cleared, k.allClear,
					c.id, c.all)
			case !c.ok:
				refused(t, "clear "+c.body, w)
				if len(k.cleared) != 0 || k.allClear != 0 {
					t.Errorf("clear %q reached the table", c.body)
				}
			}
		}
	})
}
