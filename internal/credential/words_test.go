// SPDX-License-Identifier: BSD-3-Clause

package credential

import "testing"

// Each reader takes its own words, and none another's.
func TestNamed(t *testing.T) {
	for _, c := range []struct {
		name                  string
		member, field, header bool
	}{
		{"RvPasswordValue", true, true, false},
		{"rvPASSWD1", true, true, false},
		{"IpmiPwdText", true, true, false},
		{"DiskPassphrases", true, true, false},
		{"SecretValue", true, true, false},
		{"SnmpCommunityName", true, true, false},
		{"X-Token-Id", true, true, true},
		{"BmcCredentials", true, false, false},
		{"AuthorizationText", true, false, true},
		{"WpaPskAscii", true, false, false},
		{"KeyId", false, true, false},
		{"X-Auth-Hint", false, false, true},
		{"Set-Cookie2", false, false, true},
		{"SessionId", false, false, true},
		{"PASS", true, true, false},
		{"Passage", false, false, false},
		{"Name", false, false, false},
		{"", false, false, false},
	} {
		if m, f, h := Named(Member, c.name), Named(Field, c.name), Named(HeaderName, c.name); m != c.member || f != c.field ||
			h != c.header {
			t.Errorf("%q reads as a credential's to a member %v, a field %v, a header %v; want %v, %v, %v", c.name, m, f, h,
				c.member, c.field, c.header)
		}
	}
}
