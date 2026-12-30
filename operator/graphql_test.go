// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/tyto/operator"
)

const graphqlAt = "/admin/v1/graphql"

// asking is a node with a machine that answers questions with data and err, and what it was asked last.
type asking struct {
	data      string
	err       error
	question  string
	operation string
	variables map[string]any
}

func (a *asking) backend() operator.Backend {
	return operator.Backend{ReadGuard: guard, Structure: func() operator.MachineStructure { return operator.MachineStructure{} },
		Ask: func(_ context.Context, question, operation string, variables map[string]any) (json.RawMessage,
			operator.Moment, error) {
			a.question, a.operation, a.variables = question, operation, variables
			return json.RawMessage(a.data), operator.Moment{Life: 2, Seq: 7, Now: noon}, a.err
		}}
}

// raw is the answer to a question as it is.
func raw(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAnswersInGraphQL(t *testing.T) {
	a := &asking{data: `{"machine":{"a":null}}`}
	w := raw(operator.Handler(bearing(secret), a.backend()), newReq("POST", graphqlAt, `{"query":"{machine {a}}"}`))
	if want := `{"data":{"machine":{"a":null}},"extensions":{"life":2,"seq":7,"now":"2026-03-04T12:00:00Z"}}` + "\n"; w.Code !=
		200 || w.Body.String() != want || a.question != "{machine {a}}" {
		t.Errorf("%q is answered %d %s, want %s", a.question, w.Code, w.Body, want)
	}
}

// Clients of GraphQL send more than the question, and some of them null for what they have not.
func TestWhatClientsOfGraphQLSend(t *testing.T) {
	a := &asking{data: `{}`}
	h := operator.Handler(bearing(secret), a.backend())
	for _, c := range []struct {
		body, operation string
		variables       map[string]any
	}{
		{`{"query":"q"}`, "", nil},
		{`{"query":"q","operationName":null,"variables":null,"extensions":null}`, "", nil},
		{`{"query":"q","operationName":"a","variables":{"n":null,"k":["x",1]}}`, "a",
			map[string]any{"n": nil, "k": []any{"x", 1.}}},
		{`{"operationName":"Parts","variables":{},"extensions":{"clientLibrary":{"name":"@apollo/client","version":"4.0.0"}},` +
			`"query":"q"}`, "Parts", map[string]any{}},
	} {
		*a = asking{data: `{}`}
		if w := raw(h, newReq("POST", graphqlAt, c.body)); w.Code != 200 || a.question != "q" || a.operation != c.operation ||
			!reflect.DeepEqual(a.variables, c.variables) {
			t.Errorf("%s is answered %d %s, and asks for %q with %v", c.body, w.Code, w.Body, a.operation, a.variables)
		}
	}
	for _, body := range []string{`{"query":null}`, `{"query":"q","variables":[]}`, `{"query":"q","extensions":1}`,
		`{"query":"q","operationName":1}`, `{"query":"q","after":"1s"}`} {
		*a = asking{data: `{}`}
		refusedAs(t, body, send(h, "POST", graphqlAt, body), 400)
		if a.question != "" {
			t.Errorf("%s reached the node", body)
		}
	}
}

func TestRefusalsInGraphQL(t *testing.T) {
	const ok = `{"query":"q"}`
	mistakes := gqlguard.Mistakes{{Message: "m", Locations: []gqlguard.Location{{Line: 1, Column: 9}}}}
	of := func(reason, says string) string {
		return fmt.Sprintf(`{"reason":%q,"errors":[{"message":%q}]}`+"\n", reason, says)
	}
	long := ok + strings.Repeat(" ", 32<<10)
	for _, c := range []struct {
		name, method, token, body string
		err                       error
		status                    int
		want                      string
	}{
		{"a mistake", "POST", secret, ok, mistakes, 400,
			`{"reason":"bad-question","errors":[{"message":"m","locations":[{"line":1,"column":9}]}]}` + "\n"},
		{"too deep", "POST", secret, ok, gqlguard.ErrDeep, 400,
			of("too-deep", "The question has fields within fields more than 16 deep.")},
		{"too much", "POST", secret, ok, gqlguard.ErrMuch, 400, of("too-much", "The question visits more than 30000 parts, keys "+
			"and places, each counted as often as it comes by it, has more than 1000 fields or more than 16 operations and "+
			"fragments, asks for more than some 2 MiB, or has so many variables, spreads and lists that it would take "+
			"long to check.")},
		{"no question", "POST", secret, `{}`, nil, 400,
			of("bad-body", "The body is not of this call's form, or a value in it is out of its range.")},
		{"no token", "POST", "x", ok, nil, 401, of("unauthorized", "The call bears no token of the node's.")},
		{"another method", "GET", secret, "", nil, 405, of("method-not-allowed", "A question is asked by POST.")},
		{"too long", "POST", secret, long, nil, 413, of("too-large", "The body has more than 32768 bytes.")},
		{"a client that has gone", "POST", secret, ok, context.Canceled, 500, of("internal", "The node could not answer.")},
	} {
		h := operator.Handler(bearing(secret), (&asking{data: `{}`, err: c.err}).backend())
		r := newReq(c.method, graphqlAt, c.body)
		r.Header.Set("Authorization", "Bearer "+c.token)
		if w := raw(h, r); w.Code != c.status || w.Body.String() != c.want ||
			w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s is answered %d %q %s, want %d %s", c.name, w.Code, w.Header().Get("Content-Type"), w.Body, c.status,
				c.want)
		}
	}
	if err := error(mistakes); errors.Is(err, operator.ErrBody) || strings.Contains(err.Error(), "m\"") {
		t.Errorf("mistakes say %v", err)
	}
}

