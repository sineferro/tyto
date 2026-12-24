// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/platform"
)

// An entry written for a set reads back as the capture it was made of, so that one a proposal lists again is kept whole.
func TestEntryMap(t *testing.T) {
	for _, c := range []platform.Capture{
		{Sanitized: "cap"},
		{Machine: "mach", On: []string{"a", "b"}, Levels: map[string]string{"bmc": "L1", "sat": "L2"},
			HostPower: platform.PowerOff, States: []string{"s"}, Unit: "u1",
			Defects: []platform.Defect{{Path: "/redfish/v1", Breaks: "duplicate-name"}}},
	} {
		var got platform.Capture
		if err := yaml.Unmarshal(Emit(entryMap(c)), &got); err != nil || !reflect.DeepEqual(got, c) {
			t.Errorf("entryMap(%+v) reads back as %+v, %v", c, got, err)
		}
	}
}
