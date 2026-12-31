// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/operator"
)

// reasonForm is the one body a refusal may have: exactly one reason, in the form the API gives them.
var reasonForm = regexp.MustCompile(`^\{"reason":"[a-z0-9][a-z0-9-]{0,47}"\}\n$`)

// onlyReason says w, an answer of 400 or more, is a bare status, or a 400 or a 409 that gives exactly one reason.
func onlyReason(w *httptest.ResponseRecorder) bool {
	if w.Header().Get("Content-Type") == "" && w.Body.Len() == 0 {
		return w.Code != 400 && w.Code != 409
	}
	return (w.Code == 400 || w.Code == 409) && w.Header().Get("Content-Type") == "application/json" &&
		reasonForm.MatchString(w.Body.String())
}

// FuzzOperatorBody holds that no body sent to any operation panics the handler, is answered 408 or 422, is refused
// with anything but a reason, or is refused after reaching the node, and that a pin the node is handed, written
// back as a body, hands the node the same pin. It is seeded from the rows of each table.
func FuzzOperatorBody(f *testing.F) {
	var called int
	h := handler(secret, watched(&called))
	_, regs := operator.Registrations(bearing(secret), fullBackend(new(int)), func([]func()) {})
	byID := map[string]operator.Registered{}
	method := map[string]string{}
	for _, r := range routes {
		method[r.path] = r.method
	}
	seed := func(path string, bodies ...string) {
		for _, r := range regs {
			if r.Path == path {
				for _, b := range bodies {
					f.Add(r.ID, []byte(b))
				}
			}
		}
	}
	for _, r := range regs {
		byID[r.ID] = r
	}
	for _, r := range routes {
		seed(r.path, r.body)
		if r.body != "" && !strings.HasPrefix(r.path, "/admin/v1/restore") {
			for _, b := range strictRows(f, r.body) {
				seed(r.path, b)
			}
		}
	}
	for _, c := range advanceCases {
		seed("/admin/v1/clock/advance", c.body)
	}
	for _, c := range scaleCases {
		seed("/admin/v1/clock/scale", c.body)
	}
	seed("/admin/v1/machine/replace", `{"component":"bmc"}`,
		`{"component":"bmc","resources":{"/redfish/v1/Managers/1/EthernetInterfaces/1":{"mac":"02:00:5E:00:40:01"}}}`)
	for _, c := range timeoutCases {
		seed("/admin/v1/controller/session-timeout", c.body)
	}
	for _, c := range faultCases {
		seed("/admin/v1/protocol/faults/add", c.body)
	}
	for _, c := range clearCases {
		seed("/admin/v1/protocol/faults/clear", c.body)
	}
	seed("/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-order"}`,
		`{"controller":"bmc","effect":"power-on","count":0,"window":{"after":"1m","for":"1h"}}`,
		`{"controller":"bmc","effect":"x","count":-1}`, `{"controller":"bmc","effect":"x","window":{"after":"soon"}}`,
		`{"controller":"bmc","effect":"x","count":1.5}`)
	seed("/admin/v1/controller/reports", reportsRefused...)
	seed("/admin/v1/controller/reports", `{"controller":"satellite","refresh":"running"}`)
	seed("/admin/v1/controller/log", logRefused...)
	seed("/admin/v1/controller/log", `{"controller":"bmc","log":"sel","entry":"note"}`)
	seed("/admin/v1/controller/apply-fails", applyFailsRefused...)
	seed("/admin/v1/controller/apply-fails", `{"controller":"bmc","message":"A.1.Failed"}`)
	for _, c := range scheduleCases {
		seed("/admin/v1/schedule/add", c.body)
	}
	seed("/admin/v1/snapshot/take", `{"name":""}`, `{"name":"`+strings.Repeat("a", 65)+`"}`, `{"name":1}`, `{}`)
	seed("/admin/v1/schedule/clear", `{"id":3}`, `{"all":true}`, `{"id":3,"all":true}`, `{}`, `{"id":-1}`)
	seed("/admin/v1/desync/clear", `{"id":3}`, `{"all":true}`, `{"id":3,"all":true}`, `{}`, `{"id":-1}`)
	seed("/admin/v1/update/expect", `{"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","refuse":"x"}`,
		`{"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","sets":{"gpu.firmware":"v1"}}`,
		`{"sha256":"abc","sets":{"a.b":"1"}}`, `{"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	seed("/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stuck"}`,
		`{"controller":"bmc","surface":"redfish","state":"crashed","for":"90s"}`,
		`{"controller":"bmc","surface":"redfish","state":"up","for":"1m"}`,
		`{"controller":"bmc","surface":"redfish","state":"stuck","for":"25h"}`,
		`{"controller":"bmc","surface":"redfish","state":"asleep"}`,
		`{"controller":"bmc","surface":"redfish","state":"stuck","for":null}`)
	seed("/admin/v1/machine/link", `{"component":"gpu1","width":4}`, `{"computer":"host","port":"eth0","up":false}`,
		`{"computer":"host","port":"eth0","width":1}`, `{"port":"eth0","up":true}`)
	seed("/admin/v1/machine/links", `{"links":[{"computer":"host","port":"eth0","up":true},{"component":"gpu1","width":1}]}`,
		`{"links":[{"component":"gpu1","width":4},{"component":"gpu2","width":0}]}`,
		`{"links":[]}`, `{"links":[{}]}`, `{"links":[null]}`, `{"links":{"component":"gpu1","width":4}}`)
	seed("/admin/v1/machine/inputs", `{"inputs":[{"signal":"psu1.load0","value":"1"},{"signal":"psu2.load0"}]}`,
		`{"inputs":[]}`, `{"inputs":[{"value":"1"}]}`, `{"inputs":[{"signal":"psu1.load0","value":null}]}`)
	seed("/admin/v1/machine/baseline", `{}`, `{"again":true}`, `{"again":null}`)
	seed("/admin/v1/machine/cable", `{"computer":"host","port":"eth0","out":true}`,
		`{"computer":"host","port":"eth0","out":false}`, `{"computer":"host","port":"eth0"}`,
		`{"computer":"host","port":"","out":true}`, `{"computer":"host","port":"eth0","out":1}`)
	seed("/admin/v1/update/expect/clear", `{"id":3}`, `{"all":true}`, `{}`)
	seed("/admin/v1/attestation/arm", `{"part":"gpu1","symptom":"mismatch"}`, `{"part":"","symptom":"recovery"}`,
		`{"part":"gpu1"}`, `{"part":7,"symptom":"x"}`)
	seed("/admin/v1/attestation/clear", `{"part":"gpu1","symptom":"missing-certificate"}`, `{}`)
	seed("/admin/v1/update/refuse", `{"form":"bad-image"}`,
		`{"form":"x","controller":"bmc","component":"gpu1","count":0,"window":{"after":"1m","for":"1h"}}`,
		`{"form":"x","count":-1}`, `{"form":"x","window":{"after":"soon"}}`, `{"form":"x","count":1.5}`, `{"form":""}`, `{}`)
	seed("/admin/v1/update/refuse/clear", `{"id":3}`, `{"all":true}`, `{}`, `{"id":3,"all":true}`)
	seed("/admin/v1/update/stall", `{"phase":"verify"}`, `{"phase":"apply","controller":"bmc","count":0,"window":{"for":"1m"}}`,
		`{"phase":"later"}`, `{}`)
	seed("/admin/v1/update/stall/clear", `{"id":3}`, `{"all":true}`, `{}`)
	seed("/admin/v1/pins/set", `{"controller":"bmc","path":"/redfish/v1/Systems/1","pointer":"/IndicatorLED","value":"Lit"}`,
		` { "value" : { "a" : [ 1 ] } , "path":"/r","controller":"satellite","metricProperty":"/p#/a","metricId":"T" } `,
		`{"controller":"bmc","path":"/r","pointer":"/N","value":40.50}`, `{"controller":"bmc","path":"/r","pointer":7,"value":1}`)
	f.Fuzz(func(t *testing.T, op string, body []byte) {
		r, ok := byID[op]
		if !ok || r.Max == 0 {
			return
		}
		called = 0
		w := call(h, method[r.Path], r.Path, "Bearer "+secret, bytes.NewReader(body), int64(len(body)))
		switch {
		case w.Code == 408 || w.Code == 422:
			t.Fatalf("%s %q answered %d", op, body, w.Code)
		case w.Code >= 400 && !onlyReason(w):
			t.Fatalf("%s %q refused with %q", op, body, w.Body.String())
		case w.Code >= 400 && called != 0:
			t.Fatalf("%s %q refused %d after reaching the node", op, body, w.Code)
		}
		if op == "pins-set" && w.Code < 300 {
			first := handedPin(t, body)
			// Written back as the bytes were read: json.Marshal would escape HTML characters, which reads the same but
			// is not byte for byte.
			var again bytes.Buffer
			enc := json.NewEncoder(&again)
			enc.SetEscapeHTML(false)
			// The API names a pointer or a metric property, and an empty pointer is the body's root, so it is written.
			tg := first.Target
			var pointer *string
			if tg.MetricProperty == "" {
				pointer = &tg.Pointer
			}
			if err := enc.Encode(struct {
				Controller     string          `json:"controller"`
				Path           string          `json:"path"`
				Pointer        *string         `json:"pointer,omitempty"`
				MetricProperty string          `json:"metricProperty,omitempty"`
				MetricID       string          `json:"metricId,omitempty"`
				Value          json.RawMessage `json:"value"`
			}{tg.Controller, tg.Path, pointer, tg.MetricProperty, tg.MetricID, first.Value}); err != nil {
				t.Fatal(err)
			}
			if back := handedPin(t, again.Bytes()); back.Target != first.Target || !sameJSON(back.Value, first.Value) {
				t.Fatalf("pin %q handed %+v, and written back, %+v", body, first, back)
			}
		}
	})
}

