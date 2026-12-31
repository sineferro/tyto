// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestWrong(t *testing.T) {
	for _, c := range []struct {
		name, validity string
		want           map[string]uint64
	}{
		{"each that is one", `{"failures": [{"kind": "panic"}, {"kind": "host"}], "scheduleFailed": 3, "solCharactersLost": 4}`,
			map[string]uint64{"failures": 2, "scheduleFailed": 3, "solCharactersLost": 4}},
		{"none of something", `{"failures": [], "scheduleFailed": 0, "solCharactersLost": null}`, nil},
		{"what is assumed or dropped", `{"requestsDropped": 5, "ipmiRequestsDropped": 5, "divergences": [{"kind": "x"}],
			"unmodelledWrite": [{"count": 1}], "source": [{}], "exposure": true}`, nil},
		{"one that is not known", `{"newlyFailed": 7}`, nil},
		{"another form", `{"failures": "many", "scheduleFailed": -1, "solCharactersLost": 2}`,
			map[string]uint64{"solCharactersLost": 2}},
		{"nothing", ``, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (Status{Validity: json.RawMessage(c.validity)}).Wrong(); !maps.Equal(got, c.want) {
				t.Errorf("it is %v, want %v", got, c.want)
			}
		})
	}
}
