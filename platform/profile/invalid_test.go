// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"maps"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

// invalidForms states an invalid form for three surfaces of the BMC and one of a relayed controller.
const invalidForms = `defaults:
  bodies:
    invalid:
      sensor-reading: {value: {reading: omitted, state: Absent, health: Critical}, from: manual}
      legacy: {value: {reading: last, resource: kept}, from: provisional}
      listed: {value: {reading: "null", state: UnavailableOffline, resource: dropped}, from: manual}
  relays:
    rly:
      bodies:
        invalid: {sensor-reading: {value: {state: Disabled, resource: unlisted}, from: manual}}
`

func TestInvalidForms(t *testing.T) {
	t.Run("the forms are read by surface, each part as written, for the BMC and a relayed controller", func(t *testing.T) {
		table, err := famOf(head + invalidForms)
		if err != nil {
			t.Fatal(err)
		}
		p := table.Defaults["fam"]
		want := map[profile.Surface]profile.Value[profile.Invalid]{
			profile.SensorReading: {V: profile.Invalid{Reading: profile.Omitted, State: "Absent", Health: "Critical"},
				From: profile.Manual},
			profile.Legacy: {V: profile.Invalid{Reading: profile.Last, Resource: profile.Kept}, From: profile.Provisional},
			profile.Listed: {V: profile.Invalid{Reading: profile.Null, State: "UnavailableOffline", Resource: profile.Dropped},
				From: profile.Manual},
		}
		if got := p.Bodies.Invalid; !maps.Equal(got, want) {
			t.Errorf("Invalid = %+v, want %+v", got, want)
		}
		rly := map[profile.Surface]profile.Value[profile.Invalid]{
			profile.SensorReading: {V: profile.Invalid{State: "Disabled", Resource: profile.Unlisted}, From: profile.Manual}}
		if got := p.Relays["rly"].Bodies.Invalid; !maps.Equal(got, rly) {
			t.Errorf("the relayed controller's Invalid = %+v, want %+v", got, rly)
		}
	})
	t.Run("each form in use is listed by its surface, as a row shows it", func(t *testing.T) {
		table, err := famOf(head + invalidForms)
		if err != nil {
			t.Fatal(err)
		}
		rows := map[string]any{}
		for _, s := range table.Defaults["fam"].Sourced(profile.Scope{Modelled: true}) {
			rows[s.Name] = s.Value
		}
		for name, want := range map[string]string{
			"sensor-reading invalid form": "reading omitted, state Absent, health Critical",
			"legacy invalid form":         "reading last, resource kept",
			"listed invalid form":         "reading null, state UnavailableOffline, resource dropped",
		} {
			if rows[name] != want {
				t.Errorf("row %q = %v, want %q", name, rows[name], want)
			}
		}
	})
	t.Run("a family that states none has none", func(t *testing.T) {
		table, err := famOf(head)
		if err != nil {
			t.Fatal(err)
		}
		if got := table.Defaults["fam"].Bodies.Invalid; len(got) != 0 {
			t.Errorf("Invalid = %+v, want none", got)
		}
	})
	for _, c := range []struct{ name, body, said string }{
		{"a form for the reports", "defaults: {bodies: {invalid: {report: {value: {reading: \"null\"}, from: manual}}}}\n",
			"is not a valid family: an invalid form for the reports, or a status word that is not one"},
		{"a state that is not a word", "defaults: {bodies: {invalid: {legacy: {value: {state: 'Not Here'}, from: manual}}}}\n",
			"is not a valid family: an invalid form for the reports, or a status word that is not one"},
		{"a health that is not a word", "defaults: {relays: {rly: {bodies: {invalid: {legacy: {value: {health: 'OK!'}, " +
			"from: manual}}}}}}\n", "is not a valid family: an invalid form for the reports, or a status word that is not one"},
		{"a reading form tyto has none of", "defaults: {bodies: {invalid: {legacy: {value: {reading: zero}, from: manual}}}}\n",
			"has a value of the wrong type"},
		{"a listing tyto has none of", "defaults: {bodies: {invalid: {legacy: {value: {resource: hidden}, from: manual}}}}\n",
			"has a value of the wrong type"},
		{"a surface tyto has none of", "defaults: {bodies: {invalid: {gauge: {value: {reading: last}, from: manual}}}}\n",
			"has a value of the wrong type"},
		{"a form without its source", "defaults: {bodies: {invalid: {legacy: {value: {reading: last}}}}}\n",
			"is not a valid family: a value without its source"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			_, err := famOf(head + c.body)
			refusedAs(t, err, c.said)
		})
	}
}
