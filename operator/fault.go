// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"errors"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/view/https"
)

// Fault is one protocol fault as the operator API reads and lists it.
type Fault struct {
	ID          int        `json:"id,omitempty"`
	Kind        string     `json:"kind"`
	Method      string     `json:"method,omitempty"`
	Path        string     `json:"path,omitempty"`
	Probability float64    `json:"probability"`
	Count       int        `json:"count,omitempty"`
	Window      *Window    `json:"window,omitempty"`
	Delay       string     `json:"delay,omitempty"`
	Status      int        `json:"status,omitempty"`
	RetryAfter  string     `json:"retryAfter,omitempty"`
	Body        string     `json:"body,omitempty"`
	Given       *string    `json:"given,omitempty"`
	Bytes       *int       `json:"bytes,omitempty"`
	Added       *time.Time `json:"added,omitempty"`
	Applied     int        `json:"applied"`
	Holding     int        `json:"holding"`
}

// Window is when a fault applies, as Go durations from when it was added.
type Window struct {
	After string `json:"after,omitempty"`
	For   string `json:"for,omitempty"`
}

// ErrBody is the answer to a body an act does not take.
var ErrBody = errors.New("operator: not the body this route takes")

// faultBody is the body of an added fault, whatever its kind: the schema holds which members each kind takes.
type faultBody struct {
	Kind        string      `json:"kind"`
	Method      string      `json:"method,omitempty"`
	Path        string      `json:"path,omitempty"`
	Probability *float64    `json:"probability,omitempty"`
	Count       *int        `json:"count,omitempty"`
	Window      *windowBody `json:"window,omitempty"`
	Delay       *string     `json:"delay,omitempty"`
	Status      *int        `json:"status,omitempty"`
	RetryAfter  *string     `json:"retryAfter,omitempty"`
	Body        *string     `json:"body,omitempty"`
	Given       *string     `json:"given,omitempty"`
	Bytes       *int        `json:"bytes,omitempty"`
}

type windowBody struct {
	After *string `json:"after,omitempty"`
	For   *string `json:"for,omitempty"`
}

// The shapes of a fault by kind, for the schema alone: a kind takes the members of its shape and no other. Each
// repeats the members every kind takes, since Huma reads no unexported embedded struct.
type (
	faultLatency struct {
		Kind        string      `json:"kind"`
		Delay       string      `json:"delay" minLength:"1"`
		Method      string      `json:"method,omitempty"`
		Path        string      `json:"path,omitempty"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	faultStatus struct {
		Kind        string      `json:"kind"`
		Status      int         `json:"status" minimum:"200" maximum:"599"`
		RetryAfter  *string     `json:"retryAfter,omitempty"`
		Body        *string     `json:"body,omitempty"`
		Given       *string     `json:"given,omitempty"`
		Method      string      `json:"method,omitempty"`
		Path        string      `json:"path,omitempty"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	faultBytes struct {
		Kind        string      `json:"kind"`
		Bytes       *int        `json:"bytes,omitempty" minimum:"0"`
		Method      string      `json:"method,omitempty"`
		Path        string      `json:"path,omitempty"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	faultPlain struct {
		Kind        string      `json:"kind"`
		Method      string      `json:"method,omitempty"`
		Path        string      `json:"path,omitempty"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
)

// faultShapes say which kinds take which shape.
var faultShapes = []struct {
	of    reflect.Type
	kinds []https.Kind
}{
	{reflect.TypeFor[faultLatency](), []https.Kind{https.Latency}},
	{reflect.TypeFor[faultStatus](), []https.Kind{https.Status}},
	{reflect.TypeFor[faultBytes](), []https.Kind{https.Truncate, https.Hang}},
	{reflect.TypeFor[faultPlain](), []https.Kind{https.Reset, https.TLS, https.Expire, https.StaleETag}},
}

// Schema is a one-of by kind, each kind with the members it takes.
func (faultBody) Schema(r huma.Registry) *huma.Schema {
	out := &huma.Schema{Discriminator: &huma.Discriminator{PropertyName: "kind", Mapping: map[string]string{}}}
	for _, sh := range faultShapes {
		ref := r.Schema(sh.of, true, "")
		out.OneOf = append(out.OneOf, ref)
		for _, k := range sh.kinds {
			out.Discriminator.Mapping[string(k)] = ref.Ref
		}
	}
	return out
}

func (s faultLatency) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}
func (s faultStatus) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	sc.Properties["body"].Enum = words2any(https.StatusBodies())
	return kindEnum(sc, s)
}
func (s faultBytes) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}
func (s faultPlain) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}

