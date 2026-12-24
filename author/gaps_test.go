// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
)

// stocked is a roost whose captures directory holds n directories, each with a report file beside it as a capture has.
func stocked(t *testing.T, n int) string {
	t.Helper()
	dir := authortest.Empty(t)
	at := filepath.Join(dir, roostdir.SanitizedDir)
	if err := os.MkdirAll(at, 0o750); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		name := fmt.Sprintf("c%03d", i)
		if err := os.Mkdir(filepath.Join(at, name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(at, name+".sanitize-report.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestListings(t *testing.T) {
	t.Run("T-ROOST-014", func(t *testing.T) {
		t.Run("every capture is listed, however many files sit beside them", func(t *testing.T) {
			got, err := capturesOf(stocked(t, 60))
			if err != nil || len(got) != 60 || !slices.IsSorted(got) {
				t.Errorf("capturesOf = %d names, %v, want the 60 captures in order", len(got), err)
			}
		})
		t.Run("more captures than the bound are refused, never cut short", func(t *testing.T) {
			if got, err := capturesOf(stocked(t, 70)); !errors.Is(err, ErrBounds) {
				t.Errorf("capturesOf = %d names, %v, want %v", len(got), err, ErrBounds)
			}
			was := maxCaptures
			t.Cleanup(func() { maxCaptures = was })
			maxCaptures = 5
			if _, err := capturesOf(stocked(t, 6)); !errors.Is(err, ErrBounds) {
				t.Errorf("capturesOf of 6 against a bound of 5 = %v, want %v", err, ErrBounds)
			}
			if got, err := capturesOf(stocked(t, 5)); err != nil || len(got) != 5 {
				t.Errorf("capturesOf of 5 against a bound of 5 = %d names, %v", len(got), err)
			}
		})
		t.Run("a directory of more entries than the aids read is refused, what is no capture counted", func(t *testing.T) {
			was := maxEntries
			t.Cleanup(func() { maxEntries = was })
			maxEntries = 6 // three captures and their reports
			if got, err := capturesOf(stocked(t, 3)); err != nil || len(got) != 3 {
				t.Errorf("capturesOf of 6 entries against a bound of 6 = %d names, %v, want the 3 captures", len(got), err)
			}
			maxEntries = 5
			if got, err := capturesOf(stocked(t, 3)); !errors.Is(err, ErrBounds) {
				t.Errorf("capturesOf of 6 entries against a bound of 5 = %d names, %v, want %v", len(got), err, ErrBounds)
			}
		})
		t.Run("a directory of more than the bound of entries is refused", func(t *testing.T) {
			dir := authortest.Empty(t)
			at := filepath.Join(dir, "platforms/p")
			if err := os.MkdirAll(at, 0o750); err != nil {
				t.Fatal(err)
			}
			// Made in an order that is neither the names' nor its reverse, as a directory may list them either way.
			for _, n := range []string{"b", "c", "a"} {
				if err := os.WriteFile(filepath.Join(at, n+".yaml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 60 {
				if err := os.WriteFile(filepath.Join(at, fmt.Sprintf(".d%d", i)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, err := roostdir.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			es, err := listing(r.Dir(), "platforms/p", 3)
			var names []string
			for _, e := range es {
				names = append(names, e.Name())
			}
			if want := []string{"a.yaml", "b.yaml", "c.yaml"}; err != nil || !slices.Equal(names, want) {
				t.Errorf("listing of 3 entries among dotfiles = %q, %v, want %q", names, err, want)
			}
			if err := os.WriteFile(filepath.Join(at, "d.yaml"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := listing(r.Dir(), "platforms/p", 3); !errors.Is(err, ErrBounds) {
				t.Errorf("listing of 4 entries against a bound of 3 = %v, want %v", err, ErrBounds)
			}
			if err := os.Remove(filepath.Join(at, "d.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(at, "bad name.yaml"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := listing(r.Dir(), "platforms/p", 4); !errors.Is(err, ErrSets) {
				t.Errorf("listing with a name that is no id = %v, want %v", err, ErrSets)
			}
		})
	})
}

func TestListedFairly(t *testing.T) {
	var gaps []Gap
	for i := range 5 {
		gaps = append(gaps, Gap{Class: Quantity, Pointer: fmt.Sprintf("/q%d", i), Count: 1})
	}
	gaps = append(gaps, Gap{Class: Untagged, Pointer: "/captures", Count: 1}, Gap{Class: State, Pointer: "/s", Count: 2},
		Gap{Class: ETagForm, Pointer: "/e", Count: 3})
	classes := func(gs []Gap) map[string]int {
		n := map[string]int{}
		for _, g := range gs {
			n[g.Class]++
		}
		return n
	}
	if none, _ := rationed(nil, 5); none == nil {
		t.Error("no gaps are listed as nil, which JSON writes as null")
	}
	for _, c := range []struct {
		most int
		want map[string]int
	}{
		{5, map[string]int{ETagForm: 1, Quantity: 5, State: 1, Untagged: 1}},
		{3, map[string]int{ETagForm: 1, Quantity: 3, State: 1, Untagged: 1}},
		{1, map[string]int{ETagForm: 1, Quantity: 1, State: 1, Untagged: 1}},
	} {
		got, more := rationed(slices.Clone(gaps), c.most)
		if !maps.Equal(classes(got), c.want) || more != len(gaps)-len(got) || !slices.IsSortedFunc(got, compareGaps) {
			t.Errorf("listed of %d = %v, %d more, want the classes %v in order and the rest counted", c.most, got, more, c.want)
		}
		if i := slices.IndexFunc(got, func(g Gap) bool { return g.Class == Quantity }); got[i].Pointer != "/q0" {
			t.Errorf("listed of %d keeps %v of a class, want its first", c.most, got[i])
		}
	}
}

func TestProbes(t *testing.T) {
	t.Run("T-ROOST-020", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		o, err := open(Request{Roost: dir, Capture: "cap"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer o.close()
		base, _ := o.table.Select(profile.Key{Family: "plain"})
		answer := func(status int, form importer.BodyClass, c answerer.ID, hs ...string) importer.Probe {
			a := &importer.Resource{Status: status, Form: form, Controller: c}
			for _, h := range hs {
				a.Headers = append(a.Headers, importer.Header{Name: h, Value: "x"})
			}
			return importer.Probe{Answer: a}
		}
		with := func(id capdir.ProbeID, p importer.Probe) importer.Probe { p.ID = id; return p }
		stated := base
		stated.Errors.NotFound = profile.Value[profile.Form]{V: base.Errors.NotFound.V, From: profile.Manual}
		stated.Sessions.Unauthorized = profile.Value[profile.Answer]{V: profile.Answer{Status: 401,
			Headers: [][]string{{"Content-Type", "x"}, {"Date", "x"}}}, From: profile.Manual}
		for _, c := range []struct {
			name string
			p    profile.Profile
			in   importer.Probe
			want string
		}{
			{"a not-found answer of a form the family does not state", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormRedfish, "")), "answer-form /defaults/errors/notFound"},
			{"the same of a relayed controller is the relay's", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormHTML, "satellite")),
				"answer-form /defaults/relays/satellite/errors/notFound"},
			{"a not-found answer the family states", stated,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormRedfish, "")), ""},
			{"a not-found answer of a form no family states", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormOther, "")), ""},
			{"an answer that is no not-found one", base,
				with(capdir.ProbeUnknownPath, answer(200, importer.FormRedfish, "")), ""},
			{"an unauthorised answer the family does not state", base,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Content-Type", "Date")),
				"answer-form /defaults/sessions/unauthorized"},
			{"an unauthorised answer whose headers are in another order", stated,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Date", "Content-Type")),
				"header-order /defaults/sessions/unauthorized/headers"},
			{"an unauthorised answer in the order the family states", stated,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Content-Type", "Date")), ""},
			{"a credentials probe that was not refused", base,
				with(capdir.ProbeNoCredentials, answer(200, importer.FormRedfish, "")), ""},
			{"a probe with no answer", base, importer.Probe{ID: capdir.ProbeUnknownPath}, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				var l lister
				l.probes([]importer.Probe{c.in}, c.p, "families/plain.yaml")
				var got []string
				for _, g := range l.gaps {
					got = append(got, g.Class+" "+g.Pointer)
				}
				if want := slices.DeleteFunc([]string{c.want}, func(s string) bool { return s == "" }); !slices.Equal(got, want) {
					t.Errorf("gaps %v, want %v", got, want)
				}
			})
		}
	})
}
