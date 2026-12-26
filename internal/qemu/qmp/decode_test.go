// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/jsonwalk"
)

// lines are the messages the decoder is held to, as the monitor writes them.
var lines = []struct {
	name string
	in   string
	want message // zero for a line that is refused
}{
	{"greeting", greetLine, message{kind: greeting}},
	{"greeting with other members",
		`{"QMP": {"x": [1], "version": {"y": {}, "qemu": {"micro": 3, "minor": 1, "major": 11, "z": 1}}}, "q": 1}`,
		message{kind: greeting}},
	{"result", `{"return": {}, "id": 1}`, message{kind: answer, id: 1, value: []byte(`{}`)}},
	{"result listing", `{"id": 7, "return": [{"a": 1}], "x": null}`, message{kind: answer, id: 7, value: []byte(`[{"a": 1}]`)}},
	{"result of a string", `{"return": "x", "id": 0}`, message{kind: answer, value: []byte(`"x"`)}},
	{"result of a bool", `{"return": true, "id": 2}`, message{kind: answer, id: 2, value: []byte(`true`)}},
	{"result at the bound", `{"return": "` + strings.Repeat("d", maxData-2) + `", "id": 1}`,
		message{kind: answer, id: 1, value: []byte(`"` + strings.Repeat("d", maxData-2) + `"`)}},
	{"result past the bound", `{"return": "` + strings.Repeat("d", maxData-1) + `", "id": 1}`, message{}},
	{"result cut short", `{"return": [1, "id": 1}`, message{}},
	{"error", `{"id": 1, "error": {"class": "CommandNotFound", "desc": "nope"}}`,
		message{kind: answer, id: 1, refused: true, why: []byte(`{"class": "CommandNotFound", "desc": "nope"}`)}},
	{"error at the bound", `{"error": "` + strings.Repeat("d", maxData-2) + `", "id": 1}`,
		message{kind: answer, id: 1, refused: true, why: []byte(`"` + strings.Repeat("d", maxData-2) + `"`)}},
	{"error past the bound, of which nothing is kept", `{"error": "` + strings.Repeat("d", maxData-1) + `", "id": 1}`,
		message{kind: answer, id: 1, refused: true}},
	{"event",
		`{"timestamp": {"seconds": 1, "microseconds": 2}, "event": "RESET",
		"data": {"guest": false, "reason": "host-qmp-system-reset"}}`,
		message{kind: event, name: "RESET", data: []byte(`{"guest": false, "reason": "host-qmp-system-reset"}`)}},
	{"event without data", `{"event": "STOP"}`, message{kind: event, name: "STOP"}},
	{"event with escapes", `{"event": "A\u0042"}`, message{kind: event, name: "AB"}},
	{"padded", "  {\"event\": \"STOP\"} \t", message{kind: event, name: "STOP"}},

	{"empty", ``, message{}},
	{"not an object", `[1]`, message{}},
	{"cut short", `{"event": "STOP"`, message{}},
	{"trailing text", `{"event": "STOP"} {}`, message{}},
	{"no member that says what it is", `{"id": 1, "data": {}}`, message{}},
	{"two that say what it is", `{"return": {}, "error": {}, "id": 1}`, message{}},
	{"event and answer", `{"event": "A", "return": {}, "id": 1}`, message{}},
	{"greeting and event", `{"QMP": {"version": {"qemu": {"micro": 3, "minor": 1, "major": 11}}}, "event": "A"}`, message{}},
	{"answer without id", `{"return": {}}`, message{}},
	{"error without id", `{"error": {"class": "GenericError"}}`, message{}},
	{"id that is not a number", `{"return": {}, "id": "1"}`, message{}},
	{"id that is not whole", `{"return": {}, "id": 1.5}`, message{}},
	{"id that is negative", `{"return": {}, "id": -1}`, message{}},
	{"event without a name", `{"event": ""}`, message{}},
	{"event named by a number", `{"event": 1}`, message{}},
	{"event data at the bound", `{"event": "A", "data": {"k": "` + strings.Repeat("d", maxData-9) + `"}}`,
		message{kind: event, name: "A", data: []byte(`{"k": "` + strings.Repeat("d", maxData-9) + `"}`)}},
	{"event data past the bound", `{"event": "A", "data": {"k": "` + strings.Repeat("d", maxData-8) + `"}}`, message{}},
	{"event data of a string past the bound", `{"event": "A", "data": "` + strings.Repeat("d", maxData-1) + `"}`, message{}},
	{"event name too long", `{"event": "` + strings.Repeat("A", maxName+1) + `"}`, message{}},
	{"member read twice", `{"return": {}, "id": 1, "id": 2}`, message{}},
	{"member skipped twice is no matter", `{"event": "A", "x": 1, "x": 2}`, message{kind: event, name: "A"}},
	{"greeting that is not an object", `{"QMP": 1}`, message{}},
	{"greeting without a version", `{"QMP": {"capabilities": []}}`, message{}},
	{"version without qemu", `{"QMP": {"version": {}}}`, message{}},
	{"version without a micro", `{"QMP": {"version": {"qemu": {"minor": 1, "major": 11}}}}`, message{}},
	{"version of a string", `{"QMP": {"version": {"qemu": {"micro": "3", "minor": 1, "major": 11}}}}`, message{}},
	{"version negative", `{"QMP": {"version": {"qemu": {"micro": -3, "minor": 1, "major": 11}}}}`, message{}},
	{"version read twice", `{"QMP": {"version": {"qemu": {"micro": 3, "minor": 1, "major": 11, "major": 1}}}}`, message{}},
}

func TestDecode(t *testing.T) {
	for _, c := range lines {
		t.Run(c.name, func(t *testing.T) {
			got, err := decode([]byte(c.in))
			if c.want.kind == 0 {
				if !errors.Is(err, jsonwalk.ErrShape) && !errors.Is(err, jsonwalk.ErrBound) {
					t.Fatalf("got %+v, %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			same := got.kind == c.want.kind && got.id == c.want.id && got.refused == c.want.refused && got.name == c.want.name
			same = same && string(got.value) == string(c.want.value) && string(got.why) == string(c.want.why)
			same = same && string(got.data) == string(c.want.data) && (got.data == nil) == (c.want.data == nil)
			if !same {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
	t.Run("the copies stand alone", func(t *testing.T) {
		for _, line := range []string{`{"event": "A", "data": {"k": 1}}`, `{"error": {"k": 1}, "id": 1}`} {
			in := []byte(line)
			got, err := decode(in)
			if err != nil {
				t.Fatal(err)
			}
			for i := range in {
				in[i] = 'x'
			}
			if copied := string(got.data) + string(got.why); copied != `{"k": 1}` {
				t.Fatalf("%s: got %q", line, copied)
			}
		}
	})
}
