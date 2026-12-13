// SPDX-License-Identifier: BSD-3-Clause

package identity_test

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
)

// FuzzParseAddr holds the one reading of an address every reader takes: what it accepts is an address with no
// zone and a prefix length of one to three digits within its bits, and a draw never refuses it.
func FuzzParseAddr(f *testing.F) {
	for _, s := range []string{"10.1.2.3", "10.1.2.3/8", "10.1.2.3/+8", "10.1.2.3/-0", "10.1.2.3/08", "fd00::1/+64",
		"fd00::1/64", "::ffff:10.77.66.55", "::ffff:10.77.66.55/104", "fe80::1%eth0", "10.1.2.3/33", "/8", "", "1.2.3.4/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		a, suffix, mapped, ok := identity.ParseAddr(v)
		text, digits, slashed := v, "", false
		if i := strings.LastIndexByte(v, '/'); i >= 0 {
			text, digits, slashed = v[:i], v[i+1:], true
		}
		p, err := netip.ParseAddr(text)
		bits, berr := strconv.Atoi(digits)
		want := err == nil && p.Zone() == "" &&
			(!slashed || len(digits) >= 1 && len(digits) <= 3 && strings.Trim(digits, "0123456789") == "" && berr == nil &&
				bits <= p.BitLen())
		if ok != want {
			t.Fatalf("ParseAddr(%q) ok %v, want %v", v, ok, want)
		}
		if !ok {
			return
		}
		if a != p.Unmap() || mapped != p.Is4In6() || slashed != (suffix != "") || slashed && suffix != "/"+digits {
			t.Fatalf("ParseAddr(%q) = %v %q %v", v, a, suffix, mapped)
		}
		if _, err := identity.Pseudonyms(drawKey, []identity.Original{{Class: identity.IP, Value: v}},
			identity.Options{}); err != nil {
			t.Fatalf("an address ParseAddr reads, %q, could not be drawn: %v", v, err)
		}
	})
}
