// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
)

// Fault is one protocol fault as the operator API reads and lists it. Its kind says which surface it is of.
type Fault struct {
	ID          int        `json:"id,omitempty"`
	Kind        string     `json:"kind"`
	NetFn       *uint8     `json:"netFn,omitempty"`
	Command     *uint8     `json:"command,omitempty"`
	Method      string     `json:"method,omitempty"`
	Path        string     `json:"path,omitempty"`
	Probability float64    `json:"probability"`
	Count       int        `json:"count,omitempty"`
	Window      *Window    `json:"window,omitempty"`
	Delay       string     `json:"delay,omitempty"`
	Code        *uint8     `json:"code,omitempty"`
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
	NetFn       *uint8      `json:"netFn,omitempty"`
	Command     *uint8      `json:"command,omitempty"`
	Code        *uint8      `json:"code,omitempty"`
}

type windowBody struct {
	After *string `json:"after,omitempty"`
	For   *string `json:"for,omitempty"`
}

// The shapes of a fault by kind, for the schema alone: a kind takes the members of its shape and no other. Each
// repeats the members every kind of its surface takes, since Huma reads no unexported embedded struct.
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
	ipmiLatency struct {
		Kind        string      `json:"kind"`
		Delay       string      `json:"delay" minLength:"1"`
		NetFn       *uint8      `json:"netFn,omitempty" maximum:"62" multipleOf:"2"`
		Command     *uint8      `json:"command,omitempty" maximum:"255" dependentRequired:"netFn"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	ipmiCode struct {
		Kind        string      `json:"kind"`
		Code        uint8       `json:"code" maximum:"255"`
		NetFn       *uint8      `json:"netFn,omitempty" maximum:"62" multipleOf:"2"`
		Command     *uint8      `json:"command,omitempty" maximum:"255" dependentRequired:"netFn"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	ipmiBytes struct {
		Kind        string      `json:"kind"`
		Bytes       *int        `json:"bytes,omitempty" minimum:"0" maximum:"247"`
		NetFn       *uint8      `json:"netFn,omitempty" maximum:"62" multipleOf:"2"`
		Command     *uint8      `json:"command,omitempty" maximum:"255" dependentRequired:"netFn"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
	ipmiPlain struct {
		Kind        string      `json:"kind"`
		NetFn       *uint8      `json:"netFn,omitempty" maximum:"62" multipleOf:"2"`
		Command     *uint8      `json:"command,omitempty" maximum:"255" dependentRequired:"netFn"`
		Probability *float64    `json:"probability,omitempty"`
		Count       *int        `json:"count,omitempty"`
		Window      *windowBody `json:"window,omitempty"`
	}
)

// faultShapes say which kinds take which shape.
var faultShapes = []struct {
	of    reflect.Type
	kinds []any
}{
	{reflect.TypeFor[faultLatency](), words2any([]https.Kind{https.Latency})},
	{reflect.TypeFor[faultStatus](), words2any([]https.Kind{https.Status})},
	{reflect.TypeFor[faultBytes](), words2any([]https.Kind{https.Truncate, https.Hang})},
	{reflect.TypeFor[faultPlain](), words2any([]https.Kind{https.Reset, https.TLS, https.Expire, https.StaleETag})},
	{reflect.TypeFor[ipmiLatency](), words2any([]ipmi.FaultKind{ipmi.FaultLatency})},
	{reflect.TypeFor[ipmiCode](), words2any([]ipmi.FaultKind{ipmi.FaultCode})},
	{reflect.TypeFor[ipmiBytes](), words2any([]ipmi.FaultKind{ipmi.FaultTruncate})},
	{reflect.TypeFor[ipmiPlain](), words2any([]ipmi.FaultKind{ipmi.FaultDrop, ipmi.FaultExpire})},
}

// Schema is a one-of by kind, each kind with the members it takes.
func (faultBody) Schema(r huma.Registry) *huma.Schema {
	out := &huma.Schema{Discriminator: &huma.Discriminator{PropertyName: "kind", Mapping: map[string]string{}}}
	for _, sh := range faultShapes {
		ref := r.Schema(sh.of, true, "")
		out.OneOf = append(out.OneOf, ref)
		for _, k := range sh.kinds {
			out.Discriminator.Mapping[k.(string)] = ref.Ref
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
func (s ipmiLatency) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}
func (s ipmiCode) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}
func (s ipmiBytes) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}
func (s ipmiPlain) TransformSchema(r huma.Registry, sc *huma.Schema) *huma.Schema {
	return kindEnum(sc, s)
}

// kindEnum sets the kinds of the shape v is as its kind member's words.
func kindEnum(sc *huma.Schema, v any) *huma.Schema {
	for _, sh := range faultShapes {
		if sh.of == reflect.TypeOf(v) {
			sc.Properties["kind"].Enum = sh.kinds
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

// rule is when the fault b asks for applies, and its delay.
func (b faultBody) rule() (r fault.Rule, delay time.Duration, err error) {
	r.Probability = 1
	if b.Probability != nil {
		r.Probability = *b.Probability
	}
	if b.Count != nil {
		r.Count = *b.Count
	}
	if b.Delay != nil {
		if delay, err = duration(*b.Delay); err != nil || delay == 0 {
			return r, 0, ErrBody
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
		r.After, errA = duration(after)
		r.For, errF = duration(span)
		if errA != nil || errF != nil {
			return r, 0, ErrBody
		}
	}
	return r, delay, nil
}

// fault is the fault b asks for: its members read, each in range, and only its own kind's set.
func (b faultBody) fault() (fault.Fault, error) {
	r, delay, err := b.rule()
	if err != nil || b.Bytes != nil && *b.Bytes < 0 {
		return nil, ErrBody
	}
	var f fault.Fault
	if strings.HasPrefix(b.Kind, "ipmi-") {
		f = b.ipmiFault(r, delay)
	} else {
		f = b.redfishFault(r, delay)
	}
	if !f.Valid() {
		return nil, ErrBody
	}
	return f, nil
}

func (b faultBody) ipmiFault(r fault.Rule, delay time.Duration) ipmi.Fault {
	f := ipmi.Fault{Kind: ipmi.FaultKind(b.Kind), NetFn: b.NetFn, Command: b.Command, Rule: r, Delay: delay}
	if b.Code != nil {
		f.Code = *b.Code
	}
	if b.Bytes != nil {
		f.Bytes = *b.Bytes
	}
	return f
}

func (b faultBody) redfishFault(r fault.Rule, delay time.Duration) https.Fault {
	f := https.Fault{Kind: https.Kind(b.Kind), Method: b.Method, Path: b.Path, Rule: r, Delay: delay}
	if b.Status != nil {
		f.Code = *b.Status
	}
	if b.RetryAfter != nil {
		f.RetryAfter = *b.RetryAfter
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
	case b.Bytes != nil:
		f.Bytes = *b.Bytes
	case f.Kind == https.Hang:
		f.Bytes = -1
	}
	return f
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

// clears registers the route that drops one of a table's rows by its id, or all of them.
func clears(bl *builder, op huma.Operation, all func() error, one func(int) error) {
	add(bl, op, maxActBytes, func(_ context.Context, in *named[clearBody]) (*ack, error) {
		switch {
		case in.Body.All != nil:
			return nil, all()
		case in.Body.ID != nil:
			return nil, one(*in.Body.ID)
		}
		return nil, ErrBody
	})
}

// cannotFail is f as a clear of every row that has no error to give.
func cannotFail(f func()) func() error {
	return func() error {
		f()
		return nil
	}
}

// listed is each fault as the API lists it.
func listed(ls []fault.Listed) []Fault {
	out := make([]Fault, 0, len(ls))
	for _, l := range ls {
		var o Fault
		switch f := l.Fault.(type) {
		case https.Fault:
			o = redfishListed(f)
		case ipmi.Fault:
			o = ipmiListed(f)
		}
		r := l.Fault.When()
		o.ID, o.Probability, o.Count, o.Added, o.Applied, o.Holding = l.ID, r.Probability, r.Count, new(l.Added), l.Applied,
			l.Holding
		if r.After != 0 || r.For != 0 {
			o.Window = &Window{After: span(r.After), For: span(r.For)}
		}
		out = append(out, o)
	}
	return out
}

// span is d as the API lists it, which leaves out none.
func span(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}

func ipmiListed(f ipmi.Fault) Fault {
	o := Fault{Kind: string(f.Kind), NetFn: f.NetFn, Command: f.Command, Delay: span(f.Delay)}
	if f.Kind == ipmi.FaultCode {
		o.Code = &f.Code
	}
	if f.Kind == ipmi.FaultTruncate {
		o.Bytes = &f.Bytes
	}
	return o
}

func redfishListed(f https.Fault) Fault {
	o := Fault{Kind: string(f.Kind), Method: f.Method, Path: f.Path, Delay: span(f.Delay), Status: f.Code,
		RetryAfter: f.RetryAfter, Body: string(f.Body)}
	if f.Body == https.GivenBody {
		o.Given = new(string(f.Given))
	}
	if f.Kind == https.Truncate || f.Kind == https.Hang && f.Bytes >= 0 {
		o.Bytes = &f.Bytes
	}
	return o
}