// kindEnum sets the kinds of the shape v is as its kind member's words.
func kindEnum(sc *huma.Schema, v any) *huma.Schema {
	for _, sh := range faultShapes {
		if sh.of == reflect.TypeOf(v) {
			sc.Properties["kind"].Enum = words2any(sh.kinds)
		}
	}
	return sc
}

func words2any[T ~string](ws []T) []any {
	out := make([]any, len(ws))
	for i, w := range ws {
		out[i] = string(w)
	}
	return out
}

// duration reads a non-negative Go duration; none is zero.
func duration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, ErrBody
	}
	return d, nil
}

// fault is the fault b asks for: its members read, each in range, and only its own kind's set.
func (b faultBody) fault() (https.Fault, error) {
	f := https.Fault{Kind: https.Kind(b.Kind), Method: b.Method, Path: b.Path, Probability: 1}
	if b.Probability != nil {
		f.Probability = *b.Probability
	}
	if b.Count != nil {
		f.Count = *b.Count
	}
	if b.Status != nil {
		f.Code = *b.Status
	}
	if b.RetryAfter != nil {
		f.RetryAfter = *b.RetryAfter
	}
	var err error
	if b.Delay != nil {
		if f.Delay, err = duration(*b.Delay); err != nil || f.Delay == 0 {
			return https.Fault{}, ErrBody
		}
	}
	if b.Window != nil {
		var after, span string
		if b.Window.After != nil {
			after = *b.Window.After
		}
		if b.Window.For != nil {
			span = *b.Window.For
		}
		errA, errF := error(nil), error(nil)
		f.After, errA = duration(after)
		f.For, errF = duration(span)
		if errA != nil || errF != nil {
			return https.Fault{}, ErrBody
		}
	}
	if f.Kind == https.Status {
		f.Body = https.ErrorBody
	}
	if b.Body != nil {
		f.Body = https.StatusBody(*b.Body)
	}
	if b.Given != nil {
		f.Given = []byte(*b.Given)
	}
	switch {
	case b.Bytes != nil && *b.Bytes < 0:
		return https.Fault{}, ErrBody
	case b.Bytes != nil:
		f.Bytes = *b.Bytes
	case f.Kind == https.Hang:
		f.Bytes = -1
	}
	if !https.Valid(f) {
		return https.Fault{}, ErrBody
	}
	return f, nil
}

// clearBody is which faults to clear: one by its id, or all.
type clearBody struct {
	ID  *int  `json:"id,omitempty"`
	All *bool `json:"all,omitempty"`
}

type (
	clearByID struct {
		ID int `json:"id" minimum:"1"`
	}
	clearByAll struct {
		All bool `json:"all" enum:"true"`
	}
)

// Schema is a one-of: an id, or all and nothing else.
func (clearBody) Schema(r huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{r.Schema(reflect.TypeFor[clearByID](), true, ""),
		r.Schema(reflect.TypeFor[clearByAll](), true, "")}}
}

// listed is each fault as the API lists it.
func listed(ls []https.Listed) []Fault {
	out := make([]Fault, 0, len(ls))
	for _, l := range ls {
		f := l.Fault
		added := l.Added
		o := Fault{ID: l.ID, Kind: string(f.Kind), Method: f.Method, Path: f.Path, Probability: f.Probability,
			Count: f.Count, Status: f.Code, RetryAfter: f.RetryAfter, Body: string(f.Body), Added: &added,
			Applied: l.Applied, Holding: l.Holding}
		if f.After != 0 || f.For != 0 {
			o.Window = &Window{}
			if f.After != 0 {
				o.Window.After = f.After.String()
			}
			if f.For != 0 {
				o.Window.For = f.For.String()
			}
		}
		if f.Delay != 0 {
			o.Delay = f.Delay.String()
		}
		if f.Body == https.GivenBody {
			g := string(f.Given)
			o.Given = &g
		}
		if f.Kind == https.Truncate || f.Kind == https.Hang && f.Bytes >= 0 {
			b := f.Bytes
			o.Bytes = &b
		}
		out = append(out, o)
	}
	return out
}
