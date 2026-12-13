// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"strconv"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

// writeForms are a Writes' refusals and answers by the name Sourced lists each under.
func writeForms(w profile.Writes) map[string]profile.Value[profile.Refusal] {
	return map[string]profile.Value[profile.Refusal]{
		"write applied": w.Done, "write while not ready": w.NotReady, "write in lockdown": w.Lockdown,
		"property not writable": w.NotWritable, "value not in list": w.NotInList, "value of another type": w.TypeError,
		"value too long": w.Format, "malformed write": w.Malformed, "action not supported": w.Unsupported,
		"write the machine refused": w.Machine, "create of what exists": w.Exists,
		"create missing a property": w.Missing, "create past the limit": w.Limit,
		"write under a stale tag": w.Precondition,
	}
}

func TestWrites(t *testing.T) {
	t.Run("a write value is listed by its status and message with its source, the annotated form beside", func(t *testing.T) {
		w := loads(t, levelFam).Defaults["fam"].Writes
		listed := map[string]profile.Sourced{}
		for _, s := range (profile.Profile{Writes: w}.Sourced(profile.Scope{Modelled: true})) {
			listed[s.Name] = s
		}
		for name, v := range writeForms(w) {
			wantValue := strconv.Itoa(v.V.Status) + " " + v.V.Message
			if s := listed[name]; s.Value != wantValue || s.From != v.From {
				t.Errorf("%s is listed as %+v, want %q from %s", name, s, wantValue, v.From)
			}
		}
		if s := listed["property refusal under the property"]; s.Value != "true" || s.From != w.Annotated.From {
			t.Errorf("the annotated form is listed as %+v, want true from its source", s)
		}
	})
	t.Run("every level answers writes in a form no capture holds, each listed with its source", func(t *testing.T) {
		table := loads(t, levelFam)
		levels := map[string]profile.Profile{"defaults": table.Defaults["fam"]}
		for k, p := range table.Images {
			levels[k.Line+k.Channel+k.Version] = p
		}
		for name, p := range levels {
			listed := map[string]profile.Sourced{}
			for _, s := range (profile.Profile{Writes: p.Writes}.Sourced(profile.Scope{Modelled: true})) {
				listed[s.Name] = s
			}
			for form, v := range writeForms(p.Writes) {
				if v.V.Status < 200 || v.V.Status > 599 || v.From == profile.Capture || v.From == "" {
					t.Errorf("%s: %s = %+v, want a status from a stated source other than a capture", name, form, v)
				}
				if s, ok := listed[form]; !ok || s.From != v.From {
					t.Errorf("%s: %s is listed as %+v, want it with its source %s", name, form, s, v.From)
				}
			}
			if s, ok := listed["property refusal under the property"]; !ok || s.From != p.Writes.Annotated.From ||
				s.Value != "true" || !p.Writes.Annotated.V {
				t.Errorf("%s: the annotated form is listed as %+v, want true from its source", name, s)
			}
			if len(listed) != 15 {
				t.Errorf("%s: %d write values listed, want 15", name, len(listed))
			}
		}
	})
	t.Run("a captured value is not listed", func(t *testing.T) {
		w := loads(t, levelFam).Defaults["fam"].Writes
		w.Lockdown.From = profile.Capture
		w.Annotated.From = profile.Capture
		for _, s := range (profile.Profile{Writes: w}.Sourced(profile.Scope{Modelled: true})) {
			if s.Name == "write in lockdown" || s.Name == "property refusal under the property" {
				t.Errorf("the captured %s is listed: %+v", s.Name, s)
			}
		}
		if got := len(profile.Profile{Writes: w}.Sourced(profile.Scope{Modelled: true})); got != 13 {
			t.Errorf("%d write values listed with two captured, want 13", got)
		}
	})
	t.Run("a family that restates no write form takes the baseline's, provisional, but the stale-tag one", func(t *testing.T) {
		w := loads(t, head).Defaults["fam"].Writes
		for name, v := range writeForms(w) {
			if name == "write under a stale tag" {
				if v.V != (profile.Refusal{}) {
					t.Errorf("the baseline gives the stale-tag form: %+v", v)
				}
				continue
			}
			if v.From != profile.Provisional || v.V.Status < 200 || v.V.Status > 599 {
				t.Errorf("%s = %+v, want a status from the baseline as provisional", name, v)
			}
		}
	})
	t.Run("a form a family gives replaces the baseline's whole, and the others stay", func(t *testing.T) {
		w := loads(t, head+"defaults: {writes: {done: {value: {status: 200, form: empty}, from: manual}}}\n").
			Defaults["fam"].Writes
		if w.Done.V.Status != 200 || w.Done.From != profile.Manual {
			t.Errorf("done = %+v, want the family's 200 from manual", w.Done)
		}
		if w.NotReady.From != profile.Provisional {
			t.Errorf("notReady = %+v, want the baseline's, provisional", w.NotReady)
		}
	})
}
