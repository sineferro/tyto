// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// TestBodyFileReadAgainKept pins that a body file read again is kept to --max-body as that reading writes it: a
// recalled form shorter than its redaction takes a body that fit as first written past the cap.
func TestBodyFileReadAgainKept(t *testing.T) {
	const max, form = 256, "abcd"
	key := credential.NewKey("fake-pass", []byte("salt"))
	for name, c := range map[string]struct {
		echoes int
		past   bool
	}{
		"past the cap as read again": {40, true},
		"within it":                  {10, false},
	} {
		t.Run(name, func(t *testing.T) {
			// Each echo before the form is met whole is written as it came, and read again as a longer redaction.
			body := `{"E":"` + strings.Repeat(form+",", c.echoes) + `","T":"` + form + `"}`
			if first := len(body); first > max {
				t.Fatalf("the body is %d bytes as first written, past the cap of %d", first, max)
			}
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			w, err := capdir.Create(t.TempDir(), marker.Capture,
				capdir.Capture{Tool: "x", Start: now, End: now, Logout: "none", Pass2: "none"})
			if err != nil {
				t.Fatal(err)
			}
			s := &state{r: &Run{Limits: Limits{MaxBody: max}}, w: w}
			s.scrub.Recall(key, key.Digests(form))
			var none error
			file, past, err := s.bodyFile(1, [][2]string{{"Content-Type", "application/json"}}, strings.NewReader(body),
				&none, false)
			if err != nil || file == nil {
				t.Fatalf("no body file: %v", err)
			}
			data, err := w.ReadBody(*file)
			want := s.scrub.String(body)
			if err != nil || past != c.past || len(data) > max || !strings.HasPrefix(want, string(data)) ||
				!c.past && string(data) != want || strings.Contains(string(data), form) {
				t.Errorf("body file of %d bytes (%v), past %v; want at most %d, a start of the %d the body reads as, past %v",
					len(data), err, past, max, len(want), c.past)
			}
		})
	}
}
