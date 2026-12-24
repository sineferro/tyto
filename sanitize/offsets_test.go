// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// What is read before the offset given is as long as was asked, at the start of every character, asked in order or not.
func TestOffsets(t *testing.T) {
	for _, raw := range []string{`""`, `"plain"`, `"a\/b\"c\\d\n"`, `"q\u0026\u00e9\u20acz"`, `"x\ud83d\ude00y"`, `"x\ud83dy"`,
		`"x\ud83d\u0041y"`, "\"\u00e9\\/z\""} {
		read := rules.Unquote([]byte(raw))
		of := func(n int) int { return (&offsets{raw: []byte(raw)}).of(n) }
		inOrder := offsets{raw: []byte(raw)}
		for n := range len(read) + 1 {
			at := of(n)
			got := rules.Unquote([]byte(raw[:at] + `"`))
			if len(got) < n || read[:len(got)] != got || len(got) != n && of(len(got)) != at {
				t.Errorf("%s: %d is at %d, before which %q is read", raw, n, at, got)
			}
			if next := inOrder.of(n); next != at {
				t.Errorf("%s: %d, asked for after the one before it, is at %d, want %d", raw, n, next, at)
			}
		}
		if at := inOrder.of(len(read)); at != len(raw)-1 {
			t.Errorf("%s: its end is at %d, want %d", raw, at, len(raw)-1)
		}
		if at := inOrder.of(0); at != 1 {
			t.Errorf("%s: its start, asked for after its end, is at %d", raw, at)
		}
	}
}
