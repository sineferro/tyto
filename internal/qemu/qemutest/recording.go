// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// A recording is a text file, a JSON object a line: a head, then {"to": message} for what the VM sent, {"from": message}
// for what the program sent, {"console": text} for what the guest wrote and {"typed": text} for what was typed at its
// console.

// ErrRecording is a text that is no recording.
var ErrRecording = errors.New("recording malformed")

// Recording is what a recording holds: the program version and the guest it was made with, and its steps in order.
type Recording struct {
	QEMU, Guest string
	Steps       []Step
}

// Step is one line of a recording past its head: To is the message tyto sent, as normalised, From the one the program
// sent, as written, Console the guest's text and Typed what was typed at its console.
type Step struct {
	To      []byte
	From    json.RawMessage
	Console string
	Typed   string
}

// Run is the steps of the nth process that the recording holds, from 1: those from its greeting to the next one's. It is nil
// where there is no such process.
func (r *Recording) Run(n int) []Step {
	var out []Step
	for _, s := range r.Steps {
		if bytes.HasPrefix(s.From, []byte(`{"QMP"`)) {
			n--
		}
		if n == 0 {
			out = append(out, s)
		}
	}
	return out
}

// ReadRecording reads a recording.
func ReadRecording(r io.Reader) (*Recording, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	rec := &Recording{}
	for first := true; sc.Scan(); first = false {
		if first {
			var head struct{ Qemu, Guest string }
			if err := json.Unmarshal(sc.Bytes(), &head); err != nil || head.Qemu == "" {
				return nil, ErrRecording
			}
			rec.QEMU, rec.Guest = head.Qemu, head.Guest
			continue
		}
		var line struct {
			To      json.RawMessage
			From    json.RawMessage
			Console *string
			Typed   *string
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			return nil, ErrRecording
		}
		switch {
		case line.To != nil:
			to, _ := normalise(line.To)
			if to == nil {
				return nil, ErrRecording
			}
			rec.Steps = append(rec.Steps, Step{To: to})
		case line.From != nil:
			rec.Steps = append(rec.Steps, Step{From: line.From})
		case line.Console != nil:
			rec.Steps = append(rec.Steps, Step{Console: *line.Console})
		case line.Typed != nil:
			rec.Steps = append(rec.Steps, Step{Typed: *line.Typed})
		default:
			return nil, ErrRecording
		}
	}
	if sc.Err() != nil || len(rec.Steps) == 0 && rec.QEMU == "" {
		return nil, ErrRecording
	}
	return rec, nil
}

// madeUp is a small recording of a guest that runs and turns itself off.
const madeUp = `{"qemu":"11.1.3","guest":"made up"}
{"from":{"QMP":{"capabilities":["oob"],"version":{"package":"","qemu":{"major":11,"micro":3,"minor":1}}}}}
{"to":{"execute":"qmp_capabilities"}}
{"from":{"return":{}}}
{"to":{"execute":"cont"}}
{"from":{"event":"RESUME"}}
{"console":"hello\r\n"}
{"from":{"return":{}}}
{"console":"bye\r\n"}
{"from":{"data":{"guest":true,"reason":"guest-shutdown"},"event":"SHUTDOWN"}}
`

// MadeUp is a small recording of a guest that runs and turns itself off.
const MadeUp = `{"qemu":"11.1.3","guest":"made up"}
{"from":{"QMP":{"capabilities":["oob"],"version":{"package":"","qemu":{"major":11,"micro":3,"minor":1}}}}}
{"to":{"execute":"qmp_capabilities"}}
{"from":{"return":{}}}
{"to":{"execute":"cont"}}
{"from":{"event":"RESUME"}}
{"console":"hello\r\n"}
{"from":{"return":{}}}
{"console":"bye\r\n"}
{"from":{"data":{"guest":true,"reason":"guest-shutdown"},"event":"SHUTDOWN"}}
`
