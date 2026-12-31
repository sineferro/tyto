// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/nodeapi/bodies"
)

// MaxAfter is the longest an entry may wait.
const MaxAfter = 30 * 24 * time.Hour

// Schedule is a node's schedule, as the operator adds to it, clears it and reads it. Add holds an act for a wait and
// AddAt for an instant of the node clock, at once where that has gone by, and refused where it is over MaxAfter ahead.
// Each answers ErrConflict where the node holds no more, and Cancel for an entry that is no longer pending; any other
// error is a request refused.
type Schedule interface {
	Add(after time.Duration, act string, body []byte) (id int, due time.Time, err error)
	AddAt(at time.Time, act string, body []byte) (id int, due time.Time, err error)
	Cancel(id int) error
	CancelAll()
	List() bodies.Schedule
}

type (
	// scheduleBody is an entry as the operator adds it.
	scheduleBody bodies.AddSchedule
	// scheduleEntry has the schema of a bodies.ScheduleEntry.
	scheduleEntry bodies.ScheduleEntry
)

func (scheduleBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema  { return ofAnAct(s) }
func (scheduleEntry) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema { return ofAnAct(s) }

// ofAnAct has the body be an object, whatever the act takes.
func ofAnAct(s *huma.Schema) *huma.Schema {
	s.Properties["body"] = &huma.Schema{Type: huma.TypeObject}
	return s
}

// entry is how b's act is added, once the node could carry it out: a wait within bounds or an instant, an act that this
// API holds and an entry may name, and a body the act takes.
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
	v := vocab()
	a, ok := v.find(b.Act)
	r, held := bl.table[a.Path][a.Method]
	if !ok || !held || r.alone {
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
	add(bl, get("schedule"), 0, func(context.Context, *struct{}) (*reply[bodies.Schedule], error) {
		l := s.List()
		l.Entries = some(l.Entries)
		return &reply[bodies.Schedule]{l}, nil
	})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "schedule/add", Metadata: map[string]any{unschedulable: true}},
		maxEntryBytes,
		func(_ context.Context, in *named[scheduleBody]) (*reply[bodies.ScheduleAdded], error) {
			add, err := bl.entry(in.Body)
			if err != nil {
				return nil, err
			}
			id, due, err := add(s)
			if err != nil {
				return nil, err
			}
			return &reply[bodies.ScheduleAdded]{bodies.ScheduleAdded{ID: id, Due: due}}, nil
		})
	op := post("schedule/clear")
	op.Metadata = map[string]any{unschedulable: true}
	clears(bl, op, cannotFail(s.CancelAll), s.Cancel)
}

// Do sends the act named to h, as a client does but bearing no token, and gives the status h answered, and the reason it gave
// where it refused with one. It is how a node makes one of its own entries through its own API: the entry is validated,
// serialised and answered as the same call from outside. ErrUnknownAct is a name that is no act, and nothing is sent.
func Do(h http.Handler, act string, body []byte) (status int, reason string, err error) {
	a, ok := vocab().find(act)
	if !ok {
		return 0, "", ErrUnknownAct
	}
	return do(h, a, body)
}

// do sends body at a's method and path to h as the program itself, and gives the status h wrote, none included, and the reason.
func do(h http.Handler, a Act, body []byte) (int, string, error) {
	ctx := withEverything(context.Background())
	r, err := http.NewRequestWithContext(ctx, a.Method, a.Path, bytes.NewReader(body))
	if err != nil {
		return 0, "", ErrBody
	}
	r.ContentLength = int64(len(body))
	w := &answered{head: http.Header{}}
	h.ServeHTTP(w, r)
	return w.code, w.reason, nil
}
