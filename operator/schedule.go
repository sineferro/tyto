// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// The states of a schedule entry. A pending entry is one whose act has not answered yet, and a cancelled one never
// fires.
const (
	StatePending   = "pending"
	StateFired     = "fired"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
)

// MaxAfter is the longest an entry may wait.
const MaxAfter = 30 * 24 * time.Hour

// Entry is one entry of a node's schedule: an act of the operator API, given ahead of time with when it falls due.
// Times are on the node clock; Status and At are none until the entry has fired.
type Entry struct {
	ID     int             `json:"id"`
	Act    string          `json:"act"`
	Body   json.RawMessage `json:"body"`
	Due    time.Time       `json:"due"`
	State  string          `json:"state"`
	Status int             `json:"status,omitempty"` // what the act answered
	Reason string          `json:"reason,omitempty"` // the reason it gave, where it was refused and gave one
	At     *time.Time      `json:"at,omitempty"`     // when it fired
}

// Scheduled is a node's schedule as the API lists it: by due, then id; the entries finished beyond what the node keeps
// are counted in Dropped.
type Scheduled struct {
	Now     time.Time `json:"now"`
	Entries []Entry   `json:"entries"`
	Dropped int       `json:"dropped"`
}

// Schedule is a node's schedule, as the operator adds to it, clears it and reads it. Add holds an act for a wait and
// AddAt for an instant of the node clock, at once where that has gone by, and refused where it is over MaxAfter ahead.
// Each answers ErrConflict where the node holds no more, and Cancel for an entry that is no longer pending; any other
// error is a request refused.
type Schedule interface {
	Add(after time.Duration, act string, body []byte) (id int, due time.Time, err error)
	AddAt(at time.Time, act string, body []byte) (id int, due time.Time, err error)
	Cancel(id int) error
	CancelAll()
	List() Scheduled
}

// scheduleBody is an entry as the operator adds it, with one of After and At.
type scheduleBody struct {
	After *string        `json:"after,omitempty" minLength:"1"`
	At    *time.Time     `json:"at,omitempty"`
	Act   string         `json:"act" minLength:"1"`
	Body  jsontext.Value `json:"body"`
}

// scheduleAdded is the answer to an add: the id its entry is cleared by, and when it falls due.
type scheduleAdded struct {
	ID  int       `json:"id"`
	Due time.Time `json:"due"`
}

func (scheduleBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["body"] = &huma.Schema{Type: huma.TypeObject}
	return s
}

func (Entry) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["body"] = &huma.Schema{Type: huma.TypeObject}
	s.Properties["state"].Enum = []any{StatePending, StateFired, StateFailed, StateCancelled}
	return s
}

// theVocabulary is vocab, for the code the registration list reaches: vocab is built from that list, and a variable
// that names it there is an initialisation cycle. It is built when first used, as vocab is.
var theVocabulary func() *vocabulary

func init() { theVocabulary = vocab }

// entry is how b's act is added, once the node could carry it out: a wait within bounds or an instant, an act that this
// API holds and an entry may name, and a body the act takes. The advance of the clock and the changes to the schedule
// are the acts an entry may not name, as one would fire inside what fires it.
func (bl *builder) entry(b scheduleBody) (add func(Schedule) (int, time.Time, error), err error) {
	switch {
	case (b.After == nil) == (b.At == nil):
		return nil, ErrBody
	case b.At != nil:
		add = func(s Schedule) (int, time.Time, error) { return s.AddAt(*b.At, b.Act, b.Body) }
	default:
		after, err := time.ParseDuration(*b.After)
		if err != nil || after < 0 {
			return nil, ErrBody
		}
		if after > MaxAfter {
			return nil, Invalid("too-late") // as an instant that far ahead is
		}
		add = func(s Schedule) (int, time.Time, error) { return s.Add(after, b.Act, b.Body) }
	}
	v := theVocabulary()
	a, ok := v.find(b.Act)
	r, held := bl.table[a.Path]
	if !ok || !held || r.method != a.Method || b.Act == "clock-advance" || b.Act == "schedule-add" ||
		b.Act == "schedule-clear" {
		return nil, Invalid("no-act")
	}
	if served(v.handler, a, b.Body) != nil {
		return nil, ErrBody
	}
	return add, nil
}

func (bl *builder) schedule() {
	s := bl.b.Schedule
	if s == nil {
		return
	}
	add(bl, get("schedule"), 0, func(context.Context, *struct{}) (*reply[Scheduled], error) {
		l := s.List()
		if l.Entries == nil {
			l.Entries = []Entry{}
		}
		return &reply[Scheduled]{l}, nil
	})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "schedule/add"}, maxActBytes,
		func(_ context.Context, in *named[scheduleBody]) (*reply[scheduleAdded], error) {
			add, err := bl.entry(in.Body)
			if err != nil {
				return nil, err
			}
			id, due, err := add(s)
			if err != nil {
				return nil, err
			}
			return &reply[scheduleAdded]{scheduleAdded{id, due}}, nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "schedule/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				s.CancelAll()
				return nil, nil
			case in.Body.ID != nil:
				return nil, s.Cancel(*in.Body.ID)
			}
			return nil, ErrBody
		})
}

// Do sends the act named to h, as a client bearing token does, and gives the status h answered, and the reason it gave
// where it refused with one. It is how a node makes one of its own entries through its own API: the entry is validated,
// serialised and answered as the same call from outside. ErrUnknownAct is a name that is no act, and nothing is sent.
func Do(h http.Handler, token, act string, body []byte) (status int, reason string, err error) {
	a, ok := theVocabulary().find(act)
	if !ok {
		return 0, "", ErrUnknownAct
	}
	return do(h, token, a, body)
}

// do sends body at a's method and path to h with token, and gives the status h wrote, none included, and the reason.
func do(h http.Handler, token string, a Act, body []byte) (int, string, error) {
	r, err := http.NewRequestWithContext(context.Background(), a.Method, a.Path, bytes.NewReader(body))
	if err != nil {
		return 0, "", ErrBody
	}
	r.ContentLength = int64(len(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := &answered{head: http.Header{}}
	h.ServeHTTP(w, r)
	return w.code, w.reason, nil
}
