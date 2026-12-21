// SPDX-License-Identifier: BSD-3-Clause

package classed_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/sanitize/classed"
)

func TestIdentities(t *testing.T) {
	for _, c := range []struct {
		name, body, member, value string
	}{
		{"a classed member gives its value and the names over it", `{"Oem": {"SerialNumber": "SN-1234567"}}`,
			"Oem/SerialNumber", "SN-1234567"},
		{"an unclassed member gives nothing", `{"Description": "SN-1234567"}`, "", ""},
		{"a body that is no JSON gives nothing", `SN-1234567`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var members, values []string
			classed.Identities([]byte(c.body), func(o identity.Original, names []string) {
				members, values = append(members, strings.Join(names, "/")), append(values, o.Value)
			})
			if c.value == "" {
				if len(values) != 0 {
					t.Fatalf("gave %q in %q, want none", values, members)
				}
				return
			}
			if len(values) != 1 || values[0] != c.value || members[0] != c.member {
				t.Errorf("gave %q in %q, want %q in %q", values, members, c.value, c.member)
			}
		})
	}
}
