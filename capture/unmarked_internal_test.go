// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/credential"
)

// TestUnmarked pins that a compared body holds each redaction as one marker, whatever its length, and grows by no
// byte: two scrubs of a body whose redactions ran to other lengths compare alike, and text that only looks like a
// marker is kept.
func TestUnmarked(t *testing.T) {
	a := `{"D":"` + credential.Redaction(9) + `x` + credential.Redaction(12345) + `"}`
	b := `{"D":"` + credential.Redaction(0) + `x` + credential.Redaction(7) + `"}`
	if ua, ub := string(unmarked([]byte(a))), string(unmarked([]byte(b))); ua != ub || len(ua) > len(a) ||
		len(ub) > len(b) {
		t.Errorf("unmarked gives %q and %q of %q and %q", ua, ub, a, b)
	}
	for _, kept := range []string{`<redacted:x>`, `<redacted:01>`, `<<`, `<redacted:` + strings.Repeat("9", 30) + `>`} {
		if got := string(unmarked([]byte(kept))); got != kept {
			t.Errorf("unmarked(%q) = %q, want it kept", kept, got)
		}
	}
	if got := string(unmarked([]byte(credential.Redaction(9) + credential.Redaction(9)))); got != oneMarker+oneMarker {
		t.Errorf("two redactions side by side are %q", got)
	}
}
