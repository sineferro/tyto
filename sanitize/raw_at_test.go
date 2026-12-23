// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// What is read before the offset that rawAt gives is as long as was asked, at the start of every character.
func TestRawAt(t *testing.T) {
	for _, raw := range []string{`""`, `"plain"`, `"a\/b\"c\\d\n"`, `"q\u0026\u00e9\u20acz"`, `"x\ud83d\ude00y"`, `"x\ud83dy"`,
		`"x\ud83d\u0041y"`, "\"\u00e9\\/z\""} {
		read := rules.Unquote([]byte(raw))
		for n := range len(read) + 1 {
			at := rawAt([]byte(raw), n)
			got := rules.Unquote([]byte(raw[:at] + `"`))
			if len(got) >= n && read[:len(got)] == got && (len(got) == n || rawAt([]byte(raw), len(got)) == at) {
				continue
			}
			t.Errorf("rawAt(%s, %d) = %d, before which %q is read", raw, n, at, got)
		}
		if at := rawAt([]byte(raw), len(read)); at != len(raw)-1 {
			t.Errorf("rawAt(%s) of its end = %d, want %d", raw, at, len(raw)-1)
		}
	}
}
