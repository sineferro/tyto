// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/testing/await"

	"github.com/sineferro/tyto/nodeapi/bodies"
)

const testToken = "token-of-the-test"

var (
	noon    = time.Date(2026, 3, 4, 12, 0, 0, 123456789, time.UTC)
	fiveOn  = noon.Add(5 * time.Second)
	waiting = 30 * time.Second // the most that a test waits for an event before it fails
)

func dialTo(t *testing.T, address string) *Client {
	t.Helper()
	c, err := Dial(address, func() string { return testToken })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func startNode(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return dialTo(t, s.Listener.Addr().String())
}

func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

const testDocument = `{"openapi":"3.1.0","paths":{
	"/admin/v1/clock":{"get":{"operationId":"clock"}},
	"/admin/v1/clock/scale":{"summary":"text","parameters":[],"post":{"operationId":"clock-scale"}},
	"/admin/v1/controller/session-timeout":{"put":{"operationId":"controller-session-timeout"}}}}`

// readCalls is each method that reads an answer.
var readCalls = map[string]func(context.Context, *Client) (any, error){
	"status":            func(ctx context.Context, c *Client) (any, error) { return c.Status(ctx) },
	"clock":             func(ctx context.Context, c *Client) (any, error) { return c.Clock(ctx) },
	"machine":           func(ctx context.Context, c *Client) (any, error) { return c.Machine(ctx) },
	"machine-changes":   func(ctx context.Context, c *Client) (any, error) { return c.Changes(ctx, 41) },
	"alarms":            func(ctx context.Context, c *Client) (any, error) { return c.Alarms(ctx) },
	"controller-clocks": func(ctx context.Context, c *Client) (any, error) { return c.ControllerClocks(ctx) },
	"schedule":          func(ctx context.Context, c *Client) (any, error) { return c.Entries(ctx) },
	"schedule-add": func(ctx context.Context, c *Client) (any, error) {
		return c.Schedule(ctx, noon, Act{Name: "machine-ac-loss", Body: map[string]string{"feed": "feed-a"}})
	},
	"taken":    func(ctx context.Context, c *Client) (any, error) { return c.Taken(ctx, "a b") },
	"snapshot": func(ctx context.Context, c *Client) (any, error) { return c.Snapshot(ctx) },
	"do-answered": func(ctx context.Context, c *Client) (any, error) {
		return c.DoAnswered(ctx, Act{Name: "clock-scale", Body: json.RawMessage(`{"scale":2}`)})
	},
	"do": func(ctx context.Context, c *Client) (any, error) { return nil, c.Do(ctx, Act{Name: "clock-scale"}) },
}

func TestClientReads(t *testing.T) {
	t.Parallel()
	const now = `"now":"2026-03-04T12:00:00.123456789Z"`
	for _, tc := range []struct {
		call, request, answer string
		want                  any
	}{
		{"status", "GET /admin/v1/status", `{"seed":"0a","runValidity":{"mode": "x"},"new":[1]}`,
			Status{Seed: "0a", Validity: json.RawMessage(`{"mode": "x"}`)}},
		{"status", "GET /admin/v1/status", `{"runValidity":{},"roostDigest":"r","captures":[{"name":"a","digest":"b"}]}`,
			Status{Validity: json.RawMessage(`{}`), Roost: "r", Captures: map[string]string{"a": "b"}}},
		{"status", "GET /admin/v1/status", `{"runValidity":{},"emulated":[
			{"controller":"bmc","image":"0a","level":"L1","emulator":"11.2.0"}]}`,
			Status{Validity: json.RawMessage(`{}`), Emulated: map[string]Emulated{"bmc": {"0a", "L1", "11.2.0"}}}},
		{"snapshot", "GET /admin/v1/snapshot", `{"format": 1, "of": "<a>"}` + "\n",
			json.RawMessage(`{"format": 1, "of": "<a>"}`)},
		{"taken", "GET /admin/v1/snapshot/taken?name=a+b", `{"format": 1}`, json.RawMessage(`{"format": 1}`)},
		{"clock", "GET /admin/v1/clock", `{` + now + `,"scale":2.5,"new":{}}`, Clock{Now: noon, Scale: 2.5}},
		{"machine", "GET /admin/v1/machine", `{` + now + `,"life":2,"seq":42,"state":[
			{"key":"host.power","value":"on","new":1},{"key":"q:temp","validity":"unpowered"}]}`,
			Machine{Now: noon, Life: 2, Seq: 42, State: map[string]Value{
				"host.power": {Text: "on"}, "q:temp": {Validity: "unpowered"}}}},
		{"machine-changes", "GET /admin/v1/machine/changes?after=41", `{` + now + `,"life":2,"seq":44,"whole":true,"more":true,
			"seed":"s","changes":[
			{"seq":42,"at":"2026-03-04T12:00:05.123456789Z","key":"a","value":"off"},
			{"seq":43,"at":"2026-03-04T12:00:05.123456789Z","key":"b","validity":"unpowered"},
			{"seq":44,"at":"2026-03-04T12:00:05.123456789Z","key":"c","gone":true}]}`,
			Changes{Now: noon, Life: 2, Seq: 44, Whole: true, More: true, Seed: "s", Changes: []Change{
				{Seq: 42, At: fiveOn, Key: "a", Value: Value{Text: "off"}},
				{Seq: 43, At: fiveOn, Key: "b", Value: Value{Validity: "unpowered"}},
				{Seq: 44, At: fiveOn, Key: "c", Gone: true}}}},
		{"alarms", "GET /admin/v1/alarms", `[{"name":"out","when":{"key":"f:psu1.absent"},"for":"30s","enabled":true,` +
			`"of":"platform","new":1,"parts":[{"key":"f:psu1.absent","owner":"psu1","stands":true,` +
			`"since":"2026-03-04T12:00:05.123456789Z"}]}]`,
			[]bodies.Alarm{{Name: "out", Of: bodies.AlarmOfPlatform, AlarmRule: bodies.AlarmRule{For: "30s", Enabled: new(true),
				When: bodies.AlarmCause{Key: "f:psu1.absent"}},
				Parts: []bodies.AlarmPart{{Key: "f:psu1.absent", Owner: "psu1", Stands: true, Since: &fiveOn}}}}},
		{"controller-clocks", "GET /admin/v1/controller/clocks", `[{"controller":"bmc",` + now + `,"new":1}]`,
			[]ControllerClock{{Controller: "bmc", Now: noon}}},
		{"controller-clocks", "GET /admin/v1/controller/clocks", `[{"controller":"bmc","reason":"absent"},` +
			`{"controller":"far",` + now + `,"reason":"absent"}]`,
			[]ControllerClock{{Controller: "bmc", Reason: ClockAbsent}, {Controller: "far", Reason: ClockAbsent}}},
		{"schedule", "GET /admin/v1/schedule", `{` + now + `,"dropped":0,"entries":[
			{"id":1,"act":"machine-link","body":{},"due":"2026-03-04T12:00:00.123456789Z","state":"failed",
			 "at":"2026-03-04T12:00:05.123456789Z","status":409,"reason":"absent"},
			{"id":2,"act":"level","body":{},"due":"2026-03-04T12:00:05.123456789Z","state":"failed","reason":"Not a word"}]}`,
			[]Entry{
				{ID: 1, Act: "machine-link", Due: noon, State: Failed, At: fiveOn, Status: 409, Reason: "absent"},
				{ID: 2, Act: "level", Due: fiveOn, State: Failed}}},
		{"schedule-add", `POST /admin/v1/schedule/add {"at":"2026-03-04T12:00:00.123456789Z","act":"machine-ac-loss",` +
			`"body":{"feed":"feed-a"}}`, `{"id":7,"due":"2026-03-04T12:00:05.123456789Z"}`,
			Entry{ID: 7, Act: "machine-ac-loss", Due: fiveOn}},
	} {
		t.Run(tc.call, func(t *testing.T) {
			var request string
			c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
				request = requestText(r)
				io.WriteString(w, tc.answer)
			})
			got, err := readCalls[tc.call](t.Context(), c)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, %v; want %+v", got, err, tc.want)
			}
			if request != tc.request {
				t.Errorf("asked %s, want %s", request, tc.request)
			}
		})
	}
}

