// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/operator"
)

// members are the members of the object body is, each as written, and the first name in sorted order.
func members(t testing.TB, body string) (m map[string]string, first string) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("sample %q: %v", body, err)
	}
	m = map[string]string{}
	for k, v := range raw {
		m[k] = string(v)
	}
	return m, slices.Sorted(maps.Keys(m))[0]
}

// strictRows are the bodies a route that takes a JSON body refuses, each made from one it takes.
func strictRows(t testing.TB, ok string) map[string]string {
	m, first := members(t, ok)
	rest := "," + ok[1:]
	rows := map[string]string{
		"duplicate member":     `{"` + first + `":` + m[first] + rest,
		"unknown member":       `{"zz":1` + rest,
		"case-mismatched name": strings.Replace(ok, `"`+first+`":`, `"`+strings.ToUpper(first[:1])+first[1:]+`":`, 1),
		"invalid UTF-8 name":   strings.Replace(ok, `"`+first+`":`, "\"zz\xff\":1,\""+first+`":`, 1),
		"trailing object":      ok + ` {}`,
		"trailing byte":        ok + `x`,
		"byte order mark":      "\xef\xbb\xbf" + ok,
		"null body":            `null`,
		"array body":           `[]`,
		"wrong member type":    strings.Replace(ok, `"`+first+`":`+m[first], `"`+first+`":[]`, 1),
		"empty body":           ``,
	}
	for k, v := range m {
		if !strings.HasPrefix(v, `"`) || len(v) < 3 {
			continue
		}
		cut := func(s string) string { return strings.Replace(ok, `"`+k+`":`+v, `"`+k+`":"`+s+`"`, 1) }
		rows["invalid UTF-8 value in "+k] = cut("a\xffb")
		rows["lone surrogate in "+k] = cut(`\ud800`)
	}
	return rows
}

func TestStrictDecoding(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-077", func(t *testing.T) {
		for _, r := range registered(t) {
			if r.Max == 0 || strings.HasPrefix(r.ID, "restore") {
				continue
			}
			method, ok := r.Method, sampleOf(t, r.Method, r.Path)
			t.Run(r.ID, func(t *testing.T) {
				var called int
				h := handler(secret, watched(&called))
				if w := send(h, method, r.Path, ok); w.Code >= 300 || called == 0 {
					t.Fatalf("the sample %q = %d with %d calls, want it served", ok, w.Code, called)
				}
				for what, body := range strictRows(t, ok) {
					called = 0
					refusedAs(t, what+" "+body, send(h, method, r.Path, body), 400)
					if called != 0 {
						t.Errorf("%s reached the node", what)
					}
				}
			})
		}
	})
}

func TestEmptyStrings(t *testing.T) {
	t.Parallel()
	for _, r := range registered(t) {
		if r.Max == 0 || strings.HasPrefix(r.ID, "restore") {
			continue
		}
		method, ok := r.Method, sampleOf(t, r.Method, r.Path)
		m, _ := members(t, ok)
		for k, v := range m {
			if !strings.HasPrefix(v, `"`) || k == "pointer" {
				continue
			}
			var called int
			body := strings.Replace(ok, `"`+k+`":`+v, `"`+k+`":""`, 1)
			refusedAs(t, r.ID+" with "+k+" empty", send(handler(secret, watched(&called)), method, r.Path, body), 400)
			if called != 0 {
				t.Errorf("%s with %s empty reached the node", r.ID, k)
			}
		}
	}
}

func TestNulls(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-078", func(t *testing.T) {
		for _, c := range []struct{ path, body string }{
			{"/admin/v1/protocol/faults/add", `{"kind":"status","status":503,"body":"given","given":null}`},
			{"/admin/v1/protocol/faults/add", `{"kind":"latency","delay":null}`},
			{"/admin/v1/protocol/faults/add", `{"kind":"reset","window":null}`},
			{"/admin/v1/protocol/faults/add", `{"kind":null}`},
			{"/admin/v1/protocol/faults/add", `{"kind":"reset","probability":null}`},
			{"/admin/v1/machine/os", `{"computer":"host","response":"delays","delay":null}`},
			{"/admin/v1/machine/os", `{"computer":"host","response":null}`},
			{"/admin/v1/machine/os", `{"response":null,"computer":"h","delay":"1s"}`},
			{"/admin/v1/pins/set", `{"controller":"bmc","path":"/r","pointer":null,"value":1}`},
			{"/admin/v1/pins/set", `{"controller":"bmc","path":"/r","metricProperty":"/p","metricId":null,"value":1}`},
			{"/admin/v1/pins/clear", `{"controller":"bmc","path":"/r","pointer":null}`},
			{"/admin/v1/pins/clear", `{"controller":"bmc","path":"/r","metricProperty":"/p","metricId":null}`},
		} {
			var called int
			refusedAs(t, "POST "+c.path+" "+c.body, send(handler(secret, watched(&called)), "POST", c.path, c.body), 400)
			if called != 0 {
				t.Errorf("%s reached the node", c.body)
			}
		}
		t.Run("a pin's value may be null, or hold nulls, as it always could", func(t *testing.T) {
			for _, v := range []string{`null`, `{"a":null}`, `[null]`} {
				d := &pinDesk{}
				body := `{"controller":"bmc","path":"/r","pointer":"/A","value":` + v + `}`
				if w := send(handler(secret, d.backend()), "POST", "/admin/v1/pins/set", body); w.Code != 204 ||
					len(d.pins) != 1 || !bytes.Equal(d.pins[0].Value, []byte(v)) {
					t.Errorf("a pin of %s = %d, kept %+v, want 204 and the value as given", v, w.Code, d.pins)
				}
			}
		})
	})
}

func TestForeignContentTypes(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-091", func(t *testing.T) {
		for _, ct := range []string{"application/x-www-form-urlencoded", "text/plain", "", "application/merge-patch+json",
			"application/json; charset=utf-8", "multipart/form-data"} {
			for _, body := range []string{`{"by":"1s"}`, `{"by":"1s","zz":1}`} {
				var called int
				h := handler(secret, watched(&called))
				req := newReq("POST", "/admin/v1/clock/advance", body)
				if ct != "" {
					req.Header.Set("Content-Type", ct)
				}
				w := serve(h, req)
				if want := map[bool]int{true: 200, false: 400}[!strings.Contains(body, "zz")]; w.Code != want {
					t.Errorf("a body %q as %q = %d, want %d: any type is taken, and read strictly as JSON", body, ct,
						w.Code, want)
				}
			}
		}
	})
}

func TestAcceptIgnored(t *testing.T) {
	t.Parallel()
	h := handler(secret, backed(operator.Validity{Mode: operator.Mode{Run: "L0"}}))
	want := send(h, "GET", "/admin/v1/status", "").Body.String()
	for _, accept := range []string{"json", "text/html, json;q=1", "application/xml", "application/merge-patch+json",
		"application/cbor", "*/*"} {
		req := newReq("GET", "/admin/v1/status", "")
		req.Header.Set("Accept", accept)
		w := serve(h, req)
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != want {
			t.Errorf("Accept %q = %d %q %q, want 200 application/json and the body as without it", accept, w.Code,
				w.Header().Get("Content-Type"), w.Body.String())
		}
	}
}
