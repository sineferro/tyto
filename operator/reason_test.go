// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// reasonOf is the reason of a refusal's answer: it fails the test unless the body is exactly one reason in JSON.
func reasonOf(t *testing.T, what string, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	var got struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(strings.NewReader(w.Body.String()))
	dec.DisallowUnknownFields()
	if w.Code != status || w.Header().Get("Content-Type") != "application/json" || dec.Decode(&got) != nil || got.Reason == "" ||
		w.Body.String() != `{"reason":"`+got.Reason+"\"}\n" {
		t.Fatalf("%s = %d %q %q, want %d with one reason", what, w.Code, w.Header().Get("Content-Type"), w.Body.String(), status)
	}
	return got.Reason
}

func TestRefusalReasons(t *testing.T) {
	t.Parallel()
	t.Run("a part's refusal says the word it carries, or the plain word of its status", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			err    error
			status int
			want   string
		}{
			{"a conflict with a word", operator.Conflict("pins-full", errors.New("marked cause")), 409, "pins-full"},
			{"a conflict with no word", operator.ErrConflict, 409, "conflict"},
			{"a refusal with a word", operator.Invalid("no-entry", errors.New("marked cause")), 400, "no-entry"},
			{"a refusal of the body", operator.ErrBody, 400, "bad-body"},
			{"any other error", errors.New("pkg: marked text"), 400, "bad-request"},
			{"a word that is not one", operator.Conflict("Marked Word"), 409, "conflict"},
			{"a word too long", operator.Invalid(strings.Repeat("a", 49)), 400, "bad-body"},
			{"a conflict that joins a cause", errors.Join(operator.Conflict("host-on"), errors.New("marked")), 409, "host-on"},
		} {
			b := operator.Backend{Level: func(string) error { return c.err }}
			w := send(handler(secret, b), "POST", "/admin/v1/level", `{"bundle":"marked-request"}`)
			got := reasonOf(t, c.name, w, c.status)
			if got != c.want || strings.Contains(w.Body.String(), "marked") {
				t.Errorf("%s: the reason is %q, want %q, and none of the error or the request", c.name, got, c.want)
			}
		}
	})
	t.Run("a node that could not answer is a bare 500", func(t *testing.T) {
		b := operator.Backend{Level: func(string) error { return operator.ErrUnavailable }}
		refusedAs(t, "unavailable", send(handler(secret, b), "POST", "/admin/v1/level", `{"bundle":"x"}`), 500)
	})
	t.Run("a body that is not the act's shape is bad-body, whatever it holds", func(t *testing.T) {
		b := operator.Backend{Level: func(string) error { return nil }}
		for _, body := range []string{`{"bundle":"x","marked":1}`, `{"bundle":null}`, `[marked`, `{}`} {
			w := send(handler(secret, b), "POST", "/admin/v1/level", body)
			if got := reasonOf(t, body, w, 400); got != "bad-body" || strings.Contains(w.Body.String(), "marked") {
				t.Errorf("%s: the reason is %q, want bad-body", body, w.Body.String())
			}
		}
	})
	t.Run("the machine's refusal says its constraint, or the plain word of the status where that is no word", func(t *testing.T) {
		for _, c := range []struct {
			res    machine.Result
			status int
			want   string
		}{
			{machine.Result{Outcome: machine.Refused, Constraint: "guest-console"}, 409, "guest-console"},
			{machine.Result{Outcome: machine.Refused, Constraint: "Not A Word"}, 409, "conflict"},
			{machine.Result{Outcome: machine.Unreachable}, 409, "conflict"},
			{machine.Result{Outcome: machine.Invalid}, 400, "invalid"},
		} {
			b := operator.Backend{Act: func(machine.Act) machine.Result { return c.res }}
			w := send(handler(secret, b), "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`)
			if got := reasonOf(t, c.res.Constraint, w, c.status); got != c.want {
				t.Errorf("%+v: the reason is %q, want %q", c.res, got, c.want)
			}
		}
	})
	t.Run("every other refusal stays a bare status", func(t *testing.T) {
		h := handler(secret, fullBackend(new(int)))
		refusedAs(t, "no token", call(h, "GET", "/admin/v1/status", "", nil, 0), 401)
		refusedAs(t, "no path", call(h, "GET", "/admin/v1/marked", "Bearer "+secret, nil, 0), 404)
		refusedAs(t, "no method", call(h, "DELETE", "/admin/v1/status", "Bearer "+secret, nil, 0), 405)
		refusedAs(t, "too long", call(h, "POST", "/admin/v1/level", "Bearer "+secret, strings.NewReader("{}"), 1<<20), 413)
	})
	t.Run("a call the handler writes through the entry's way gives its reason back", func(t *testing.T) {
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"reason":"transition"}` + "\n"))
		})
		got, reason, err := operator.Do(h, "tok", "machine-ac-loss", []byte(`{"feed":"feed-a"}`))
		if err != nil || got != 409 || reason != "transition" {
			t.Errorf("Do = %d %q %v, want 409 transition", got, reason, err)
		}
		bad := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"reason":"Marked Text"}`))
		})
		if _, reason, _ := operator.Do(bad, "tok", "machine-ac-loss", []byte(`{}`)); reason != "" {
			t.Errorf("Do gave the reason %q of a body that is not one", reason)
		}
	})
}