// requestText is a request in one line, with what it lacks of the headers that the API takes.
func requestText(r *http.Request) string {
	body, _ := io.ReadAll(r.Body)
	text := r.Method + " " + r.URL.String()
	if len(body) > 0 {
		text += " " + string(body)
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		text += " without the token"
	}
	if len(body) > 0 && r.Header.Get("Content-Type") != "application/json" {
		text += " without its type"
	}
	return text
}

func TestClientActs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		call       func(*Client) error
	}{
		{"post", `POST /admin/v1/clock/scale {"scale":2}`, func(c *Client) error {
			return c.Do(t.Context(), Act{Name: "clock-scale", Body: map[string]any{"scale": 2}})
		}},
		{"put", `PUT /admin/v1/controller/session-timeout {"seconds":30}`, func(c *Client) error {
			return c.Do(t.Context(), Act{Name: "controller-session-timeout", Body: json.RawMessage(`{"seconds":30}`)})
		}},
		{"no body", `POST /admin/v1/clock/scale {}`, func(c *Client) error {
			return c.Do(t.Context(), Act{Name: "clock-scale"})
		}},
		{"restore", `POST /admin/v1/restore {"format":1,"of":"<a>"}`, func(c *Client) error {
			return c.Restore(t.Context(), json.RawMessage(`{"format": 1, "of": "<a>"}`))
		}},
		{"check", `POST /admin/v1/restore/check {"format":1,"of":"<a>"}`, func(c *Client) error {
			return c.Restorable(t.Context(), json.RawMessage(`{"format": 1, "of": "<a>"}`))
		}},
		{"cancel", `POST /admin/v1/schedule/clear {"id":7}`, func(c *Client) error { return c.Cancel(t.Context(), 7) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request string
			c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == getDocument.path {
					io.WriteString(w, testDocument)
					return
				}
				request = requestText(r)
				w.WriteHeader(http.StatusNoContent)
			})
			if err := tc.call(c); err != nil || request != tc.want {
				t.Errorf("asked %s, %v; want %s", request, err, tc.want)
			}
		})
	}
}

