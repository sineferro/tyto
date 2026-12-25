// SPDX-License-Identifier: BSD-3-Clause

package provenance

import (
	"strings"
	"testing"
)

func TestValidRevision(t *testing.T) {
	for label, want := range map[string]bool{"": true, "v1-2-gabc": true, "!~": true, strings.Repeat("a", 128): true,
		strings.Repeat("a", 129): false, "a b": false, "a\n": false, "a\x7f": false, "caf\u00e9": false} {
		if got := ValidRevision(label); got != want {
			t.Errorf("ValidRevision(%q) = %v, want %v", label, got, want)
		}
	}
}

func TestLine(t *testing.T) {
	for revision, want := range map[string]string{"": "roost sha256:00", "v1": "roost sha256:00 revision v1"} {
		if got := Line("sha256:00", revision); got != want {
			t.Errorf("Line with the revision %q = %q, want %q", revision, got, want)
		}
	}
}