// Turned off, the call is there and says so. A node without a machine has no such call.
func TestGraphQLTurnedOff(t *testing.T) {
	b := (&asking{}).backend()
	b.Ask = nil
	w := raw(operator.Handler(bearing(secret), b), newReq("POST", graphqlAt, `{"query":"q"}`))
	want := `{"reason":"graphql-off","errors":[{"message":"The node was started with ` + "`--graphql=false`" + `."}]}` + "\n"
	if w.Code != 404 || w.Body.String() != want {
		t.Errorf("it is answered %d %s, want 404 %s", w.Code, w.Body, want)
	}
	b.Structure = nil
	w = raw(operator.Handler(bearing(secret), b), newReq("POST", graphqlAt, `{"query":"q"}`))
	if w.Code != 404 || w.Body.Len() > 0 {
		t.Errorf("without a machine it is answered %d %s, want a bare 404", w.Code, w.Body)
	}
}

func TestTheTypeOfAnAnswerInGraphQL(t *testing.T) {
	const its, plain = "application/graphql-response+json", "application/json"
	h := operator.Handler(bearing(secret), (&asking{data: `{}`}).backend())
	is := func(accept, path, body string) string {
		r := newReq("POST", path, body)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		return raw(h, r).Header().Get("Content-Type")
	}
	for accept, want := range map[string]string{
		"":    plain,
		"*/*": plain,
		plain: plain,
		its:   its,
		"Application/GraphQL-Response+JSON; charset=utf-8": its,
		its + ", " + plain + ";q=0.9":                      its, // as Apollo Client 4 has it
		plain + ", " + its:                                 its, // neither is preferred
		plain + ", " + its + ";q=0.9":                      plain,
		its + ";q=0.5, */*;q=0.1":                          its,
		its + ";q=0.5, */*":                                plain,
		its + ";q=0.5, application/*":                      plain,
		its + ";q=0":                                       plain,
		its + ";q=0.5, " + plain + ";q=0.4, */*":           its, // what names it more closely holds
	} {
		for _, body := range []string{`{"query":"q"}`, `{}`} {
			if got := is(accept, graphqlAt, body); got != want {
				t.Errorf("%s with Accept %q is answered as %q, want %q", body, accept, got, want)
			}
		}
	}
	b := fullBackend(new(int))
	h = operator.Handler(bearing(secret), b)
	if got := is(its, "/admin/v1/clock/scale", `{}`); got != plain {
		t.Errorf("another call is answered as %q", got)
	}
}

// timed is told until when a body may take, as the writer of a connection is.
type timed struct {
	*httptest.ResponseRecorder
	limits int
}

func (w *timed) SetReadDeadline(time.Time) error { w.limits++; return nil }

func TestTheBodyOfAQuestionHasItsTime(t *testing.T) {
	w := &timed{ResponseRecorder: httptest.NewRecorder()}
	operator.Handler(bearing(secret), (&asking{data: `{}`}).backend()).ServeHTTP(w, newReq("POST", graphqlAt, `{"query":"q"}`))
	if w.Code != 200 || w.limits == 0 {
		t.Errorf("it is answered %d, and its body has %d limits", w.Code, w.limits)
	}
}

// A question is no act: no scenario names it, and no schedule makes it.
func TestAQuestionIsNoAct(t *testing.T) {
	if slices.ContainsFunc(operator.Acts(), func(a operator.Act) bool { return a.Name == "graphql" }) {
		t.Error("it is an act")
	}
	h := operator.Handler(bearing(secret), fullBackend(new(int)))
	w := send(h, "POST", "/admin/v1/schedule/add", `{"after":"1m","act":"graphql","body":{"query":"q"}}`)
	if got := reasonOf(t, "a schedule of one", w, 400); got != "no-act" {
		t.Errorf("a schedule of one is refused with %q", got)
	}
}