// An act that the node lacks, and a read, which is no act, are never sent.
func TestClientLacksAct(t *testing.T) {
	t.Parallel()
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != getDocument.path {
			t.Errorf("asked %s", requestText(r))
		}
		io.WriteString(w, testDocument)
	})
	for _, name := range []string{"machine-ac-loss", "clock"} {
		if err := c.Do(t.Context(), Act{Name: name}); err != ErrNoAct {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What is read for a reader is never asked by the token that may do everything, but for what the node's API has.
func TestClientReadsAsReader(t *testing.T) {
	t.Parallel()
	const document = `{"paths":{"/admin/v1/updates":{"get":{"operationId":"updates","responses":{"200":{}}}},
		"/admin/v1/graphql":{"post":{"operationId":"graphql","responses":{"200":{}}}},
		"/admin/v1/controller/clocks":{"get":{"operationId":"controller-clocks","responses":{"200":{}}}}}}`
	var by []string
	var asked string
	status, body := 200, `[]`
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == getDocument.path {
			io.WriteString(w, document)
			return
		}
		by = append(by, r.Header.Get("Authorization"))
		b, _ := io.ReadAll(r.Body)
		asked = r.Method + " " + r.URL.Path + " " + string(b)
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	read := func() error { _, err := c.ReadAsReader(t.Context(), "updates", ""); return err }
	clocks := func() error { _, err := c.ControllerClocksAsReader(t.Context()); return err }
	question := func() error { _, err := c.QuestionAsReader(t.Context(), []byte(`{"query":"x"}`)); return err }
	for i, ask := range []func() error{read, clocks, question} {
		for name, reader := range map[string]func(context.Context) string{"nothing": nil,
			"no token": func(context.Context) string { return "" }} {
			if c.Reader = reader; ask() != ErrNoReadToken || by != nil {
				t.Errorf("with %s it gave %v and asked by %q", name, ask(), by)
			}
		}
		c.Reader = func(context.Context) string { return "a-reader" }
		for _, tc := range []struct {
			status int
			body   string
			want   error
		}{
			{200, `[]`, nil}, {401, ``, ErrToken}, {403, `{"reason":"read-only"}`, &Refusal{403, "read-only"}},
			{404, `{"reason":"no-x"}`, &Refusal{404, "no-x"}}, {500, ``, errNotAPI}, {200, `{`, errNotAPI},
		} {
			status, body, by = tc.status, tc.body, nil
			if err := ask(); !reflect.DeepEqual(err, tc.want) || !slices.Equal(by, []string{"Bearer a-reader"}) {
				t.Errorf("%d %s gave %v by %q, want %v", tc.status, tc.body, err, by, tc.want)
			}
		}
		if by = nil; i == 2 && asked != `POST /admin/v1/graphql {"query":"x"}` {
			t.Errorf("the question came as %s", asked)
		}
	}
}

// What a node is asked for by an operation id comes back as the node wrote it.
func TestClientHandsOn(t *testing.T) {
	t.Parallel()
	const document = `{"paths":{
		"/admin/v1/machine/changes":{"get":{"operationId":"machine-changes","responses":{"200":{}}}},
		"/admin/v1/update/stall":{"post":{"operationId":"update-stall","responses":{"200":{},"400":{}}}},
		"/admin/v1/machine/button":{"post":{"operationId":"machine-button","responses":{"204":{}}}}}}`
	var request string
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == getDocument.path {
			io.WriteString(w, document)
			return
		}
		request = requestText(r)
		io.WriteString(w, `{"id": 1, "new": "<a>"}`)
	})
	const answer = `{"id": 1, "new": "<a>"}`
	got, err := c.Read(t.Context(), "machine-changes", "after=7")
	if err != nil || string(got) != answer || request != "GET /admin/v1/machine/changes?after=7" {
		t.Errorf("the read gave %s, %v by %s", got, err, request)
	}
	got, err = c.DoAnswered(t.Context(), Act{Name: "update-stall", Body: json.RawMessage(`{"phase":"apply"}`)})
	if err != nil || string(got) != answer || request != `POST /admin/v1/update/stall {"phase":"apply"}` {
		t.Errorf("the act gave %s, %v by %s", got, err, request)
	}
	request = ""
	if _, err := c.Read(t.Context(), "update-stall", ""); err != ErrNoAct {
		t.Errorf("an act that is read: %v", err)
	}
	if _, err := c.DoAnswered(t.Context(), Act{Name: "machine-changes"}); err != ErrNoAct {
		t.Errorf("a read that is done: %v", err)
	}
	if request != "" {
		t.Errorf("asked %s", request)
	}
	for _, tc := range []struct {
		act  string
		want bool
		err  error
	}{
		{"update-stall", true, nil}, {"machine-button", false, nil}, {"machine-changes", false, ErrNoAct},
		{"new", false, ErrNoAct},
	} {
		if got, err := c.Answers(t.Context(), tc.act); got != tc.want || err != tc.err {
			t.Errorf("Answers(%s) = %v, %v", tc.act, got, err)
		}
	}
}

