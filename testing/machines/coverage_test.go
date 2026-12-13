// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/machines"
)

// Every answer format a machine or family file can switch on is on in some machine of the test roost, so the replay,
// scenario and fresh-tag tests that run on those machines serve it; testing/build pins how each is written.
func TestRoostCoversFormats(t *testing.T) {
	t.Parallel()
	ms, err := machines.Of(machines.Own(t))
	if err != nil {
		t.Fatal(err)
	}
	on := map[string]bool{}
	for _, m := range ms {
		for _, s := range m.Machine.Styles {
			on["encoding "+s.Encoding] = on["encoding "+s.Encoding] || s.Encoding != ""
			on["indent"] = on["indent"] || s.Indent != nil
			on["skew"] = on["skew"] || s.Skew != nil
			if e := s.ETag; e != nil {
				for name, set := range map[string]bool{"etag seeded": e.Seeded, "etag withPath": e.WithPath,
					"etag upper": e.Upper, "etag quoted": e.Quoted, "etag weak": e.Weak, "etag inBody": e.InBody} {
					on[name] = on[name] || set
				}
			}
			on["header twice"] = on["header twice"] || slices.ContainsFunc(s.Headers, func(h []string) bool {
				return len(h) == 3 && h[2] == "twice"
			})
		}
		for _, a := range []*roost.Answer{m.Machine.Answers.Unauthorized, m.Machine.Answers.Top} {
			on["answers first"] = on["answers first"] || a != nil && len(a.First) > 0
		}
		table := m.Families(t)
		profiles := []profile.Profile{table.Defaults[m.Machine.Family]}
		for k, p := range table.Images {
			if k.Family == m.Machine.Family {
				profiles = append(profiles, p)
			}
		}
		for _, p := range profiles {
			for _, b := range append([]profile.Bodies{p.Bodies}, relayBodies(p)...) {
				on["family etag withoutDateTime"] = on["family etag withoutDateTime"] || b.ETag.V.WithoutDateTime
				on["family etag upper"] = on["family etag upper"] || b.ETag.V.Upper
			}
		}
	}
	for _, want := range []string{"encoding compact", "encoding sorted", "encoding indented", "indent", "skew",
		"etag seeded", "etag withPath", "etag upper", "etag quoted", "etag weak", "etag inBody", "header twice",
		"answers first", "family etag withoutDateTime", "family etag upper"} {
		if !on[want] {
			t.Errorf("no machine of the test roost switches on %s", want)
		}
	}
}

// relayBodies are the body rules p gives each relayed controller.
func relayBodies(p profile.Profile) []profile.Bodies {
	var out []profile.Bodies
	for _, r := range p.Relays {
		out = append(out, r.Bodies)
	}
	return out
}

// fixed draws the same value for every field, so a seeded tag shows it.
type fixed struct{}

func (fixed) Draw(string, string) int            { return 0 }
func (fixed) Hex(_, _ string, digits int) string { return strings.Repeat("c", digits) }

// The pair machine serves the formats only it switches on: a refusal with its first header put first, and a far
// controller's ETag drawn from the seed rather than hashed from the body.
func TestPairServesItsFormats(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "pair")
	tree := m.Tree(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	refused, ok, err := tree.Refused(m.System(), at)
	if err != nil || !ok || len(refused.Headers) == 0 || refused.Headers[0][0] != "WWW-Authenticate" {
		t.Errorf("refused %+v, %v, %v; want WWW-Authenticate put first", refused.Headers, ok, err)
	}
	far := ""
	for i := 0; m.Path("ComputerSystem", i) != ""; i++ {
		if p := m.Path("ComputerSystem", i); m.Resource(t, p).Style == "far" {
			far = p
		}
	}
	if far == "" {
		t.Fatal("the pair machine has no system on its far controller")
	}
	var etag string
	for _, h := range tree.Head(far, []byte(`{}`), at, fixed{}) {
		if h[0] == "ETag" {
			etag = h[1]
		}
	}
	if want := `"` + strings.Repeat("C", 12) + `"`; etag != want {
		t.Errorf("%s: ETag %q, want the seed's draw %s", far, etag, want)
	}
}
