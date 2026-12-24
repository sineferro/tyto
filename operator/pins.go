// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller/pins"
)

// pinBody is a pin as the operator sends it: its controller, path and value, and its pointer or its metric entry.
// What the schema holds is which members go together; whether the pointer names anything is the node's to say.
type pinBody struct {
	Controller     string         `json:"controller"`
	Path           string         `json:"path"`
	Pointer        *string        `json:"pointer,omitempty"`
	MetricProperty *string        `json:"metricProperty,omitempty"`
	MetricID       *string        `json:"metricId,omitempty"`
	Value          jsontext.Value `json:"value"`
}

// targetBody is the target of a pin to clear: a pin's, with no value.
type targetBody struct {
	Controller     string  `json:"controller"`
	Path           string  `json:"path"`
	Pointer        *string `json:"pointer,omitempty"`
	MetricProperty *string `json:"metricProperty,omitempty"`
	MetricID       *string `json:"metricId,omitempty"`
}

func (t targetBody) target() pins.Target {
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	return pins.Target{Controller: t.Controller, Path: t.Path, Pointer: deref(t.Pointer),
		MetricProperty: deref(t.MetricProperty), MetricID: deref(t.MetricID)}
}

// The shapes of a pin and of a target, for the schema alone: a pointer, or a metric property with its id if any.
type (
	pinPointer struct {
		Controller string         `json:"controller" minLength:"1"`
		Path       string         `json:"path" minLength:"1"`
		Pointer    string         `json:"pointer"`
		Value      jsontext.Value `json:"value"`
	}
	pinMetric struct {
		Controller     string         `json:"controller" minLength:"1"`
		Path           string         `json:"path" minLength:"1"`
		MetricProperty string         `json:"metricProperty" minLength:"1"`
		MetricID       *string        `json:"metricId,omitempty"`
		Value          jsontext.Value `json:"value"`
	}
	targetPointer struct {
		Controller string `json:"controller" minLength:"1"`
		Path       string `json:"path" minLength:"1"`
		Pointer    string `json:"pointer"`
	}
	targetMetric struct {
		Controller     string  `json:"controller" minLength:"1"`
		Path           string  `json:"path" minLength:"1"`
		MetricProperty string  `json:"metricProperty" minLength:"1"`
		MetricID       *string `json:"metricId,omitempty"`
	}
)

// anyValue is a pin's value in the schema: any JSON value, null included.
func anyValue(s *huma.Schema) *huma.Schema {
	s.Properties["value"] = &huma.Schema{}
	return s
}

func (pinPointer) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema { return anyValue(s) }
func (pinMetric) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema  { return anyValue(s) }

func oneOf(r huma.Registry, shapes ...reflect.Type) *huma.Schema {
	out := &huma.Schema{}
	for _, t := range shapes {
		out.OneOf = append(out.OneOf, r.Schema(t, true, ""))
	}
	return out
}

func (pinBody) Schema(r huma.Registry) *huma.Schema {
	return oneOf(r, reflect.TypeFor[pinPointer](), reflect.TypeFor[pinMetric]())
}

func (targetBody) Schema(r huma.Registry) *huma.Schema {
	return oneOf(r, reflect.TypeFor[targetPointer](), reflect.TypeFor[targetMetric]())
}

func (bl *builder) pinned() {
	if bl.b.Pin != nil {
		add(bl, post("pins/set"), maxActBytes, func(_ context.Context, in *named[pinBody]) (*ack, error) {
			t := targetBody{in.Body.Controller, in.Body.Path, in.Body.Pointer, in.Body.MetricProperty, in.Body.MetricID}
			return nil, bl.b.Pin(pins.Pin{Target: t.target(), Value: json.RawMessage(in.Body.Value)})
		})
	}
	if bl.b.Unpin != nil {
		add(bl, post("pins/clear"), maxActBytes, func(_ context.Context, in *named[targetBody]) (*ack, error) {
			return nil, bl.b.Unpin(in.Body.target())
		})
	}
}