func TestClientSuits(t *testing.T) {
	t.Parallel()
	document := func(ids ...string) string {
		paths := map[string]any{}
		for _, id := range ids {
			paths["/admin/v1/"+id] = map[string]any{"post": map[string]string{"operationId": id}}
		}
		text, _ := json.Marshal(map[string]any{"paths": paths})
		return string(text)
	}
	all := []string{"machine-links", "restore-check"}
	for _, tc := range []struct {
		name, answer string
		calls        []string
		want         error
		lacks        string
	}{
		{"one that has them all", document("clock-scale", "machine-links", "restore-check"), all, nil, ""},
		{"one that lacks the first", document("restore-check"), all, ErrTooOld, ": it has no machine-links"},
		{"one that lacks the last", document("machine-links"), all, ErrTooOld, ": it has no restore-check"},
		{"one that lacks both", document("clock-scale"), all, ErrTooOld, ": it has no machine-links, no restore-check"},
		{"one that has them to be read alone", strings.ReplaceAll(document(all...), "post", "get"), all, ErrTooOld,
			": it has no machine-links, no restore-check"},
		{"one of which nothing is needed", document("clock-scale"), nil, nil, ""},
		{"no document", "", all, errNotAPI, ""},
	} {
		err := startNode(t, answering(200, tc.answer)).Suits(t.Context(), tc.calls...)
		if !errors.Is(err, tc.want) || err != nil && err.Error() != tc.want.Error()+tc.lacks {
			t.Errorf("%s: %v, want %v%s", tc.name, err, tc.want, tc.lacks)
		}
	}
}

// A node that is attached keeps its client, and may come back with another tyto.
func TestClientSuitsAnew(t *testing.T) {
	t.Parallel()
	const act = `"/%s":{"post":{"operationId":"%[1]s"}}`
	links, take := fmt.Sprintf(act, MachineLinks), fmt.Sprintf(act, SnapshotTake)
	var document string
	documents := 0
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == getDocument.path {
			documents++
			fmt.Fprintf(w, `{"paths":{%s}}`, document)
		}
	})
	for i, run := range []struct {
		name, document string
		suits, does    error
	}{
		{"the first", links + "," + take, nil, ErrNoAct},
		{"a newer one", links + "," + take + "," + fmt.Sprintf(act, "new"), nil, nil},
		{"an older one", take, ErrTooOld, ErrNoAct},
	} {
		document = run.document
		if err := c.Suits(t.Context(), MachineLinks, SnapshotTake); !errors.Is(err, run.suits) {
			t.Errorf("%s: %v, want %v", run.name, err, run.suits)
		}
		if err := c.Do(t.Context(), Act{Name: "new"}); err != run.does {
			t.Errorf("%s: a new act gives %v, want %v", run.name, err, run.does)
		}
		if documents != i+1 {
			t.Errorf("%s: %d reads of the document", run.name, documents)
		}
	}
}

func TestClientReadsDocumentOnce(t *testing.T) {
	t.Parallel()
	var documents, acts atomic.Int32
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != getDocument.path:
			acts.Add(1)
		case documents.Add(1) == 1:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			io.WriteString(w, testDocument)
		}
	})
	if err := c.Do(t.Context(), Act{Name: "clock-scale"}); err != errNotAPI {
		t.Fatalf("with no document: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := c.Do(t.Context(), Act{Name: "clock-scale"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if d, a := documents.Load(), acts.Load(); d != 2 || a != 8 {
		t.Errorf("%d reads of the document and %d acts, want 2 and 8", d, a)
	}
}

