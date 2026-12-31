// SPDX-License-Identifier: BSD-3-Clause

package pins

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish"
)

// Target is what a pin forces: a value of the resource a controller answers at a path, named by a JSON pointer or,
// for one entry of a metric report, by the MetricProperty it reports and, where two entries share that, its MetricId.
type Target struct {
	Controller     string `json:"controller"`
	Path           string `json:"path"`
	Pointer        string `json:"pointer,omitempty"`
	MetricProperty string `json:"metricProperty,omitempty"`
	MetricID       string `json:"metricId,omitempty"`
}

// Pin is a value forced at a target until it is cleared, and when it was set, on the node clock.
type Pin struct {
	Target
	Value json.RawMessage `json:"value"`
	At    time.Time       `json:"at"`
}

// The most pins a table holds, and the most bytes their values hold together: in pin mode, clients add to them.
const (
	maxPins     = 256
	maxPinBytes = 64 << 10
)

var (
	errPin = errors.New("pins: a pin names nothing the resource holds, or holds no one value")
	// ErrFull is a pin the table has no room for.
	ErrFull     = errors.New("pins: the pin table is full")
	errUnpinned = errors.New("pins: nothing is pinned there")
)

// Pins is a node's pin table. It bypasses what the node holds, so it is never the node's state: no snapshot keeps
// it, and the run-validity block lists it. Safe for concurrent use.
type Pins struct {
	now func() time.Time

	mu   sync.Mutex
	pins []Pin // in the order set
}

// NewPins returns an empty table that stamps each pin with now.
func NewPins(now func() time.Time) *Pins { return &Pins{now: now} }

// Set pins each of pins on body, the resource they all target, or none of them: each must name one value body
// holds, and hold one JSON value. A target pinned already takes its new value and time, and its place at the end.
func (p *Pins) Set(body []byte, pins ...Pin) error {
	switch {
	case len(pins) == 0:
		return errPin
	case len(pins) > maxPins:
		return ErrFull
	}
	kept := make([]Pin, len(pins))
	for i, pin := range pins {
		if pin.Controller == "" || pin.Path == "" || pin.Controller != pins[0].Controller || pin.Path != pins[0].Path {
			return errPin
		}
		v := jsontext.Value(slices.Clone(pin.Value))
		if !v.IsValid() || v.Compact() != nil {
			return errPin
		}
		kept[i] = Pin{Target: pin.Target, Value: json.RawMessage(v)}
	}
	if _, found, err := located(body, pins); err != nil || slices.Contains(found, false) {
		return errPin
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next, at := slices.Clone(p.pins), p.now()
	for _, pin := range kept {
		next = slices.DeleteFunc(next, func(q Pin) bool { return q.Target == pin.Target })
		pin.At = at
		next = append(next, pin)
	}
	n := 0
	for _, q := range next {
		n += len(q.Value)
	}
	if len(next) > maxPins || n > maxPinBytes {
		return ErrFull
	}
	p.pins = next
	return nil
}

// Clear clears the pin at t.
func (p *Pins) Clear(t Target) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.pins, func(q Pin) bool { return q.Target == t })
	if i < 0 {
		return errUnpinned
	}
	p.pins = slices.Delete(p.pins, i, i+1)
	return nil
}

// List is every pin, in the order set.
func (p *Pins) List() []Pin {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pins)
}

