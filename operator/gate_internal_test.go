// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A refusal's body is its reason or nothing, whatever a handler below writes, and its Content-Type says which.
func TestStatusOnly(t *testing.T) {
	t.Parallel()
	const word = "{\"reason\":\"a-word\"}\n"
	for name, c := range map[string]struct {
		code       int
		kind, body string
		want       string
	}{
		"a reason":                          {409, "application/json", word, word},
		"JSON that is no reason":            {409, "application/json", `{"reason":"Marked Text"}`, ""},
		"a reason and more":                 {400, "application/json", word + word, ""},
		"no body":                           {400, "application/json", "", ""},
		"a reason said to be text":          {400, "text/plain", word, ""},
		"a reason of a status with none":    {500, "application/json", word, ""},
		"a success, which is left as it is": {200, "application/json", `{"marked":1}`, `{"marked":1}`},
	} {
		w := httptest.NewRecorder()
		statusOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", c.kind)
			w.WriteHeader(c.code)
			if c.body != "" {
				_, _ = w.Write([]byte(c.body))
			}
		})).ServeHTTP(w, nil)
		kind := ""
		if c.want != "" {
			kind = "application/json"
		}
		if w.Code != c.code || w.Body.String() != c.want || w.Header().Get("Content-Type") != kind {
			t.Errorf("%s = %d %q %q, want %d %q %q", name, w.Code, w.Header().Get("Content-Type"), w.Body.String(), c.code,
				kind, c.want)
		}
	}
}