var wrongShapes = []struct{ call, body string }{
	{"status", `{"seed":"0a"}`},
	{"status", `{"runValidity":7}`},
	{"status", `{"runValidity":{},"captures":[{"name":"a"}]}`},
	{"snapshot", `{"format":1`},
	{"snapshot", `null`},
	{"snapshot", `[7]`},
	{"taken", ` null`},
	{"clock", ``},
	{"clock", `<html>`},
	{"clock", `null`},
	{"clock", `[]`},
	{"clock", `{"now":"2026-03-04T12:00:00Z"}`},
	{"clock", `{"now":"noon","scale":1}`},
	{"clock", `{"now":"2026-03-04T12:00:00Z","scale":null}`},
	{"clock", `{"now":"2026-03-04T12:00:00Z","scale":1} {}`},
	{"machine", `{"now":"2026-03-04T12:00:00Z","life":0,"seq":-1,"state":[]}`},
	{"machine", `{"now":"2026-03-04T12:00:00Z","life":0,"seq":1,"state":[{"value":"on"}]}`},
	{"machine-changes", `{"now":"2026-03-04T12:00:00Z","life":0,"seq":1,"more":false,"changes":[]}`},
	{"machine-changes", `{"now":"2026-03-04T12:00:00Z","life":0,"seq":1,"whole":true,"more":false,` +
		`"changes":[{"seq":1,"key":"a"}]}`},
	{"alarms", `{"alarms":[]}`},
	{"controller-clocks", `[{"controller":"bmc"}]`},
	{"schedule", `{"entries":[{"id":1,"act":"level","due":"2026-03-04T12:00:00Z"}]}`},
	{"schedule-add", `{"id":1}`},
	{"do", `{"paths":{}}`},
	{"do", `{"paths":{"/x":{"no method":{"operationId":"clock-scale"}}}}`},
	{"do-answered", testDocument + "}"},
}

func TestClientWrongShape(t *testing.T) {
	t.Parallel()
	for _, tc := range wrongShapes {
		t.Run(tc.call+tc.body, func(t *testing.T) {
			got, err := readCalls[tc.call](t.Context(), startNode(t, answering(http.StatusOK, tc.body)))
			if err != errNotAPI {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

// Each of these has just what the client needs, so without any member of it it is no answer.
func TestClientNeedsEach(t *testing.T) {
	t.Parallel()
	const at = `"2026-03-04T12:00:00Z"`
	for call, body := range map[string]string{
		"status":  `{"runValidity":{},"captures":[{"name":"a","digest":"b"}]}`,
		"clock":   `{"now":` + at + `,"scale":1}`,
		"machine": `{"now":` + at + `,"life":1,"seq":1,"state":[{"key":"a"}]}`,
		"machine-changes": `{"now":` + at + `,"life":1,"seq":1,"whole":true,"changes":[{"seq":1,"at":` + at +
			`,"key":"a"}],"more":false,"seed":"s"}`,
		"alarms":            `[{"name":"out","when":{},"of":"platform","parts":[]}]`,
		"controller-clocks": `[{"controller":"bmc","now":` + at + `}]`,
		"schedule":          `{"entries":[{"id":1,"act":"a","due":` + at + `,"state":"fired"}]}`,
		"schedule-add":      `{"id":1,"due":` + at + `}`,
	} {
		gives := func(body string) error {
			_, err := readCalls[call](t.Context(), startNode(t, answering(http.StatusOK, body)))
			return err
		}
		if err := gives(body); err != nil {
			t.Errorf("%s: %v", call, err)
		}
		for _, m := range regexp.MustCompile(`"(\w+)":[^\[]`).FindAllStringSubmatchIndex(body, -1) {
			name := body[m[2]:m[3]]
			without := body[:m[2]] + "other" + body[m[3]:]
			want := errNotAPI
			if name == "more" || name == "seed" {
				want = ErrTooOld
			}
			if err := gives(without); !errors.Is(err, want) {
				t.Errorf("%s without %s: %v, want %v", call, name, err, want)
			}
		}
	}
}

var refusals = []struct {
	name   string
	status int
	body   string
	want   *Refusal // nil for no answer
}{
	{"400 with its reason", 400, `{"reason":"bad-body"}`, &Refusal{Status: 400, Reason: "bad-body"}},
	{"409 with the longest reason", 409, `{"reason":"` + strings.Repeat("a", 48) + `"}`,
		&Refusal{Status: 409, Reason: strings.Repeat("a", 48)}},
	{"reason too long", 400, `{"reason":"` + strings.Repeat("a", 49) + `"}`, &Refusal{Status: 400}},
	{"reason that is no word", 400, `{"reason":"bad\npassword"}`, &Refusal{Status: 400}},
	{"reason that ends its line", 400, `{"reason":"bad\n"}`, &Refusal{Status: 400}},
	{"500 with no body", 500, ``, nil},
	{"503 with another body", 503, `{"error":"x"}`, nil},
	{"503 with its reason", 503, `{"reason":"starting"}`, &Refusal{Status: 503, Reason: "starting"}},
	{"redirect", 302, `{"reason":"elsewhere"}`, nil},
}

func TestClientRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			_, err := startNode(t, answering(tc.status, tc.body)).Clock(t.Context())
			got, refused := err.(*Refusal)
			if tc.want == nil && err != errNotAPI || tc.want != nil && (!refused || *got != *tc.want) {
				t.Errorf("got %#v, want %+v", err, tc.want)
			}
		})
	}
}

// A node that refuses the token is told from one that is away, and yet did nothing that it was asked for.
func TestClientWithAnotherToken(t *testing.T) {
	t.Parallel()
	const right = "a-token-of-the-node"
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+right {
				w.WriteHeader(status)
				io.WriteString(w, `{"reason":"a-secret"}`)
				return
			}
			io.WriteString(w, `{"now":"2026-03-04T12:00:00Z","scale":1}`)
		}))
		defer node.Close()
		var token atomic.Value
		token.Store("another-token")
		c, err := Dial(strings.TrimPrefix(node.URL, "http://"), func() string { return token.Load().(string) })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Clock(t.Context()); err != ErrToken {
			t.Errorf("with %d it is %v", status, err)
		}
		token.Store(right)
		if _, err := c.Clock(t.Context()); err != nil {
			t.Errorf("with the token of now it is %v", err)
		}
	}
}

