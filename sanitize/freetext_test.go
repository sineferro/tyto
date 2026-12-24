// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// A value from a URL that reads as a number is not swept beyond it, but one collected as a serial is told from other text
// by its characters.
func TestExponentFormIsWeakAndDistinct(t *testing.T) {
	for v, isStrong := range map[string]bool{"12345E67": false, "12345F67": true} {
		if strong(v, &rules.Vocabulary{}) != isStrong || !distinct(v, string(identity.Serial)) {
			t.Errorf("%s: strong %v, distinct %v; want %v and true", v, !isStrong, distinct(v, string(identity.Serial)), isStrong)
		}
	}
}
