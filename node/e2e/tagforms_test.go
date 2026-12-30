// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
)

// formsServed serves m's sanitized capture on its family as edit changes it, with pins taken as writes and the seed
// given.
func formsServed(t *testing.T, m *machines.M, seed string, edit func(*profile.Profile)) *replay {
	t.Helper()
	return formsServedFrom(t, m, m.Sanitized(t, fixtures.CaptureDirPasses), seed, edit)
}

// formsServedFrom is formsServed of the capture at dir.
func formsServedFrom(t *testing.T, m *machines.M, dir, seed string, edit func(*profile.Profile)) *replay {
	t.Helper()
	table := profiledAs(m.Families(t), m.Machine.Family, edit)
	s := importedAs(t, dir, m.Machine.Family, table)
	return replayingOn(t, s, table, func(c *rig) { c.PinWrites, c.Seed = true, []byte(seed) })
}

func names(hs []wire.Header) []string {
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = h.Name
	}
	return out
}

// sourcedNames are the names of the rows of the node's validity that name a value, as given.
func sourcedNames(r *replay) []string {
	var out []string
	for _, s := range r.n.Validity().Source {
		out = append(out, s.Name)
	}
	return out
}

// An error answer of a form the capture holds none of, an unknown member of a collection whose form the family states,
// goes out on the head the family states for the form; a form the capture holds one of keeps the captured head, and its
// stated head is listed in no row.
func TestServedErrorHeads(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-457", func(t *testing.T) {
		m := machines.Named(t, "forms")
		r := formsServed(t, m, "heads", func(p *profile.Profile) {
			p.Errors.Members = map[string]profile.Value[profile.Form]{"ComputerSystemCollection": manual(profile.Empty)}
			p.Errors.Heads = map[profile.Form]profile.Value[[][]string]{
				profile.Empty: manual([][]string{{"X-Absent", "1"}, {"Content-Length", "0"}, {"Date", ""}}),
				profile.Page:  manual([][]string{{"X-Never", "1"}}),
			}
		})
		got := r.Fetch(t, "GET", "/redfish/v1/Systems/TytoNoSuchSystem")
		if want := []string{"X-Absent", "Content-Length", "Date"}; got.Status != 404 || !slices.Equal(names(got.Headers), want) ||
			len(got.Body) != 0 || wire.Values(got.Headers, "X-Absent")[0] != "1" {
			t.Errorf("GET of an unknown system = %d %v %q, want an empty 404 on the stated head %v", got.Status, got.Headers,
				got.Body, want)
		}
		rows := sourcedNames(r)
		if !slices.Contains(rows, "empty error head") || slices.Contains(rows, "page error head") {
			t.Errorf("rows %q; want the empty form's head listed, and not the page's, which the capture's own answer heads",
				rows)
		}
	})
}

// A relayed controller's stated head of a form its own capture answers in is listed in no row; another form's is.
func TestServedRelayErrorHeads(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	id := string(ownedBy(t, m, m.Relayed(0)))
	gone := m.Relayed(0) + "/TytoGone"
	dir := redumped(t, m.Sanitized(t, fixtures.CaptureDirPasses), func(recs []answerer.Record) []answerer.Record {
		return append(recs, answerer.Record{Path: gone, Status: 404, Headers: []answerer.Header{{Name: "Content-Length",
			Value: "0"}, {Name: "X-Relayed-Absent", Value: "1"}}})
	})
	r := formsServedFrom(t, m, dir, "heads", func(p *profile.Profile) {
		p.Relays = maps.Clone(p.Relays)
		rl := p.Relays[id]
		rl.Errors.Heads = map[profile.Form]profile.Value[[][]string]{
			profile.Empty: manual([][]string{{"X-Never", "1"}}), profile.Page: manual([][]string{{"X-Page", "1"}})}
		p.Relays[id] = rl
	})
	var rows []string
	for _, s := range r.n.Validity().Source {
		if s.Controller == id {
			rows = append(rows, s.Name)
		}
	}
	if !slices.Contains(rows, "relayed page error head") || slices.Contains(rows, "relayed empty error head") {
		t.Errorf("rows of %s: %q; want the page form's head listed, and not the empty form's, which its capture heads", id,
			rows)
	}
}