// Over is body, the resource controller answers at path, with its pins applied as if one at a time in the order set,
// and the pointer of each applied, a metric entry's as its list's. Each value takes the captured one's form and
// nothing else in body changes. The body is read once: a pin over one set before it replaces that one whole, and a
// pin under one set before it is not applied, since that one took its target away. body itself is never written to.
func (p *Pins) Over(controller, path string, body []byte) ([]byte, []string) {
	p.mu.Lock()
	var on []Pin
	for _, q := range p.pins {
		if q.Controller == controller && q.Path == path {
			on = append(on, q)
		}
	}
	p.mu.Unlock()
	if len(on) == 0 {
		return body, nil
	}
	spans, found, err := located(body, on)
	if err != nil {
		return body, nil
	}
	type cut struct {
		at      jsondoc.Span
		pin     Pin
		pointer string
	}
	var cuts []cut
	for i, q := range on {
		s := spans[i]
		if !found[i] || slices.ContainsFunc(cuts, func(c cut) bool {
			return c.at.Start <= s.Start && s.End <= c.at.End && c.at != s
		}) {
			continue
		}
		cuts = slices.DeleteFunc(cuts, func(c cut) bool { return s.Start <= c.at.Start && c.at.End <= s.End })
		pointer := q.Pointer
		if q.MetricProperty != "" {
			pointer = "/MetricValues"
		}
		cuts = append(cuts, cut{s, q, pointer})
	}
	touched := make([]string, len(cuts))
	for i, c := range cuts {
		touched[i] = c.pointer
	}
	slices.SortFunc(cuts, func(a, b cut) int { return a.at.Start - b.at.Start })
	var out bytes.Buffer
	from := 0
	for _, c := range cuts {
		out.Write(body[from:c.at.Start])
		out.Write(rendered(body[c.at.Start:c.at.End], c.pin.Value))
		from = c.at.End
	}
	out.Write(body[from:])
	return out.Bytes(), touched
}

// located is where each pin's value sits in body, read once. A pointer may not name a metric report's entry by its
// place in the list, nor name the body itself.
func located(body []byte, pins []Pin) ([]jsondoc.Span, []bool, error) {
	as := make([]redfish.Address, len(pins))
	for i, t := range pins {
		tokens, ok := jsondoc.Tokens(t.Pointer)
		switch {
		case t.Pointer != "" && t.MetricProperty == "" && t.MetricID == "" && ok &&
			!slices.Contains(tokens[:max(len(tokens)-1, 0)], "MetricValues"):
			as[i] = redfish.Address{Pointer: t.Pointer}
		case t.Pointer == "" && t.MetricProperty != "":
			as[i] = redfish.Address{Property: t.MetricProperty, ID: t.MetricID}
		default:
			as[i] = redfish.Address{Pointer: "invalid"}
		}
	}
	return redfish.LocateAddresses(body, as)
}

var number = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// rendered is value in the captured value's form: a number written in a string where the captured value is a
// string, bare where it is a bare number, with as many fraction digits as the captured number has where it has
// fewer. Any other value is as given.
func rendered(captured, value []byte) []byte {
	was, quoted := numberIn(captured)
	n, _ := numberIn(value)
	switch {
	case n == "" || !quoted && was == "":
		return value
	case quoted:
		return []byte(`"` + padded(n, was) + `"`)
	}
	return []byte(padded(n, was))
}

// numberIn is the number v is, bare or as the whole of a string, and whether v is a string, whatever it holds.
func numberIn(v []byte) (string, bool) {
	tok, err := jsontext.NewDecoder(bytes.NewReader(v)).ReadToken()
	switch {
	case err != nil:
		return "", false
	case tok.Kind() == '0':
		return string(bytes.TrimSpace(v)), false
	case tok.Kind() == '"' && number.MatchString(tok.String()):
		return tok.String(), true
	}
	return "", tok.Kind() == '"'
}

// padded is n with zeros after its point, so that it shows as many fraction digits as like, a number without an
// exponent, shows; n keeps any more it has.
func padded(n, like string) string {
	point := strings.IndexByte(like, '.')
	if point < 0 || strings.ContainsAny(like+n, "eE") {
		return n
	}
	want, have := len(like)-point-1, 0
	if i := strings.IndexByte(n, '.'); i >= 0 {
		have = len(n) - i - 1
	} else {
		n += "."
	}
	return n + strings.Repeat("0", max(want-have, 0))
}
