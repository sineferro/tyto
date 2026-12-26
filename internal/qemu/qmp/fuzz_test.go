// SPDX-License-Identifier: BSD-3-Clause

package qmp

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/sineferro/tyto/internal/jsonwalk"
)

// FuzzDecode holds the decoder to its errors and to what it hands on: a message is of one kind, has what the kind needs,
// and the line and the data it hands on are valid JSON.
func FuzzDecode(f *testing.F) {
	for _, c := range lines {
		f.Add([]byte(c.in))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		m, err := decode(in)
		if err != nil {
			if !errors.Is(err, jsonwalk.ErrShape) && !errors.Is(err, jsonwalk.ErrBound) {
				t.Fatalf("error %v", err)
			}
			return
		}
		switch m.kind {
		case greeting:
			if !json.Valid(in) {
				t.Fatalf("greeting %q", in)
			}
		case answer:
			if m.id < 0 || len(m.value) > maxData || m.value != nil && !json.Valid(m.value) || m.refused && m.value != nil ||
				len(m.why) > maxData || m.why != nil && (!m.refused || !json.Valid(m.why)) {
				t.Fatalf("answer %+v", m)
			}
		case event:
			if m.name == "" || len(m.name) > 4*maxName || m.data != nil && !json.Valid(m.data) || len(m.data) > maxData {
				t.Fatalf("event %+v", m)
			}
		default:
			t.Fatalf("kind %d", m.kind)
		}
	})
}
