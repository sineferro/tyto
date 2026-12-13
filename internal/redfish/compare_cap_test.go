// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"math"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func TestCompareCap(t *testing.T) {
	var was, now []string
	for _, k := range strings.Split("abcdefghijklm", "") {
		was, now = append(was, `"`+k+`":1`), append(now, `"`+k+`":2`)
	}
	walk := func(members []string) *redfish.Tree {
		tree, err := redfish.Walk([]byte("{"+strings.Join(members, ",")+"}"), math.MaxInt, math.MaxInt64)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	for _, c := range []struct {
		name   string
		most   int
		kept   int
		capped bool
	}{
		{"one change over the most is dropped, the first kept by pointer", 12, 12, true},
		{"exactly the most is no cap", 13, 13, false},
		{"none kept when none is allowed", 0, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, capped := redfish.Compare(walk(was), walk(now), c.most)
			if len(got) != c.kept || capped != c.capped {
				t.Fatalf("Compare kept %d, capped %v; want %d, %v", len(got), capped, c.kept, c.capped)
			}
			for i, ch := range got {
				if want := "/" + string(rune('a'+i)); ch.Pointer != want {
					t.Errorf("change %d at %q, want %q", i, ch.Pointer, want)
				}
			}
		})
	}
}
