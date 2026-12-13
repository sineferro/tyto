// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Object is a JSON object, its members in the order written. A value is a string, a Number, a bool, nil, an Object
// or a []any.
type Object []Member

// Member is one member of an Object.
type Member struct {
	Name  string
	Value any
}

// Number is a JSON number, kept as written.
type Number string

// Expanded is a machine in one variant: each resource, failure and edit whose condition the variant meets, its
// bodies as JSON values.
type Expanded struct {
	*Oracle
	On        []string
	Resources []Res
	Failures  []Fail
	Edits     []Edit
}

// Res is one resource of an expanded machine.
type Res struct {
	Path, Style, Allow, Build, Version, Text, ContentType string
	HeaderTags                                            []string
	Body                                                  Object // nil for a collection or a text
	Collection                                            *Collection
}

// Fail is one failure of an expanded machine: its body as given, or its error form's when it gives neither a body nor
// an error.
type Fail struct {
	Path, Kind, Body string
	Status           int
	Error            *ErrorObject
}

// Edit is one host-off edit: the value at a pointer of a resource.
type Edit struct {
	Path, Pointer string
	Value         any
}

// Expand is the machine in the variant with the switches on turned on and the rest off.
func (m *Oracle) Expand(on []string) (*Expanded, error) {
	if slices.ContainsFunc(on, func(s string) bool { return !slices.Contains(m.Switches, s) }) {
		return nil, invalid("a switch the machine does not have")
	}
	return m.expand(on), nil
}

// expand is Expand of switches the machine has.
func (m *Oracle) expand(on []string) *Expanded {
	x := &Expanded{Oracle: m, On: slices.Clone(on)}
	holds := func(conds []string) bool {
		return !slices.ContainsFunc(conds, func(c string) bool {
			name, off := strings.CutPrefix(c, "!")
			return slices.Contains(on, name) == off
		})
	}
	for i := range m.Resources {
		r := &m.Resources[i]
		if !holds(r.When) {
			continue
		}
		out := Res{Path: r.Path, Style: r.Style, Allow: r.Allow, Build: r.Build, Version: r.Version, Text: r.Text,
			ContentType: r.ContentType, HeaderTags: r.HeaderTags, Collection: r.Collection}
		if r.Body.Kind != 0 {
			body, _ := value(&r.Body) // checked when the machine was read
			out.Body = body.(Object)
		}
		x.Resources = append(x.Resources, out)
	}
	for _, f := range m.Failures {
		if !holds(f.When) {
			continue
		}
		body := f.Body
		if body == "" && f.Error == nil {
			body = m.Errors[f.Form].Body
		}
		x.Failures = append(x.Failures, Fail{Path: f.Path, Kind: f.Form, Body: body, Status: f.Status, Error: f.Error})
	}
	if h := m.HostOff; h != nil {
		for i := range h.Edits {
			e := &h.Edits[i]
			if holds(e.When) {
				v, _ := value(&e.Value) // checked when the machine was read
				x.Edits = append(x.Edits, Edit{Path: e.Path, Pointer: e.Pointer, Value: v})
			}
		}
	}
	return x
}

// value is a body node as JSON: numbers as written, true, false, null, strings, and objects and lists of them.
func value(n *yaml.Node) (any, error) {
	switch n.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return nil, nil
		case "!!bool":
			if n.Value != "true" && n.Value != "false" {
				return nil, invalid("a boolean not written as JSON writes it")
			}
			return n.Value == "true", nil
		case "!!int", "!!float":
			if !jsonNumber.MatchString(n.Value) {
				return nil, invalid("a number not written as JSON writes it")
			}
			return Number(n.Value), nil
		}
		return n.Value, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, e := range n.Content {
			v, err := value(e)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := make(Object, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Kind != yaml.ScalarNode {
				return nil, invalid("a member name that is not text")
			}
			v, err := value(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			out = append(out, Member{n.Content[i].Value, v})
		}
		return out, nil
	}
	return nil, invalid("a body node of no JSON kind")
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// Object is the resource as its controller writes it, before encoding: a collection of its members, a body as given,
// or one under the head its schema's builder gives it, its type, id and Id, each where the body does not give it.
func (r Res) Object() Object {
	if c := r.Collection; c != nil {
		refs := make([]any, len(c.Members))
		for i, p := range c.Members {
			refs[i] = Object{{Name: "@odata.id", Value: p}}
		}
		obj := Object{{Name: "@odata.type", Value: "#" + c.Type + "." + c.Type}, {Name: "@odata.id", Value: r.Path},
			{Name: "Name", Value: c.Name}}
		if !c.Undescribed {
			obj = append(obj, Member{Name: "Description", Value: c.Name})
		}
		return append(obj, Member{Name: "Members@odata.count", Value: Number(fmt.Sprint(len(refs)))},
			Member{Name: "Members", Value: refs})
	}
	if r.Build == "" {
		return r.Body
	}
	has := func(name string) bool {
		return slices.ContainsFunc(r.Body, func(m Member) bool { return m.Name == name })
	}
	var head Object
	if !has("@odata.type") {
		head = append(head, Member{Name: "@odata.type", Value: "#" + r.Build + "." + r.Version + "." + r.Build})
	}
	if !has("@odata.id") {
		head = append(head, Member{Name: "@odata.id", Value: r.Path})
	}
	if !has("Id") {
		head = append(head, Member{Name: "Id", Value: r.Path[strings.LastIndexByte(r.Path, '/')+1:]})
	}
	return append(head, r.Body...)
}
