// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"strings"
	"testing"
)

const (
	relayMarks = "fingerprint: {controllers: {bmc: {etag: 24}, sat: {etag: 10}}}\n"
	relayWord  = "is not a valid family: a relay image of the BMC or of a controller no mark names"
)

// relayed is a family whose key gives the relayed controller sat the level its resource names, with relays in place of
// the rule of sat.
func relayed(relays string) string {
	return head + rolesAndKey + relayMarks + "key: {model: {role: sys, pointer: /M}, board: {role: ch, pointer: /M}, " +
		"relays: " + relays + "}\n"
}

func TestRelayKey(t *testing.T) {
	const sat = "{sat: {role: fw, pointer: /V, pattern: '^SAT-(?P<version>L[0-9]+)$'}}"
	t.Run("a relayed controller's level is the part its pattern cuts from the member its role names", func(t *testing.T) {
		rule := loads(t, relayed(sat)).Rules["fam"].Key.Relays["sat"]
		if _, _, level, ok := rule.Cut("SAT-L2"); !ok || level != "L2" || rule.Role != "fw" {
			t.Errorf("relay rule %+v cuts level %q (%v), want L2 from the fw role", rule, level, ok)
		}
		if _, _, _, ok := rule.Cut("IMG-L2"); ok {
			t.Error("the pattern cuts a level from a name it does not match")
		}
	})
	t.Run("a family with no relay rule names none", func(t *testing.T) {
		if got := loads(t, levelFam).Rules["fam"].Key.Relays; len(got) != 0 {
			t.Errorf("relay rules %v, want none", got)
		}
	})
	for _, c := range []struct{ name, relays, said string }{
		{"a controller no mark names", "{other: {role: fw, pointer: /V, pattern: '(?P<version>x)'}}", relayWord},
		{"the BMC", "{bmc: {role: fw, pointer: /V, pattern: '(?P<version>x)'}}", relayWord},
		{"a role the family does not name", "{sat: {role: none, pointer: /V, pattern: '(?P<version>x)'}}",
			"is not a valid family: a key member of no role the family names, or at no pointer"},
		{"a pointer that is not one", "{sat: {role: fw, pointer: V, pattern: '(?P<version>x)'}}",
			"is not a valid family: a key member of no role the family names, or at no pointer"},
		{"a pattern that names no part", "{sat: {role: fw, pointer: /V, pattern: '(x)'}}",
			"is not a valid family: an image pattern that names no version"},
		{"a pattern that names a line but no version", "{sat: {role: fw, pointer: /V, pattern: '(?P<line>x)-y'}}",
			"is not a valid family: an image pattern that names no version"},
		{"a pattern with a group of no part", "{sat: {role: fw, pointer: /V, pattern: '(?P<x>a)(?P<version>b)'}}",
			"is not a valid family: an image pattern with a group that is no part of an image key, or one named twice"},
		{"a pattern that is no expression", "{sat: {role: fw, pointer: /V, pattern: '(?P<version>a'}}",
			"is not a valid family: an image pattern that is not a regular expression"},
		{"a pattern over 1 KiB", "{sat: {role: fw, pointer: /V, pattern: '(?P<version>a)" + strings.Repeat("a", 1024) + "'}}",
			"is not a valid family: an image pattern with no source, or over 1 KiB"},
		{"a rule with no source", "{sat: {pattern: '(?P<version>x)'}}",
			"is not a valid family: a key member of no role the family names, or at no pointer"},
	} {
		t.Run("a relay rule for "+c.name+" is refused", func(t *testing.T) {
			_, err := famOf(relayed(c.relays))
			refusedAs(t, err, c.said)
		})
	}
}
