// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish"
)

// Write is a write's body: each value it sets, in the order the body gives them.
type Write struct{ Props []Property }

// Property is one property a write sets: its JSON pointer and its value, raw, as the view's parse of the body gives it.
type Property = redfish.Property

// setProps is what w sets: every property of its body but the annotations, of the resource or of a property, which
// describe one and are never one of its properties.
func setProps(w *Write) []Property {
	if w == nil {
		return nil
	}
	var out []Property
	for _, p := range w.Props {
		if !annotated(p.Pointer) {
			out = append(out, p)
		}
	}
	return out
}

// parameters are the parameters of an action request: its properties, a parameter that links a resource among them
// by the @odata.id it names, and no other annotation.
func parameters(w *Write) []Property {
	if w == nil {
		return nil
	}
	var out []Property
	for _, p := range w.Props {
		link, isLink := strings.CutSuffix(p.Pointer, "/@odata.id")
		if !annotated(p.Pointer) || isLink && link != "" && !annotated(link) {
			out = append(out, p)
		}
	}
	return out
}

func annotated(pointer string) bool {
	return strings.Contains(pointer, "@odata.") || strings.Contains(pointer, "@Redfish.")
}

func wellFormed(props []Property) bool {
	if len(props) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range props {
		if !strings.HasPrefix(p.Pointer, "/") || seen[p.Pointer] || len(p.Value) == 0 || !json.Valid(p.Value) {
			return false
		}
		seen[p.Pointer] = true
	}
	return true
}

// onCapture is what the captured body holds for one property a write sets: its value and its allowable values.
type onCapture struct {
	value, allowed     json.RawMessage
	isValue, isAllowed bool
}

// capturedFor is what body holds for each of props, read in one pass however many there are. A body the reader
// refuses holds nothing.
func capturedFor(body []byte, props []Property) []onCapture {
	as := make([]redfish.Address, 0, 2*len(props))
	for _, p := range props {
		as = append(as, redfish.Address{Pointer: p.Pointer}, redfish.Address{Pointer: p.Pointer + "@Redfish.AllowableValues"})
	}
	out := make([]onCapture, len(props))
	spans, found, err := redfish.LocateAddresses(body, as)
	if err != nil {
		return out
	}
	for i := range props {
		if v, a := 2*i, 2*i+1; found[v] || found[a] {
			out[i] = onCapture{value: body[spans[v].Start:spans[v].End], allowed: body[spans[a].Start:spans[a].End],
				isValue: found[v], isAllowed: found[a]}
		}
	}
	return out
}

// asked is props but for each object without a member where body has an object, which it leaves as it is, with what body holds
// for each.
func asked(body []byte, props []Property) (out []Property, held []onCapture) {
	for i, c := range capturedFor(body, props) {
		if JSONKind(props[i].Value) != '{' || JSONKind(c.value) != '{' {
			out, held = append(out, props[i]), append(held, c)
		}
	}
	return out, held
}

// takes judges v by what the capture holds for a property: Unjudged for a value that the property could hold.
func (c onCapture) takes(v json.RawMessage) Verdict {
	if len(v) > maxValue {
		return FormatError
	}
	if c.isValue && JSONKind(c.value) != 'n' && JSONKind(c.value) != JSONKind(v) {
		return TypeError
	}
	if c.isAllowed {
		var vals []string
		var text string
		if json.Unmarshal(c.allowed, &vals) != nil || json.Unmarshal(v, &text) != nil || !slices.Contains(vals, text) {
			return NotInList
		}
	}
	return Unjudged
}

// texts judges v as a list of texts, and gives what is kept of it: a null in it is an element taken away.
func texts(v json.RawMessage) (json.RawMessage, Verdict) {
	var given []json.RawMessage
	if JSONKind(v) != '[' || json.Unmarshal(v, &given) != nil ||
		slices.ContainsFunc(given, func(e json.RawMessage) bool { return JSONKind(e) != '"' && JSONKind(e) != 'n' }) {
		return nil, TypeError
	}
	if len(given) > maxTexts || slices.ContainsFunc(given, func(e json.RawMessage) bool { return len(e) > maxText }) {
		return nil, FormatError
	}
	held := []byte("[")
	nulls := false
	for _, e := range given {
		if JSONKind(e) == 'n' {
			nulls = true
			continue
		}
		if len(held) > 1 {
			held = append(held, ',')
		}
		held = append(held, e...)
	}
	if !nulls {
		return v, Unjudged // in the bytes it was given in, as every other value is kept
	}
	return append(held, ']'), Unjudged
}

// JSONKind is the kind of the value v holds: 'b' for a boolean, '0' for a number, else its first byte, and 0 for none.
func JSONKind(v json.RawMessage) byte {
	v = json.RawMessage(strings.TrimSpace(string(v)))
	if len(v) == 0 {
		return 0
	}
	switch c := v[0]; {
	case c == 't' || c == 'f':
		return 'b'
	case c == '-' || (c >= '0' && c <= '9'):
		return '0'
	default:
		return c
	}
}

// patched is each property a PATCH body sets, raw, by its JSON pointer, in body order: a member whose value is an
// object sets the properties within it, and any other value is the property's. The body must be one object nested
// within the bound, no name given twice, that sets a property and no OData annotation, which describes a resource
// and is never one of its properties.
func patched(body []byte) ([]Property, bool) {
	if !jsondoc.IsObject(body) {
		return nil, false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if _, err := dec.ReadToken(); err != nil {
		return nil, false
	}
	var out []Property
	for dec.StackDepth() > 0 {
		if dec.PeekKind() == '}' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			continue
		}
		name, err := dec.ReadToken()
		if err != nil || strings.HasPrefix(name.String(), "@odata.") {
			return nil, false
		}
		if dec.PeekKind() == '{' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			continue
		}
		v, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		out = append(out, Property{Pointer: string(dec.StackPointer()), Value: slices.Clone(v)})
	}
	return out, len(out) > 0
}