// A body a write changed is tagged by a seeded rule drawn under the node's seed: no digest of the body, the same for
// the same seed, and another for another seed, a relayed controller's as the BMC's.
func TestServedSeededTags(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-458", func(t *testing.T) {
		seeded := manual(profile.ETag{Digits: 12, Seeded: true})
		for _, c := range []struct{ machine, path string }{{"plain", ""}, {"relay", "relayed"}} {
			m := machines.Named(t, c.machine)
			path := m.System()
			edit := func(p *profile.Profile) { p.Bodies.ETag = seeded }
			if c.path == "relayed" {
				path, edit = m.Relayed(0), func(p *profile.Profile) {
					id := string(ownedBy(t, m, m.Relayed(0)))
					p.Relays = maps.Clone(p.Relays)
					r := p.Relays[id]
					r.Bodies.ETag = seeded
					p.Relays[id] = r
				}
			}
			pinned := func(seed string) (captured, served *wire.Response) {
				r := formsServed(t, m, seed, edit)
				captured = r.Fetch(t, "GET", path)
				if got := r.Fetch(t, "PATCH", path, `{"Name":"Pinned"}`); got.Status/100 != 2 {
					t.Fatalf("%s: PATCH %s = %d, want it pinned", m.Name, path, got.Status)
				}
				return captured, r.Fetch(t, "GET", path)
			}
			captured, a := pinned("seed-a")
			_, again := pinned("seed-a")
			_, b := pinned("seed-b")
			tag := wire.Values(a.Headers, "ETag")
			was := wire.Values(captured.Headers, "ETag")
			if len(tag) != 1 || len(was) != 1 || !regexp.MustCompile(`^"[0-9a-f]{12}"$`).MatchString(tag[0]) || tag[0] == was[0] {
				t.Fatalf("%s: the pinned body's tag %q, captured %q; want a fresh tag of 12 digits", m.Name, tag, was)
			}
			if digest := (profile.ETag{Digits: 12}).Tag(nil, "", was[0], captured.Body, a.Body); tag[0] == digest {
				t.Errorf("%s: the tag %s is the body's digest", m.Name, tag[0])
			}
			if other := wire.Values(again.Headers, "ETag"); !slices.Equal(other, tag) {
				t.Errorf("%s: the same seed tags %q, then %q; want one tag", m.Name, tag, other)
			}
			if other := wire.Values(b.Headers, "ETag"); slices.Equal(other, tag) {
				t.Errorf("%s: another seed tags %q too, want another tag", m.Name, other)
			}
		}
	})
}

// A body that repeats its tag repeats the fresh one where the family states that it does, and drops it with the tag.
func TestServedBodyTags(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-459", func(t *testing.T) {
		m := machines.Named(t, "forms")
		pinned := func(rule profile.ETag) (string, *string) {
			r := formsServed(t, m, "body-tags", func(p *profile.Profile) { p.Bodies.ETag = manual(rule) })
			if got := r.Fetch(t, "PATCH", m.System(), `{"Name":"Pinned"}`); got.Status/100 != 2 {
				t.Fatalf("PATCH = %d, want it pinned", got.Status)
			}
			got := r.Fetch(t, "GET", m.System())
			var v struct {
				Tag *string `json:"@odata.etag"`
			}
			if err := json.Unmarshal(got.Body, &v); err != nil {
				t.Fatal(err)
			}
			tags := wire.Values(got.Headers, "ETag")
			if len(tags) == 0 {
				return "", v.Tag
			}
			return tags[0], v.Tag
		}
		if head, body := pinned(profile.ETag{Digits: 12, InBody: profile.AsHeader}); head == "" || body == nil || *body != head {
			t.Errorf("12 digits, repeated: head %q, body %v; want the body to repeat the head", head, body)
		}
		if head, body := pinned(profile.ETag{InBody: profile.AsHeader}); head != "" || body != nil {
			t.Errorf("no digits, repeated: head %q, body %v; want no tag in either", head, body)
		}
		if head, body := pinned(profile.ETag{}); head != "" || body == nil {
			t.Errorf("no digits, no repeat stated: head %q, body %v; want the body's own tag kept", head, body)
		}
	})
}