// handedPin is the pin a node is handed for body, which it must take.
func handedPin(t *testing.T, body []byte) pins.Pin {
	t.Helper()
	d := &pinDesk{}
	if w := send(handler(secret, d.backend()), "POST", "/admin/v1/pins/set", string(body)); w.Code != 204 || len(d.pins) != 1 {
		t.Fatalf("pin %q = %d, handed %+v", body, w.Code, d.pins)
	}
	return d.pins[0]
}

func sameJSON(a, b []byte) bool {
	x, y := jsontext.Value(bytes.Clone(a)), jsontext.Value(bytes.Clone(b))
	return x.Compact() == nil && y.Compact() == nil && bytes.Equal(x, y)
}

// FuzzGatePath holds that a request reaches the node only by exactly the method and path of a route, whatever else the
// target says of it, and that every other answer of 400 or more is a bare status or a reason.
func FuzzGatePath(f *testing.F) {
	var called int
	h := handler(secret, watched(&called))
	exact := map[string]bool{}
	for _, r := range routes {
		exact[r.method+" "+r.path] = true
		f.Add(r.path, r.method)
		f.Add(r.path+"/", r.method)
		f.Add(r.path, "HEAD")
	}
	for _, p := range []string{"//admin/v1/status", "/admin/v1/./status", "/admin/v1/../v1/status", "/admin/v1/%73tatus",
		"/admin/v1/status%2f", "/admin/v1/status?x=1", "/admin/v1/status#x", "/ADMIN/v1/status", "*", "", "/admin/v1/\x00"} {
		f.Add(p, "GET")
	}
	f.Fuzz(func(t *testing.T, target, method string) {
		req, err := http.NewRequest(method, "http://host.example"+target, nil)
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		called = 0
		w := serve(h, req)
		openapi := req.URL.Path == "/admin/v1/openapi.json"
		served := exact[req.Method+" "+req.URL.Path] && req.URL.RawPath == ""
		if called != 0 && !served {
			t.Fatalf("%s %q reached the node", method, target)
		}
		if w.Code == 200 && !served && !openapi {
			t.Fatalf("%s %q was served", method, target)
		}
		if w.Code >= 400 && !onlyReason(w) {
			t.Fatalf("%s %q refused with %q", method, target, w.Body.String())
		}
	})
}
