// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/tyto/testing/guest/agent"
)

// ErrDiffer is a run that did not go as its recording did: the error Differ wraps, with the step it differs at and its kind.
var ErrDiffer = errors.New("recording differs")

// Differ says how got departs from the recording want, by what a journey relies on: the program and the guest, then which
// commands were sent and with what arguments, which events and replies came, and which reports the guest made at its console,
// in order. Times, offsets, identifiers and counts are not compared: an event or a report that comes again at once is the
// same. Its error wraps ErrDiffer and names the step and its kind in fixed words, never what a step held.
func Differ(want, got *Recording) error {
	if want.QEMU != got.QEMU || want.Guest != got.Guest {
		return fmt.Errorf("%w: head", ErrDiffer)
	}
	w, g := relied(want), relied(got)
	for i := range min(len(w), len(g)) {
		if w[i].key != g[i].key {
			return fmt.Errorf("%w: step %d: %s", ErrDiffer, i, w[i].kind)
		}
	}
	switch {
	case len(g) < len(w):
		return fmt.Errorf("%w: step %d: short", ErrDiffer, len(g))
	case len(w) < len(g):
		return fmt.Errorf("%w: step %d: long", ErrDiffer, len(w))
	}
	return nil
}

// setRTC is the guest's report that it set its clock, which and the event of the change come in either order, the guest's
// console and the monitor being two streams: the event is taken first.
const setRTC = "console guest setrtc"

// reliance is a step as a journey relies on it: its kind, and the key that says what of it is held to.
type reliance struct{ kind, key string }

// relied is the steps of r that a journey relies on, in order, with each event or report that repeats the one before it
// taken once.
func relied(r *Recording) []reliance {
	var out []reliance
	add := func(kind, key string, once bool) {
		x := reliance{kind, kind + " " + key}
		if once && len(out) > 0 && out[len(out)-1] == x {
			return
		}
		if n := len(out); n > 0 && x.kind == "event" && strings.HasPrefix(key, "RTC_CHANGE") && out[n-1].key == setRTC {
			out[n-1], x = x, out[n-1]
		}
		if x.kind == "reply" {
			// A command's events and its reply come in the order the program's threads have them, so the reply is taken
			// straight after its command, ahead of the events that came while it was under way.
			i := len(out)
			for i > 0 && out[i-1].kind == "event" {
				i--
			}
			out = slices.Insert(out, i, x)
			return
		}
		out = append(out, x)
	}
	for _, s := range r.Steps {
		switch {
		case s.To != nil:
			add("command", unplaced(s.To), false)
		case s.From != nil:
			kind, key := fromQEMU(s.From)
			// A STOP that follows a SHUTDOWN is the program pausing the machine the guest turned off, which the code does
			// not wait for, and which a run that ends first does not see.
			if kind == "noise" || key == "STOP - " && len(out) > 0 && strings.HasPrefix(out[len(out)-1].key, "event SHUTDOWN") {
				continue
			}
			add(kind, key, kind == "event")
		case s.Console != "":
			for _, line := range strings.Split(s.Console, "\n") {
				// The guest's reports of its links' carrier and of its USB devices are the journeys' to wait on, and come
				// as the guest's timing has them among its other reports and the program's messages.
				if key, ok := reported(line); ok && key != "guest link" && key != "guest usb" {
					add("console", key, true)
				}
			}
		}
	}
	return out
}

// jitter is how far, in seconds, an RTC_CHANGE may put the RTC from the clock it was started with and still be the guest's
// own boot writing it back, which comes a time or two more or fewer, and in either order with the console; only a guest that
// sets its clock to another time is a set that the code relies on.
const jitter = 60

// unplaced is a command with the directory taken from each path it names, as a run makes its files in a directory of its own.
func unplaced(msg []byte) string {
	var v any
	if json.Unmarshal(msg, &v) != nil {
		return string(msg)
	}
	out, err := json.Marshal(basenames(v))
	if err != nil {
		return string(msg)
	}
	return string(out)
}

func basenames(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = basenames(e)
		}
	case []any:
		for i, e := range x {
			x[i] = basenames(e)
		}
	case string:
		if strings.HasPrefix(x, "/") {
			return path.Base(x)
		}
	}
	return v
}

// fromQEMU is a message of the program: a greeting, a reply (a return or an error, which of the two), or an event with the
// fields of its data that the code reads, the device of a deletion among them. A card's receive filter changing, and the RTC
// jitter, are noise: how many there are and where they fall among the console's reports depends on the guest's timing.
func fromQEMU(msg json.RawMessage) (kind, key string) {
	var m struct {
		QMP    json.RawMessage
		Return json.RawMessage
		Error  json.RawMessage
		Event  string
		Data   struct {
			Guest  *bool
			Reason string
			Offset int64
			Device string
		}
	}
	if json.Unmarshal(msg, &m) != nil {
		return "reply", "malformed"
	}
	switch {
	case m.QMP != nil:
		return "greeting", ""
	case m.Event == "NIC_RX_FILTER_CHANGED" || m.Event == "RTC_CHANGE" && m.Data.Offset >= -jitter && m.Data.Offset <= jitter:
		return "noise", ""
	case m.Event != "":
		guest := "-"
		if m.Data.Guest != nil {
			guest = fmt.Sprint(*m.Data.Guest)
		}
		key := m.Event + " " + guest + " " + m.Data.Reason
		if m.Event == "DEVICE_DELETED" {
			key += " " + m.Data.Device
		}
		return "event", key
	case m.Error != nil:
		return "reply", "error"
	}
	return "reply", "return"
}

// reported is what a line of the console reports, if it is a report of the guest or the firmware's start of a boot: the word
// after the guest's prefix, or the firmware's.
func reported(line string) (string, bool) {
	if _, rest, ok := strings.Cut(line, agent.Prefix); ok {
		// A report that a reset cut short has the firmware's text after it, and is no report.
		word, _, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if word != "" && strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") == "" {
			return "guest " + word, true
		}
	}
	if _, rest, ok := strings.Cut(line, "BdsDxe: "); ok {
		word, _, _ := strings.Cut(rest, " ")
		return "firmware " + word, word == "starting"
	}
	return "", false
}
