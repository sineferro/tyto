// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"regexp"
	"testing"
)

// What is kept of a body is what its names and patterns say, whatever pointers are spared the patterns.
func TestKept(t *testing.T) {
	patterns := []*regexp.Regexp{memberRef, wildcardValue, partSerial}
	for p, want := range map[string]bool{
		"/Members/0/@odata.id": true, "/Members/x/@odata.id": false, "/Members/0/Links/@odata.id": false, "/@odata.id": false,
		"/Wildcards/1/Values/2": true, "/Wildcards/1/Values/2/x": false, "/Oem/Wildcards/1/Values/2": false,
		"/SerialNumber": true, "/PowerSupplies/3/SerialNumber": true, "/Assemblies/0/SerialNumber": true,
		"/Fans/0/SerialNumber": false, "/PowerState": true, "/Oem/PowerState": false, "/A/B/Reading": true,
		"/Name": false, "": false,
	} {
		if got := kept([]byte(p)); got != want {
			t.Errorf("kept(%q) = %v, want %v", p, got, want)
		}
		for _, re := range patterns {
			if re.MatchString(p) && !kept([]byte(p)) {
				t.Errorf("%q matches %s and is not kept", p, re)
			}
		}
	}
}