func TestClientCapsAnswer(t *testing.T) {
	t.Parallel()
	const whole = `{"now":"2026-03-04T12:00:00Z","scale":1}`
	for _, tc := range []struct {
		name string
		size int
		want error
	}{{"at the cap", MaxAnswer, nil}, {"over it", MaxAnswer + 1, ErrTooBig}} {
		t.Run(tc.name, func(t *testing.T) {
			c := startNode(t, answering(http.StatusOK, whole+strings.Repeat(" ", tc.size-len(whole))))
			if _, err := c.Clock(t.Context()); err != tc.want {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestClientLeavesEndlessAnswer(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	c := startNode(t, func(w http.ResponseWriter, _ *http.Request) {
		defer close(ended)
		for chunk := make([]byte, 1<<20); ; {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	if _, err := c.Clock(t.Context()); err != ErrTooBig {
		t.Error(err)
	}
	await.Within(t, ended, "the end")
}

func TestClientCutOff(t *testing.T) {
	t.Parallel()
	t.Run("nobody there", func(t *testing.T) {
		// A port that was free a moment ago may be another server's by now.
		if _, err := dialTo(t, "127.0.0.1:1").Clock(t.Context()); !errors.Is(err, errUnreachable) {
			t.Error(err)
		}
	})
	t.Run("no such socket", func(t *testing.T) {
		if _, err := dialTo(t, "unix:"+filepath.Join(t.TempDir(), "s")).Clock(t.Context()); !errors.Is(err, errUnreachable) {
			t.Error(err)
		}
	})
	t.Run("half an answer", func(t *testing.T) {
		c := startNode(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, `{"now":"2026-03-04T12:00:00Z","scale":1}`)
		})
		if _, err := c.Clock(t.Context()); err != ErrNoAnswer {
			t.Error(err)
		}
	})
}

// hangingNode is a node that never ends its answer, and what says that it was asked.
func hangingNode(t *testing.T, start string) (*Client, <-chan struct{}) {
	t.Helper()
	asked, over := make(chan struct{}, 1), make(chan struct{})
	c := startNode(t, func(w http.ResponseWriter, _ *http.Request) {
		if start != "" {
			io.WriteString(w, start)
			w.(http.Flusher).Flush()
		}
		asked <- struct{}{}
		<-over
	})
	t.Cleanup(func() { close(over) })
	return c, asked
}

func TestClientGivesUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, start string }{{"before the answer", ""}, {"within it", `{"now":`}} {
		t.Run(tc.name, func(t *testing.T) {
			c, asked := hangingNode(t, tc.start)
			driven := clock.NewDriven(noon)
			c.clock = driven
			done := make(chan error, 1)
			go func() { _, err := c.Clock(context.Background()); done <- err }()
			await.Within(t, asked, "the request")
			driven.Advance(defaultLimit - 1)
			select {
			case err := <-done:
				t.Fatalf("gave up early: %v", err)
			default:
			}
			driven.Advance(1)
			if err := await.Within(t, done, "the answer"); err != errLate {
				t.Error(err)
			}
		})
	}
}

// The client's own limit is for a caller that has none, and ends with the call.
func TestClientLimit(t *testing.T) {
	t.Parallel()
	driven := clock.NewDriven(noon)
	during := make(chan int, 1)
	c := startNode(t, func(http.ResponseWriter, *http.Request) { during <- driven.Waiters() })
	c.clock = driven
	late, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	for _, tc := range []struct {
		ctx  context.Context
		want int
	}{{t.Context(), 1}, {late, 0}} {
		if err := c.Cancel(tc.ctx, 1); err != nil {
			t.Fatal(err)
		}
		if n, after := await.Within(t, during, "the waiters"), driven.Waiters(); n != tc.want || after != 0 {
			t.Errorf("%d timers during the call and %d after it, want %d and 0", n, after, tc.want)
		}
	}
}

func TestClientDeadlineOfCaller(t *testing.T) {
	t.Parallel()
	c, _ := hangingNode(t, "")
	c.clock = clock.NewDriven(noon)
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if _, err := c.Clock(ctx); err != errLate {
		t.Error(err)
	}
}

func TestClientCancelled(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"clock", "do"} {
		t.Run(call, func(t *testing.T) {
			c, asked := hangingNode(t, "")
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { _, err := readCalls[call](ctx, c); done <- err }()
			await.Within(t, asked, "the request")
			cancel()
			if err := await.Within(t, done, "the answer"); err != context.Canceled {
				t.Error(err)
			}
		})
	}
}

// One caller's slow read of the document does not hold another that gives up.
func TestClientCancelledBehindDocument(t *testing.T) {
	t.Parallel()
	c, asked := hangingNode(t, "")
	first, stop := context.WithCancel(t.Context())
	done := make(chan error, 2)
	go func() { done <- c.Do(first, Act{Name: "clock-scale"}) }()
	await.Within(t, asked, "the request")
	second, cancel := context.WithCancel(t.Context())
	cancel()
	go func() { done <- c.Do(second, Act{Name: "clock-scale"}) }()
	if err := await.Within(t, done, "the answer"); err != context.Canceled || first.Err() != nil {
		t.Error(err)
	}
	stop()
	await.Within(t, done, "the answer")
}

func TestClientKeepsConnections(t *testing.T) {
	t.Parallel()
	const atOnce = 8
	var opened atomic.Int32
	came, answered := make(chan struct{}), make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == getDocument.path {
			io.WriteString(w, testDocument)
			return
		}
		came <- struct{}{}
		<-answered
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"reason":"conflict"}`+strings.Repeat(" ", 1<<20))
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	s.Start()
	defer s.Close()
	c := dialTo(t, s.Listener.Addr().String())
	for range 3 {
		var wg sync.WaitGroup
		for range atOnce {
			wg.Go(func() {
				var r *Refusal
				if err := c.Do(t.Context(), Act{Name: "clock-scale"}); !errors.As(err, &r) {
					t.Error(err)
				}
			})
		}
		for range atOnce {
			await.Within(t, came, "the next request")
		}
		for range atOnce {
			answered <- struct{}{}
		}
		wg.Wait()
	}
	if n := opened.Load(); n != atOnce {
		t.Errorf("%d connections, want %d", n, atOnce)
	}
}

func TestClientUnixSocket(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &httptest.Server{Listener: l, Config: &http.Server{
		Handler: answering(http.StatusOK, `{"now":"2026-03-04T12:00:00.123456789Z","scale":2}`)}}
	s.Start()
	defer s.Close()
	if got, err := dialTo(t, "unix:"+path).Clock(t.Context()); err != nil || got != (Clock{Now: noon, Scale: 2}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestDialAddress(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"", "127.0.0.1", ":9443", "127.0.0.1:", "unix:", "unix:relative", "http://127.0.0.1:9443",
		"127.0.0.1:9443/x", "127.0.0.1:99999", "127.0.0.1:0", "h:not a port"} {
		if _, err := Dial(address, func() string { return testToken }); err != ErrAddress {
			t.Errorf("%q: %v", address, err)
		}
	}
}

func TestClientBodyNotJSON(t *testing.T) {
	t.Parallel()
	c := startNode(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("asked %s", requestText(r)) })
	bad := Act{Name: "clock-scale", Body: func() {}}
	_, scheduled := c.Schedule(t.Context(), noon, bad)
	_, never := c.Schedule(t.Context(), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Act{Name: "clock-scale"})
	// A body that the node could read in two ways, or not at all, is not sent either.
	twice := c.Restore(t.Context(), json.RawMessage(`{"a":1,"a":2}`))
	latin := c.Restorable(t.Context(), json.RawMessage("{\"a\":\"\xff\"}"))
	for i, err := range []error{c.Do(t.Context(), bad), scheduled, never, twice, latin, c.Restore(t.Context(),
		json.RawMessage(`{"a":`))} {
		if err != ErrBody {
			t.Error(i, err)
		}
	}
}

// A snapshot is the node's own. It comes as the node wrote it, and goes back without its spaces, every member, number and string
// meaning what it did.
func TestClientSnapshotReturns(t *testing.T) {
	t.Parallel()
	const taken = `{ "format": 1, "z": {"later": null, "count": 18446744073709551617}, "n": [1.0, -0, 1E+2, 1e400,
		0.1000000000000000055], "s": "\u0061\/<>&\u2028\ud83d\ude00" }`
	const sent = `{"format":1,"z":{"later":null,"count":18446744073709551617},"n":[1.0,-0,1E+2,1e400,0.1000000000000000055],` +
		`"s":"a/<>&\u2028\U0001F600"}`
	var got string
	c := startNode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, taken)
			return
		}
		body, _ := io.ReadAll(r.Body)
		got = string(body)
	})
	snapshot, err := c.Snapshot(t.Context())
	if err != nil || string(snapshot) != taken {
		t.Fatalf("got %s, %v", snapshot, err)
	}
	// The two characters that are written as escapes above stand for themselves on the wire.
	want := strings.NewReplacer(`\u2028`, "\u2028", `\U0001F600`, "\U0001F600").Replace(sent)
	if err := c.Restore(t.Context(), snapshot); err != nil || got != want {
		t.Errorf("sent %s, %v, want %s", got, err, want)
	}
}

// A path of the node's document goes on the node's address, so one that does not start with a slash would name another host.
func TestClientPathOfDocument(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"@elsewhere.invalid/x", "00", ""} {
		asked := 0
		c := startNode(t, func(w http.ResponseWriter, _ *http.Request) {
			asked++
			fmt.Fprintf(w, `{"paths":{%q:{"post":{"operationId":"clock-scale"}},"/b":{"post":{"operationId":"b"}}}}`, path)
		})
		if err := c.Do(t.Context(), Act{Name: "clock-scale"}); err != ErrNoAct || asked != 1 {
			t.Errorf("%q: %v after %d requests", path, err, asked)
		}
	}
}

func FuzzAnswer(f *testing.F) {
	for _, tc := range wrongShapes {
		f.Add(200, []byte(tc.body))
	}
	for _, tc := range refusals {
		f.Add(tc.status, []byte(tc.body))
	}
	f.Add(200, []byte(`{"now":"2026-03-04T12:00:00Z","life":1,"seq":1,"whole":true,"more":true,"scale":1,"id":1,`+
		`"due":"2026-03-04T12:00:00Z","runValidity":{},"state":[{"key":"a"}],`+
		`"changes":[{"seq":1,"at":"2026-03-04T12:00:00Z","key":"a"}],`+
		`"entries":[{"id":1,"act":"a","due":"2026-03-04T12:00:00Z","state":"fired"}]}`))
	f.Add(200, []byte(testDocument))
	f.Add(285, []byte(`{"paths":{"00":{"0":{"operationId":"clock-scale"}}}}`))
	f.Add(401, []byte("{}"))
	f.Add(403, []byte(`{"reason":"a-secret"}`))
	// One node and one client for all inputs: a connection of its own for each would leave the computer without ports.
	var answer atomic.Pointer[http.HandlerFunc]
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*answer.Load())(w, r) }))
	f.Cleanup(s.Close)
	node, err := Dial(s.Listener.Addr().String(), func() string { return testToken })
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if status < 200 || status > 599 {
			return
		}
		h := answering(status, string(body))
		answer.Store(&h)
		node.known = nil // the document is of this input too
		for name, call := range readCalls {
			got, err := call(t.Context(), node)
			denied := status == http.StatusUnauthorized || status == http.StatusForbidden
			var r *Refusal
			switch {
			case errors.As(err, &r):
				if denied || r.Status != status || r.Reason != word(r.Reason) {
					t.Errorf("%s: %#v", name, r)
				}
			case denied != (err == ErrToken), err != nil && !denied && err != errNotAPI && err != ErrNoAct &&
				!errors.Is(err, ErrTooOld):
				t.Errorf("%s: %d gave %v", name, status, err)
			}
			if err == nil && status >= 300 {
				t.Errorf("%s: %d gave %s", name, status, fmt.Sprint(got))
			}
		}
	})
}

func TestChangesOfAnOldTyto(t *testing.T) {
	t.Parallel()
	for _, has := range []string{`"more":false`, `"seed":"s"`} { // the other of the two is missing
		c := startNode(t, answering(200, `{"now":"2026-03-04T12:00:00Z","life":0,"seq":0,"whole":true,"changes":[],`+has+`}`))
		if _, err := c.Changes(t.Context(), 0); !errors.Is(err, ErrTooOld) {
			t.Errorf("with %s alone Changes = %v, want %v", has, err, ErrTooOld)
		}
	}
}
