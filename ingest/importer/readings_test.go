// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"slices"
	"testing"
)

// A query on a path in records is an answer to that query alone.
func TestRecordReadings(t *testing.T) {
	t.Run("a query", func(t *testing.T) {
		recs := []rec{native(root, serviceRoot), native(root+"/Systems", `{"Name":"bare"}`),
			native(root+"/Systems?$top=1", `{"Name":"query"}`)}
		s, _ := fromRecs(t, byMarked(), recs...)
		if r, ok := s.Query(root+"/Systems", "$top=1"); !ok || string(r.Body) != `{"Name":"query"}` {
			t.Errorf("the query's answer: %q (found %v)", r.Body, ok)
		}
		if got := paths(s.Resources()); !slices.Equal(got, []string{root, root + "/Systems"}) {
			t.Errorf("resources %q, want the two bare paths", got)
		}
		if _, ok := s.Query(root+"/Systems", ""); ok {
			t.Error("the bare answer was kept as an empty query")
		}
	})
}

// A path captured only in its slashed form is found at its bare path too, since a service answers both alike; a bare
// path that was captured itself, as an answer, a failure or one form of a pair, keeps what it had.
func TestSlashOnlyForms(t *testing.T) {
	t.Run("captured only slashed", func(t *testing.T) {
		recs := []rec{native(root+"/", serviceRoot), native(root+"/Systems/", `{"Name":"slashed"}`),
			native(root+"/Chassis//", `{"Name":"doubled"}`)}
		s, _ := fromRecs(t, byMarked(), recs...)
		if got, want := paths(s.Resources()), []string{root + "/", root + "/Chassis//", root + "/Systems/"}; !slices.Equal(got,
			want) {
			t.Errorf("resources %q, want %q: each kept once, as captured", got, want)
		}
		for bare, want := range map[string]string{root: serviceRoot, root + "/Systems": `{"Name":"slashed"}`} {
			if r, ok := s.Resource(bare); !ok || string(r.Body) != want {
				t.Errorf("%s: %q (found %v), want the slashed form's body", bare, r.Body, ok)
			}
		}
		for _, p := range []string{root + "/Systems//", root + "/Chassis/", root + "/Chassis"} {
			if r, ok := s.Resource(p); ok {
				t.Errorf("%s found %q: only one trailing slash is dropped, and only from a bare path", p, r.Path)
			}
		}
	})
	t.Run("the bare form failed", func(t *testing.T) {
		recs := []rec{native(root, serviceRoot), failed(root+"/Chassis", 404, "", ""),
			native(root+"/Chassis/", `{"Name":"slashed"}`)}
		s, _ := fromRecs(t, byMarked(), recs...)
		if r, ok := s.Resource(root + "/Chassis"); ok {
			t.Errorf("the failed bare form found %q", r.Body)
		}
		if _, ok := s.Failure(root + "/Chassis"); !ok {
			t.Error("the bare form's failure was lost")
		}
	})
	t.Run("both forms captured", func(t *testing.T) {
		recs := []rec{native(root, `{"@odata.id": "/redfish/v1", "L": {"@odata.id": "/redfish/v1/Systems/"}}`),
			native(root+"/Systems", `{"Name":"unslashed"}`), native(root+"/Systems/", `{"Name":"slashed"}`)}
		s, _ := fromRecs(t, byMarked(), recs...)
		if got, ok := s.Alias(root + "/Systems"); !ok || got != root+"/Systems/" {
			t.Errorf("alias %q (%v), want the slashed form the root links", got, ok)
		}
		if r, ok := s.Resource(root + "/Systems"); ok {
			t.Errorf("the aliased bare form found %q; it is reached through its alias", r.Body)
		}
		if r, ok := s.Resource(root + "/Systems/"); !ok || string(r.Body) != `{"Name":"slashed"}` {
			t.Errorf("the kept form: %q (found %v)", r.Body, ok)
		}
	})
}
