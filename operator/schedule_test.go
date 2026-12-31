// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// scheduleCases are the bodies schedule-add reads, whether it takes them, and why it refuses those it does not.
var scheduleCases = []struct {
	name, body string
	ok         bool
	why        string // the reason of a refusal, bad-body where it is none
}{
	{"an act and its body", `{"after":"5m","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, true, ""},
	{"the longest wait", `{"after":"720h","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, true, ""},
	{"the shortest wait", `{"after":"1ns","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, true, ""},
	{"a body with space in it", `{"after":"1m","act":"machine-ac-loss","body":{ "feed" : "feed-a" }}`, true, ""},
	{"an act that is a level", `{"after":"1m","act":"level","body":{"bundle":"b2"}}`, true, ""},
	{"an act that gives a body", `{"after":"1m","act":"clock-scale","body":{"scale":2}}`, true, ""},
	{"an act that expects an image", `{"after":"1m","act":"update-expect","body":{"sha256":"` + strings.Repeat("ab", 32) +
		`","refuse":"x"}}`, true, ""},
	{"a write to a console", `{"after":"1m","act":"machine-console-write","body":{"computer":"host","text":"x"}}`, true, ""},
	{"a read of a console", `{"after":"1m","act":"machine-console","body":{"computer":"host"}}`, true, ""},
	{"a wait past the bound", `{"after":"720h0m0.000000001s","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false,
		"too-late"},
	{"a wait of none", `{"after":"0s","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, true, ""},
	{"a negative wait", `{"after":"-1m","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"a wait that is no duration", `{"after":"soon","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"an empty wait", `{"after":"","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"an instant", `{"at":"2026-01-02T03:04:05.5Z","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, true, ""},
	{"an instant with an offset", `{"at":"2026-01-02T03:04:05-05:00","act":"machine-ac-loss","body":{"feed":"feed-a"}}`,
		true, ""},
	{"a wait and an instant", `{"after":"1m","at":"2026-01-02T03:04:05Z","act":"machine-ac-loss","body":{"feed":"feed-a"}}`,
		false, ""},
	{"an instant with no zone", `{"at":"2026-01-02T03:04:05","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"an instant that is a wait", `{"at":"5m","act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"an instant that is a number", `{"at":1767322800,"act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"an act at an instant that is none", `{"at":"2026-01-02T03:04:05Z","act":"no-such-act","body":{}}`, false, "no-act"},
	{"no wait given", `{"act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"no act given", `{"after":"1m","body":{"feed":"feed-a"}}`, false, ""},
	{"no body given", `{"after":"1m","act":"machine-ac-loss"}`, false, ""},
	{"an act that is none", `{"after":"1m","act":"no-such-act","body":{}}`, false, "no-act"},
	{"the restore, which is no act", `{"after":"1m","act":"restore","body":{"format":1}}`, false, "no-act"},
	{"a read, which is no act", `{"after":"1m","act":"status","body":{}}`, false, "no-act"},
	{"an advance of the clock", `{"after":"1m","act":"clock-advance","body":{"by":"1m"}}`, false, "no-act"},
	{"an entry added", `{"after":"1m","act":"schedule-add","body":{"after":"1m","act":"level","body":{"bundle":"b2"}}}`,
		false, "no-act"},
	{"an entry cleared", `{"after":"1m","act":"schedule-clear","body":{"all":true}}`, false, "no-act"},
	{"a body the act refuses", `{"after":"1m","act":"machine-ac-loss","body":{"feed":""}}`, false, ""},
	{"a body of another act", `{"after":"1m","act":"machine-ac-loss","body":{"computer":"host"}}`, false, ""},
	{"a body with a member the act lacks", `{"after":"1m","act":"machine-ac-loss","body":{"feed":"feed-a","x":1}}`, false, ""},
	{"a body that is an empty object", `{"after":"1m","act":"machine-ac-loss","body":{}}`, false, ""},
	{"a body that is null", `{"after":"1m","act":"machine-ac-loss","body":null}`, false, ""},
	{"a body that is a list", `{"after":"1m","act":"machine-ac-loss","body":[]}`, false, ""},
	{"a body that is text", `{"after":"1m","act":"machine-ac-loss","body":"feed-a"}`, false, ""},
	{"an act that is a number", `{"after":"1m","act":1,"body":{"feed":"feed-a"}}`, false, ""},
	{"a wait that is a number", `{"after":60,"act":"machine-ac-loss","body":{"feed":"feed-a"}}`, false, ""},
	{"a body that repeats a member", `{"after":"1m","act":"machine-ac-loss","body":{"feed":"a","feed":"b"}}`, false, ""},
}

// planned is a schedule that holds what it is handed, and answers with what a test sets.
type planned struct {
	added   []plan
	cancels []int
	all     int
	list    bodies.Schedule
	refuse  error
	called  *int // notes each call, where the node is watched
}

func (p *planned) note() {
	if p.called != nil {
		*p.called++
	}
}

type plan struct {
	after time.Duration
	at    time.Time
	act   string
	body  string
}

func (p *planned) Add(after time.Duration, act string, body []byte) (int, time.Time, error) {
	p.note()
	if p.refuse != nil {
		return 0, time.Time{}, p.refuse
	}
	p.added = append(p.added, plan{after: after, act: act, body: string(body)})
	return len(p.added), noon.Add(after), nil
}

func (p *planned) AddAt(at time.Time, act string, body []byte) (int, time.Time, error) {
	p.note()
	if p.refuse != nil {
		return 0, time.Time{}, p.refuse
	}
	p.added = append(p.added, plan{at: at, act: act, body: string(body)})
	return len(p.added), at, nil
}

func (p *planned) Cancel(id int) error {
	p.note()
	if p.refuse != nil {
		return p.refuse
	}
	p.cancels = append(p.cancels, id)
	return nil
}

func (p *planned) CancelAll() { p.note(); p.all++ }

func (p *planned) List() bodies.Schedule { p.note(); return p.list }

// scheduling is a full backend whose schedule is p.
func scheduling(p *planned) operator.Backend {
	b := fullBackend(new(int))
	b.Schedule = p
	return b
}

func TestScheduleAdd(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-402", func(t *testing.T) {
		t.Run("each body is taken or refused, and a refusal never reaches the node", func(t *testing.T) {
			for _, c := range scheduleCases {
				p := &planned{}
				w := send(handler(secret, scheduling(p)), "POST", "/admin/v1/schedule/add", c.body)
				switch {
				case c.ok && (w.Code != 200 || len(p.added) != 1):
					t.Errorf("%s: %d with %d entries added, want 200 and one", c.name, w.Code, len(p.added))
				case !c.ok:
					want := c.why
					if want == "" {
						want = "bad-body"
					}
					if got := reasonOf(t, c.name, w, 400); got != want {
						t.Errorf("%s: the reason is %s, want %s", c.name, got, want)
					}
					if len(p.added) != 0 {
						t.Errorf("%s: the node was handed %+v", c.name, p.added)
					}
				}
			}
		})
		t.Run("the node is handed the wait, the act and the body as sent", func(t *testing.T) {
			p := &planned{}
			w := send(handler(secret, scheduling(p)), "POST", "/admin/v1/schedule/add",
				`{"after":"1h2m3s","act":"machine-ac-loss","body":{ "feed" : "feed-a" }}`)
			if w.Code != 200 || len(p.added) != 1 {
				t.Fatalf("add = %d, %d entries", w.Code, len(p.added))
			}
			got := p.added[0]
			if got.after != time.Hour+2*time.Minute+3*time.Second || got.act != "machine-ac-loss" ||
				got.body != `{ "feed" : "feed-a" }` {
				t.Errorf("handed %+v", got)
			}
			var back struct {
				ID  int       `json:"id"`
				Due time.Time `json:"due"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &back); err != nil || back.ID != 1 || !back.Due.Equal(noon.Add(got.after)) {
				t.Errorf("the answer %s (%v), want entry 1 due %v", w.Body, err, noon.Add(got.after))
			}
		})
		t.Run("the node is handed the instant as sent, and its answer says when the entry is due", func(t *testing.T) {
			p := &planned{}
			w := send(handler(secret, scheduling(p)), "POST", "/admin/v1/schedule/add",
				`{"at":"2026-01-02T03:04:05.25-05:00","act":"machine-ac-loss","body":{"feed":"feed-a"}}`)
			want := time.Date(2026, 1, 2, 8, 4, 5, 250e6, time.UTC)
			if w.Code != 200 || len(p.added) != 1 || !p.added[0].at.Equal(want) || p.added[0].act != "machine-ac-loss" {
				t.Fatalf("add = %d, handed %+v; want 200 and the instant %v", w.Code, p.added, want)
			}
			var back struct {
				Due time.Time `json:"due"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &back); err != nil || !back.Due.Equal(want) {
				t.Errorf("the answer %s (%v), want it due %v", w.Body, err, want)
			}
		})
		t.Run("a node that holds no such act refuses it", func(t *testing.T) {
			b := scheduling(&planned{})
			b.Act = nil
			h := handler(secret, b)
			refusedAs(t, "a machine act", send(h, "POST", "/admin/v1/schedule/add",
				`{"after":"1m","act":"machine-ac-loss","body":{"feed":"feed-a"}}`), 400)
			const scale = `{"after":"1m","act":"clock-scale","body":{"scale":2}}`
			if w := send(h, "POST", "/admin/v1/schedule/add", scale); w.Code != 200 {
				t.Errorf("a clock act the node holds = %d, want 200", w.Code)
			}
		})
		t.Run("a node that is full answers 409, and one that cannot answer 500", func(t *testing.T) {
			for err, want := range map[error]int{operator.ErrConflict: 409, operator.ErrUnavailable: 500, errors.New("x"): 400} {
				w := send(handler(secret, scheduling(&planned{refuse: err})), "POST", "/admin/v1/schedule/add",
					`{"after":"1m","act":"machine-ac-loss","body":{"feed":"feed-a"}}`)
				refusedAs(t, err.Error(), w, want)
			}
		})
		t.Run("a node without a schedule has no such routes", func(t *testing.T) {
			b := fullBackend(new(int))
			b.Schedule = nil
			for _, r := range []struct{ method, path string }{{"GET", "schedule"}, {"POST", "schedule/add"},
				{"POST", "schedule/clear"}} {
				refusedAs(t, r.path, send(handler(secret, b), r.method, "/admin/v1/"+r.path, `{}`), 404)
			}
		})
	})
}

// The acts' vocabulary, which an entry is judged by, is built as the first node with a schedule starts, so that no add waits for
// it, and once for the nodes of a process. It is the process's, which a case running beside it could build: it runs alone.
func TestScheduleReady(t *testing.T) {
	operator.Forget()
	b := scheduling(&planned{})
	b.Schedule = nil
	handler(secret, b)
	if operator.Vocabulary() != nil {
		t.Error("a node without a schedule built the vocabulary that only a schedule needs")
	}
	handler(secret, scheduling(&planned{}))
	first := operator.Vocabulary()
	if first == nil {
		t.Fatal("a node with a schedule left the vocabulary to its first add")
	}
	handler(secret, scheduling(&planned{}))
	if operator.Vocabulary() != first {
		t.Error("a second node built a vocabulary of its own")
	}
}

func TestScheduleClear(t *testing.T) {
	t.Parallel()
	t.Run("the clear route", func(t *testing.T) {
		t.Run("an id clears one entry, and all clears every pending one", func(t *testing.T) {
			p := &planned{}
			h := handler(secret, scheduling(p))
			if w := send(h, "POST", "/admin/v1/schedule/clear", `{"id":7}`); w.Code != 204 || len(p.cancels) != 1 ||
				p.cancels[0] != 7 || p.all != 0 {
				t.Errorf("clear id = %d, cancels %v, all %d", w.Code, p.cancels, p.all)
			}
			if w := send(h, "POST", "/admin/v1/schedule/clear", `{"all":true}`); w.Code != 204 || p.all != 1 ||
				len(p.cancels) != 1 {
				t.Errorf("clear all = %d, cancels %v, all %d", w.Code, p.cancels, p.all)
			}
		})
		t.Run("a body that names neither, both, or neither truly is refused before the node", func(t *testing.T) {
			for _, body := range []string{`{}`, `{"id":1,"all":true}`, `{"id":0}`, `{"id":-1}`, `{"all":false}`, `{"id":"1"}`} {
				p := &planned{}
				refusedAs(t, body, send(handler(secret, scheduling(p)), "POST", "/admin/v1/schedule/clear", body), 400)
				if len(p.cancels) != 0 || p.all != 0 {
					t.Errorf("%s reached the node", body)
				}
			}
		})
		t.Run("an entry that cannot be cleared is a 409, and an unknown one a 400", func(t *testing.T) {
			refusedAs(t, "finished", send(handler(secret, scheduling(&planned{refuse: operator.ErrConflict})), "POST",
				"/admin/v1/schedule/clear", `{"id":1}`), 409)
			refusedAs(t, "unknown", send(handler(secret, scheduling(&planned{refuse: errors.New("x")})), "POST",
				"/admin/v1/schedule/clear", `{"id":1}`), 400)
		})
	})
}

func TestScheduleList(t *testing.T) {
	t.Parallel()
	t.Run("the list route", func(t *testing.T) {
		fired := noon.Add(time.Minute)
		p := &planned{list: bodies.Schedule{Now: noon, Dropped: 2, Entries: []bodies.ScheduleEntry{
			{ID: 1, Act: "machine-ac-loss", Body: json.RawMessage(`{"feed":"feed-a"}`), Due: fired, State: "fired", Status: 204,
				At: &fired},
			{ID: 2, Act: "level", Body: json.RawMessage(`{"bundle":"b2"}`), Due: noon.Add(time.Hour), State: "pending"}}}}
		w := send(handler(secret, scheduling(p)), "GET", "/admin/v1/schedule", "")
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("list = %d %q", w.Code, w.Header().Get("Content-Type"))
		}
		const want = `{"now":"2026-03-04T12:00:00Z","entries":[` +
			`{"id":1,"act":"machine-ac-loss","body":{"feed":"feed-a"},"due":"2026-03-04T12:01:00Z","state":"fired",` +
			`"status":204,"at":"2026-03-04T12:01:00Z"},` +
			`{"id":2,"act":"level","body":{"bundle":"b2"},"due":"2026-03-04T13:00:00Z","state":"pending"}],"dropped":2}`
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("list\n got %s\nwant %s", got, want)
		}
		t.Run("a schedule that holds nothing lists a list, not null", func(t *testing.T) {
			w := send(handler(secret, scheduling(&planned{list: bodies.Schedule{Now: noon}})), "GET", "/admin/v1/schedule", "")
			if got := strings.TrimSpace(w.Body.String()); got != `{"now":"2026-03-04T12:00:00Z","entries":[],"dropped":0}` {
				t.Errorf("list %s", got)
			}
		})
	})
}

// answering is a handler that answers every request with code, and notes it.
type answering struct {
	code   int
	method string
	path   string
	body   string
	auth   string
}

func (a *answering) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer
	_, _ = b.ReadFrom(r.Body)
	a.method, a.path, a.body, a.auth = r.Method, r.URL.Path, b.String(), r.Header.Get("Authorization")
	w.WriteHeader(a.code)
}

func TestDo(t *testing.T) {
	t.Parallel()
	t.Run("Do", func(t *testing.T) {
		t.Run("an act reaches the handler as a client sends it, but with no token, and its status is given", func(t *testing.T) {
			h := &answering{code: 204}
			got, _, err := operator.Do(h, "machine-ac-loss", []byte(`{"feed":"feed-a"}`))
			if err != nil || got != 204 || h.method != "POST" || h.path != "/admin/v1/machine/ac-loss" ||
				h.body != `{"feed":"feed-a"}` || h.auth != "" {
				t.Errorf("Do = %d, %v; the handler saw %s %s %q %q", got, err, h.method, h.path, h.body, h.auth)
			}
			h = &answering{code: 409}
			if got, _, err := operator.Do(h, "machine-ac-loss", []byte(`{}`)); err != nil || got != 409 {
				t.Errorf("a refusing handler: Do = %d, %v, want 409", got, err)
			}
		})
		t.Run("an act the API lacks is an error and sends nothing", func(t *testing.T) {
			h := &answering{code: 204}
			_, _, err := operator.Do(h, "restore", []byte(`{}`))
			if !errors.Is(err, operator.ErrUnknownAct) || h.path != "" {
				t.Errorf("Do restore = %v, handler saw %q", err, h.path)
			}
		})
		t.Run("a handler that writes a body and no head answers 200", func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) })
			if got, _, err := operator.Do(h, "clock-scale", []byte(`{"scale":2}`)); err != nil || got != 200 {
				t.Errorf("Do = %d, %v, want 200", got, err)
			}
		})
	})
}
