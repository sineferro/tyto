// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"strings"
)

// ErrPointer is a pointer, or a metric entry, that names no one value the body holds.
var ErrPointer = errors.New("redfish: the pointer names no value the body holds")

// Address names one value inside a body: by its JSON pointer, by RFC 6901, each token a member's name or an array
// element's index in its decimal form; or, with Property set, the MetricValue of the one entry of the body's
// MetricValues that reports Property, and whose MetricId is ID where ID is given. An entry is never named by its
// place in the list, which varies from one read of a report to the next.
type Address struct {
	Pointer, Property, ID string
}

// Locate is where the value pointer names sits in body, one object. The pointer must name a value inside the body,
// not the body itself.
func Locate(body []byte, pointer string) (Span, error) {
	return locateOne(body, Address{Pointer: pointer})
}

// MetricValue is where the MetricValue sits of the one MetricValues entry of body, a metric report, that reports
// property, and whose MetricId is id where id is given.
func MetricValue(body []byte, property, id string) (Span, error) {
	return locateOne(body, Address{Property: property, ID: id})
}

func locateOne(body []byte, a Address) (Span, error) {
	spans, found, err := LocateAll(body, []Address{a})
	switch {
	case err != nil:
		return Span{}, err
	case !found[0]:
		return Span{}, ErrPointer
	}
	return spans[0], nil
}

// metricsAt is where a metric report holds its entries.
const metricsAt = "/MetricValues"

// LocateAll is where each address's value sits in body, one object, found in one read of the body however many
// addresses there are; found is false for an address that names no one value. A body that is not one well-formed
// object, with no name given twice, is refused whole.
func LocateAll(body []byte, as []Address) (spans []Span, found []bool, err error) {
	w := seeker{dec: jsontext.NewDecoder(bytes.NewReader(body)), want: map[string][]int{}, below: map[string]bool{},
		spans: make([]Span, len(as)), found: make([]bool, len(as))}
	var metrics []int
	for i, a := range as {
		var at string
		switch {
		case a.Property != "" && a.Pointer == "":
			metrics, at = append(metrics, i), metricsAt
		case a.Property == "" && a.ID == "":
			tokens, ok := Tokens(a.Pointer)
			if !ok || len(tokens) == 0 {
				continue
			}
			at = Pointer(tokens...)
		default:
			continue
		}
		w.want[at] = append(w.want[at], i)
		for p := at; p != ""; {
			p = p[:strings.LastIndexByte(p, '/')]
			w.below[p] = true
		}
	}
	if w.dec.PeekKind() != '{' {
		return nil, nil, ErrShape
	}
	if err := w.value(""); err != nil {
		return nil, nil, ErrShape
	}
	if _, err := w.dec.ReadToken(); err != io.EOF {
		return nil, nil, ErrShape
	}
	if len(metrics) > 0 && w.found[metrics[0]] {
		list := w.spans[metrics[0]]
		for _, i := range metrics {
			w.found[i] = false
		}
		metricEntries(body, list, as, metrics, w.spans, w.found)
	}
	return w.spans, w.found, nil
}

// seeker reads a body once, taking the span of each value wanted and descending only where one lies below.
type seeker struct {
	dec   *jsontext.Decoder
	want  map[string][]int // the addresses at each pointer, canonical
	below map[string]bool  // each pointer with a wanted one below it
	spans []Span
	found []bool
}

func (w *seeker) value(at string) error {
	is, wanted := w.want[at]
	if w.below[at] {
		if k := w.dec.PeekKind(); k == '{' || k == '[' {
			if _, err := w.dec.ReadToken(); err != nil {
				return err
			}
			start := int(w.dec.InputOffset()) - 1
			if err := w.within(at, k); err != nil {
				return err
			}
			w.take(is, Span{start, int(w.dec.InputOffset())})
			return nil
		}
	}
	if !wanted {
		return w.dec.SkipValue()
	}
	v, err := w.dec.ReadValue()
	if err != nil {
		return err
	}
	end := int(w.dec.InputOffset())
	w.take(is, Span{end - len(v), end})
	return nil
}

