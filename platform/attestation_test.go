// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// attestOf is the attestation capability of parts.
func attestOf(parts ...string) string {
	return "{attestation: {parts: [" + strings.Join(parts, ", ") + "]}}"
}

// attested is a part entry for gpu1 with the shows given, none where empty.
func attested(shows ...string) string {
	if len(shows) == 0 {
		return "{part: gpu1, integrity: /redfish/v1/ComponentIntegrity/G1}"
	}
	return "{part: gpu1, integrity: /redfish/v1/ComponentIntegrity/G1, shows: [" + strings.Join(shows, ", ") + "]}"
}

// shown is a symptom form of symptom at at, of value.
func shown(symptom, at, value string) string {
	return fmt.Sprintf("{symptom: %s, at: '%s', value: '%s'}", symptom, at, value)
}

const integrityHealth = "/redfish/v1/ComponentIntegrity/G1#/Status/Health"

// The attestation capability loads with each symptom's forms, at each bound, and is refused one past a bound, with a word
// out of its list, a place not well formed, a part or resource named twice, or a part the hardware does not hold.
func TestAttestationParameters(t *testing.T) {
	t.Parallel()
	many := func(n int, each func(i int) string) string {
		vs := make([]string, n)
		for i := range vs {
			vs[i] = each(i)
		}
		return strings.Join(vs, ", ")
	}
	for _, c := range []struct {
		name, caps string
		loads      bool
		want       error
	}{
		{"a part with no forms", attestOf(attested()), true, nil},
		{"a part with a form of each symptom", attestOf(attested(shown("mismatch", integrityHealth, "Critical"),
			shown("missing-certificate", "{system}/Processors/G1#/Status/State", "Absent"),
			shown("recovery", "/redfish/v1/Chassis/1#/Oem/A~1B/State", "Recovery"))), true, nil},
		{"64 forms", attestOf(attested(many(64, func(int) string { return shown("mismatch", integrityHealth, "C") }))),
			true, nil},
		{"65 forms", attestOf(attested(many(65, func(int) string { return shown("mismatch", integrityHealth, "C") }))),
			false, platform.ErrMalformed},
		{"no parts", attestOf(), false, platform.ErrMalformed},
		{"65 parts", attestOf(many(65, func(i int) string {
			return fmt.Sprintf("{part: gpu%d, integrity: /redfish/v1/ComponentIntegrity/G%d}", i, i)
		})), false, platform.ErrMalformed},
		{"a part with no id", attestOf("{integrity: /redfish/v1/ComponentIntegrity/G1}"), false, platform.ErrMalformed},
		{"a part whose id is no name", attestOf("{part: 'gpu 1', integrity: /redfish/v1/ComponentIntegrity/G1}"), false,
			platform.ErrMalformed},
		{"a part with no integrity resource", attestOf("{part: gpu1}"), false, platform.ErrMalformed},
		{"an integrity resource not a path", attestOf("{part: gpu1, integrity: ComponentIntegrity/G1}"), false,
			platform.ErrMalformed},
		{"a part named twice", attestOf(attested(), "{part: gpu1, integrity: /redfish/v1/ComponentIntegrity/G2}"), false,
			platform.ErrMalformed},
		{"an integrity resource named twice", attestOf(attested(),
			"{part: baseboard, integrity: /redfish/v1/ComponentIntegrity/G1}"), false, platform.ErrMalformed},
		{"a symptom of no word", attestOf(attested(shown("tampered", integrityHealth, "Critical"))), false,
			platform.ErrMalformed},
		{"a form at a place with no pointer", attestOf(attested(shown("mismatch", "/redfish/v1/ComponentIntegrity/G1",
			"Critical"))), false, platform.ErrMalformed},
		{"a form at the root", attestOf(attested(shown("mismatch", "/redfish/v1/ComponentIntegrity/G1#", "Critical"))),
			false, platform.ErrMalformed},
		{"a form at a pointer badly escaped", attestOf(attested(shown("mismatch", "/redfish/v1/C#/a~2", "Critical"))), false,
			platform.ErrMalformed},
		{"a form at a path not a path", attestOf(attested(shown("mismatch", "C/G1#/Status", "Critical"))), false,
			platform.ErrMalformed},
		{"a form of no value", attestOf(attested(shown("mismatch", integrityHealth, ""))), false, platform.ErrMalformed},
		{"a form of 512 bytes", attestOf(attested(shown("mismatch", integrityHealth, strings.Repeat("x", 512)))), true,
			nil},
		{"a form of 513 bytes", attestOf(attested(shown("mismatch", integrityHealth, strings.Repeat("x", 513)))), false,
			platform.ErrMalformed},
		{"a part the hardware does not hold", attestOf("{part: gpu9, integrity: /redfish/v1/ComponentIntegrity/G9}"), false,
			platform.ErrReference},
		{"a computer for a part", attestOf("{part: host, integrity: /redfish/v1/ComponentIntegrity/H}"), false,
			platform.ErrReference},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(c.caps)}), b1)
			if c.loads != (err == nil) || err != nil && !errors.Is(err, c.want) {
				t.Fatalf("Load = %v; want it to load: %v, else %v", err, c.loads, c.want)
			}
			if err != nil {
				if strings.Contains(err.Error(), "gpu") || strings.Contains(err.Error(), "Integrity") {
					t.Errorf("the refusal %q quotes the set", err)
				}
				return
			}
			if got := p.Sets["bmc"].Capabilities.Attestation; got == nil || len(got.Parts) == 0 {
				t.Errorf("loaded as %+v, want the parts named", got)
			}
		})
	}
}
