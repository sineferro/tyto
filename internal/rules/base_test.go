// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// hitLines is every hit the base set yields over each body, one line a hit.
func hitLines(t *testing.T, s *rules.Set, bodies []string) []string {
	t.Helper()
	var out []string
	for i, b := range bodies {
		_, err := s.Scan([]byte(b), true, func(h rules.Hit) {
			o := h.Original
			out = append(out, fmt.Sprintf("%d kind=%d at=%d class=%s value=%q prefix=%q domain=%t image=%t fb=%t num=%t "+
				"names=%s plain=%q",
				i, h.Kind, h.Offset, o.Class, o.Value, o.Prefix, o.Domain, o.Image, h.Fallback, o.Number,
				strings.Join(h.Names, "/"), h.Value))
		}, nil)
		if err != nil {
			t.Fatalf("Walk body %d: %v", i, err)
		}
	}
	return out
}

func TestBaseMigration(t *testing.T) {
	t.Run("T-SAN-260", func(t *testing.T) {
		base := baseFile(t)
		t.Run("base holds its 137 rules at content version 6", func(t *testing.T) {
			if got := base.Count(); got != 137 {
				t.Errorf("%d rules, want 137", got)
			}
			if got := setOf(t, base).Files(); len(got) != 1 || got[0].Name != "base" || got[0].Version != 6 {
				t.Errorf("Files() = %+v", got)
			}
		})
		t.Run("its hits over a body naming every property, suffixed and dotted, are the earlier format's",
			func(t *testing.T) {
				bodies, err := os.ReadFile("testdata/base_bodies.txt")
				if err != nil {
					t.Fatal(err)
				}
				want, err := os.ReadFile("testdata/base_hits.txt")
				if err != nil {
					t.Fatal(err)
				}
				got := hitLines(t, setOf(t, base), strings.Split(strings.TrimSpace(string(bodies)), "\n"))
				wantLines := strings.Split(strings.TrimSpace(string(want)), "\n")
				if len(got) != len(wantLines) {
					t.Fatalf("%d hits, want %d", len(got), len(wantLines))
				}
				for i := range got {
					if got[i] != wantLines[i] {
						t.Errorf("hit %d:\n got %s\nwant %s", i, got[i], wantLines[i])
					}
				}
			})
	})
}
