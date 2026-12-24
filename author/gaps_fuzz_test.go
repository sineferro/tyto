// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"strings"
	"testing"
)

func FuzzShown(f *testing.F) {
	for _, s := range []string{"", "/a/b#/c", "tab\there", "\xff\xfe", "caf\u00e9", strings.Repeat("x", 600), "a b\nc"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := shown(s)
		if len(got) > 512 {
			t.Fatalf("shown is %d bytes long", len(got))
		}
		for i := 0; i < len(got); i++ {
			if c := got[i]; c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
				t.Fatalf("shown holds the byte %#x", c)
			}
		}
	})
}