// within reads the rest of the object or array at at, its closing token too.
func (w *seeker) within(at string, kind jsontext.Kind) error {
	if kind == '{' {
		for w.dec.PeekKind() != '}' {
			name, err := w.dec.ReadToken()
			if err != nil {
				return err
			}
			if err := w.value(at + Pointer(name.String())); err != nil {
				return err
			}
		}
	} else {
		for i := 0; w.dec.PeekKind() != ']'; i++ {
			if err := w.value(at + "/" + strconv.Itoa(i)); err != nil {
				return err
			}
		}
	}
	_, err := w.dec.ReadToken()
	return err
}

func (w *seeker) take(is []int, s Span) {
	for _, i := range is {
		w.spans[i], w.found[i] = s, true
	}
}

var (
	escaper   = strings.NewReplacer("~", "~0", "/", "~1")
	unescaper = strings.NewReplacer("~1", "/", "~0", "~")
)

// Unescape is a pointer's reference token with ~1 read as '/' and ~0 as '~', in one pass so that ~01 is "~1". Any other
// '~' stays as written: Tokens is the check that a pointer holds none.
func Unescape(token string) string { return unescaper.Replace(token) }

// Pointer is tokens as one pointer, each escaped as RFC 6901 writes it.
func Pointer(tokens ...string) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteString("/" + escaper.Replace(t))
	}
	return b.String()
}

// metricEntries finds, in the entries list holds, the MetricValue each metric address at the indexes metrics names.
func metricEntries(body []byte, list Span, as []Address, metrics []int, spans []Span, found []bool) {
	array := body[list.Start:list.End]
	if first(array) != '[' {
		return
	}
	es, err := Elements(array)
	if err != nil {
		return
	}
	matches := make([]int, len(as))
	valued := make([]bool, len(as))
	for _, e := range es {
		entry := array[e.Start:e.End]
		ms, err := Members(entry)
		if err != nil {
			continue
		}
		text := func(name string) (string, bool) {
			i := Index(ms, name)
			if i < 0 {
				return "", false
			}
			tok, err := jsontext.NewDecoder(bytes.NewReader(entry[ms[i].Value.Start:ms[i].Value.End])).ReadToken()
			if err != nil || tok.Kind() != '"' {
				return "", false
			}
			return tok.String(), true
		}
		p, ok := text("MetricProperty")
		m, _ := text("MetricId")
		v := Index(ms, "MetricValue")
		for _, i := range metrics {
			a := as[i]
			if !ok || p != a.Property || a.ID != "" && m != a.ID {
				continue
			}
			matches[i]++
			if valued[i] = v >= 0; valued[i] {
				at := list.Start + e.Start
				spans[i] = Span{at + ms[v].Value.Start, at + ms[v].Value.End}
			}
		}
	}
	for _, i := range metrics {
		found[i] = matches[i] == 1 && valued[i]
	}
}

// Tokens are pointer's reference tokens, unescaped, and whether it is a pointer: empty, or each token after a '/',
// '~' only in ~0 and ~1, and no deeper than a body may be nested.
func Tokens(pointer string) ([]string, bool) {
	if pointer == "" {
		return nil, true
	}
	if pointer[0] != '/' || strings.Count(pointer, "/") > maxDepth {
		return nil, false
	}
	tokens := strings.Split(pointer[1:], "/")
	for i, t := range tokens {
		if strings.Contains(escapes.Replace(t), "~") {
			return nil, false
		}
		tokens[i] = Unescape(t)
	}
	return tokens, true
}

var escapes = strings.NewReplacer("~0", "", "~1", "")

// first is the first byte of v past its leading white space, or 0.
func first(v []byte) byte {
	v = bytes.TrimLeft(v, " \t\r\n")
	if len(v) == 0 {
		return 0
	}
	return v[0]
}
