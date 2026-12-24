// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"bytes"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

type queryKey struct{ path, query string }

// Store is an imported capture, immutable once Import returns it.
type Store struct {
	resources, failures []Resource // by path
	aliases             map[string]string
	queries             map[queryKey]Resource
	probes              []Probe
	hostState           map[string]string
	key                 Key
	keyed               bool
	image               Image
	imaged              bool
	relays              map[string]Image // each relayed controller's level parts, by id
	family              string
	volatile            capdir.Volatile
	hasVolatile         bool
	defects             map[string]redfish.Fault
}

func (r Resource) copied() Resource {
	r.Headers, r.Body, r.Escaped = slices.Clone(r.Headers), bytes.Clone(r.Body), slices.Clone(r.Escaped)
	if r.Timing != nil {
		t := *r.Timing
		r.Timing = &t
	}
	return r
}

func copies(list []Resource) []Resource {
	out := make([]Resource, len(list))
	for i, r := range list {
		out[i] = r.copied()
	}
	return out
}

func find(list []Resource, path string) (Resource, bool) {
	i, ok := at(list, path)
	if !ok {
		return Resource{}, false
	}
	return list[i].copied(), true
}

// Resources are the 2xx answers kept, by path.
func (s *Store) Resources() []Resource { return copies(s.resources) }

// Lent are the 2xx answers kept, by path, not copied: each shares its headers, body and timing with the store, for a
// caller that changes none of them, so that reading a whole capture does not hold it twice.
func (s *Store) Lent() iter.Seq[Resource] { return slices.Values(s.resources) }

// Resource is the resource kept at path. A bare path captured in no form of its own, as an answer, a failure or an
// alias, finds its slashed form when only that one was captured, since a service answers both alike.
func (s *Store) Resource(path string) (Resource, bool) {
	if r, ok := find(s.resources, path); ok || path == "" || strings.HasSuffix(path, "/") {
		return r, ok
	}
	if _, failed := at(s.failures, path); failed {
		return Resource{}, false
	}
	if _, aliased := s.aliases[path]; aliased {
		return Resource{}, false
	}
	return find(s.resources, path+"/")
}

func at(list []Resource, path string) (int, bool) {
	return slices.BinarySearchFunc(list, path, func(r Resource, p string) int { return strings.Compare(r.Path, p) })
}

// Alias is the kept path of the slash form path, which also answered.
func (s *Store) Alias(path string) (string, bool) {
	kept, ok := s.aliases[path]
	return kept, ok
}

// Failures are the non-2xx answers kept, by path.
func (s *Store) Failures() []Resource { return copies(s.failures) }

// Query is the answer captured for path with exactly the query string query.
func (s *Store) Query(path, query string) (Resource, bool) {
	r, ok := s.queries[queryKey{path, query}]
	return r.copied(), ok
}

// Queries are the query answers kept, by path and then query.
func (s *Store) Queries() []Resource {
	out := make([]Resource, 0, len(s.queries))
	for _, k := range slices.SortedFunc(maps.Keys(s.queries), byQuery) {
		out = append(out, s.queries[k].copied())
	}
	return out
}

// WithoutQueries is a copy of s less the query answers drop names, by path and query, and less the probes whose
// answers they are.
func (s *Store) WithoutQueries(drop func(path, query string) bool) *Store {
	c := *s
	c.queries = maps.Clone(s.queries)
	maps.DeleteFunc(c.queries, func(k queryKey, _ Resource) bool { return drop(k.path, k.query) })
	c.probes = slices.DeleteFunc(slices.Clone(s.probes), func(p Probe) bool {
		return p.Answer != nil && p.Answer.Query != "" && drop(p.Answer.Path, p.Answer.Query)
	})
	return &c
}

// Probes are a capture directory's probes, in its order.
func (s *Store) Probes() []Probe {
	out := slices.Clone(s.probes)
	for i, p := range out {
		if p.Answer != nil {
			a := p.Answer.copied()
			out[i].Answer = &a
		}
	}
	return out
}

// Defects are the defects the input was declared to hold, by path and, for one answer alone, query.
func (s *Store) Defects() map[string]redfish.Fault { return maps.Clone(s.defects) }

// HostState maps each system to the PowerState its body reports.
func (s *Store) HostState() map[string]string { return maps.Clone(s.hostState) }

// Failure is the failure kept at path, with the controller that answered it when its fingerprint names one.
func (s *Store) Failure(path string) (Resource, bool) { return find(s.failures, path) }

// Family is the family whose split labelled the answers.
func (s *Store) Family() string { return s.family }

// Image is the BMC image's parts, whether or not the rest of the platform key could be derived.
func (s *Store) Image() (Image, bool) { return s.image, s.imaged }

// RelayImage is the parts of the image key of the relayed controller id, as the family's rule for it reads them from
// the capture, and whether the capture gave them.
func (s *Store) RelayImage(id string) (Image, bool) {
	img, ok := s.relays[id]
	return img, ok
}

// Key is the platform key the bodies report, and whether they gave one.
func (s *Store) Key() (Key, bool) { return s.key, s.keyed }

// Volatile is a capture directory's second-pass comparison.
func (s *Store) Volatile() (capdir.Volatile, bool) {
	v := s.volatile
	v.Resources = slices.Clone(v.Resources)
	for i, r := range v.Resources {
		v.Resources[i].Changes = slices.Clone(r.Changes)
		v.Resources[i].Capped = cloned(r.Capped)
		v.Resources[i].ETagChanged = cloned(r.ETagChanged)
		v.Resources[i].LengthChanged = cloned(r.LengthChanged)
	}
	return v, s.hasVolatile
}

func cloned(b *bool) *bool {
	if b == nil {
		return nil
	}
	c := *b
	return &c
}
