// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"bytes"

	"github.com/sineferro/tyto/internal/jsonwalk"
)

type kind int

const (
	greeting kind = iota + 1
	answer
	event
)

// message is one line of the monitor's stream, read by what it is.
type message struct {
	kind    kind
	id      int    // of an answer
	refused bool   // an answer that is an error
	why     []byte // of an answer that is an error, that error as written, a copy; nil for one past maxData
	value   []byte // of an answer that is not, the value it returned as written, a copy
	name    string // of an event
	data    []byte // of an event, a copy; nil when it has none
}

const (
	maxName = 128 // the most bytes of an event's name
	// maxData is the most bytes of an event's data, and of the value an answer returns. The data of every event a monitor
	// has, and the value of every command tyto asks, is far smaller, and the bound keeps the events that wait for the
	// handler, which are bounded by count, within a few MiB as well.
	maxData = 4 << 10
)

// decode reads one line as a greeting, an answer or an event. Members it has no use for are skipped, one it reads twice
// is refused, and so is a line of any other shape. Its errors are jsonwalk's two and quote nothing.
func decode(line []byte) (message, error) {
	w := jsonwalk.New(line)
	most := len(line)
	var m message
	var id int
	var data, value, why []byte
	var name string
	seen, err := members(w, most, map[string]func() error{
		"QMP":    func() error { return greets(w, most) },
		"return": func() (err error) { value, err = w.Raw(maxData); return },
		"error":  func() (err error) { why, err = w.Raw(most); return },
		"id":     func() (err error) { id, err = w.Int(20); return },
		"event":  func() (err error) { name, err = w.Text(maxName); return },
		"data":   func() (err error) { data, err = w.Raw(maxData); return },
	})
	if err == nil {
		err = w.End()
	}
	if err != nil {
		return message{}, err
	}
	var primary int
	for _, name := range []string{"QMP", "return", "error", "event"} {
		if seen[name] {
			primary++
		}
	}
	switch {
	case primary != 1:
		return message{}, jsonwalk.ErrShape
	case seen["QMP"]:
		m.kind = greeting
	case seen["event"] && name != "":
		m.kind, m.name, m.data = event, name, bytes.Clone(data)
	case (seen["return"] || seen["error"]) && seen["id"] && id >= 0:
		m.kind, m.id, m.refused = answer, id, seen["error"]
		if seen["return"] {
			m.value = bytes.Clone(value)
		} else if len(why) <= maxData {
			m.why = bytes.Clone(why)
		}
	default:
		return message{}, jsonwalk.ErrShape
	}
	return m, nil
}

// members reads an object, running the field of each name it knows and skipping the rest, and says which of the known
// names it saw. A known name twice is a shape error.
func members(w *jsonwalk.Walk, most int, fields map[string]func() error) (map[string]bool, error) {
	seen := make(map[string]bool, len(fields))
	err := w.Members(most, func(name string) error {
		f, ok := fields[name]
		if !ok {
			_, err := w.Raw(most)
			return err
		}
		if seen[name] {
			return jsonwalk.ErrShape
		}
		seen[name] = true
		return f()
	})
	return seen, err
}

// greets reads the greeting's member, and refuses one that does not give the version of the program as three numbers: nothing
// reads the version, but what greets without one is no monitor.
func greets(w *jsonwalk.Walk, most int) error {
	var found bool
	_, err := members(w, most, map[string]func() error{"version": func() error {
		_, err := members(w, most, map[string]func() error{"qemu": func() error {
			number := func() error {
				n, err := w.Int(10)
				if err == nil && n < 0 {
					err = jsonwalk.ErrShape
				}
				return err
			}
			seen, err := members(w, most, map[string]func() error{"major": number, "minor": number, "micro": number})
			found = len(seen) == 3
			return err
		}})
		return err
	}})
	if err == nil && !found {
		err = jsonwalk.ErrShape
	}
	return err
}
