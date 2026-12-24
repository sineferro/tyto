// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"cmp"
	"slices"
	"strings"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
)

// Tree is a capture as a node's controllers answer from it, each record owned by one controller.
type Tree struct {
	store       Store
	examples    []importer.Resource // the probes' answers, then the failures
	conditional []importer.Probe    // the answered probes that sent a tag to be matched against the resource's
	heads       map[answerer.ID][]wire.Header
	queried     queries
	*layout
}

// layout is what a capture's paths and heads say, which no identity it is served under changes. Nothing changes it once it
// is made.
type layout struct {
	owners   map[string]answerer.ID   // each 2xx resource's controller, by its path without a trailing slash
	depth    int                      // the most segments of any of those paths
	forms    map[string][]string      // the captured paths, resources and failures, by their path without a slash
	failedBy map[string]answerer.ID   // the failures whose head names the controller that answered
	held     map[answerer.ID][]string // the resources each controller answers for
	headed   map[answerer.ID]string   // the first JSON resource each controller answers for
}

// New is the tree of the capture s.
func New(s Store) *Tree {
	t := &Tree{store: s, layout: &layout{owners: map[string]answerer.ID{},
		forms: map[string][]string{}, failedBy: map[string]answerer.ID{}, held: map[answerer.ID][]string{},
		headed: map[answerer.ID]string{}}}
	resources := slices.Collect(s.Lent()) // once: a replica's store rewrites every body at each call
	for _, r := range resources {
		c := cmp.Or(r.Controller, answerer.BMC)
		key := strings.TrimSuffix(r.Path, "/")
		if _, ok := t.owners[key]; !ok {
			t.owners[key] = c
		}
		t.depth = max(t.depth, strings.Count(key, "/"))
		t.forms[key] = append(t.forms[key], r.Path)
	}
	for _, f := range s.Failures() {
		key := strings.TrimSuffix(f.Path, "/")
		t.forms[key] = append(t.forms[key], f.Path)
		if f.Controller != answerer.Unknown {
			t.failedBy[f.Path] = f.Controller
		}
	}
	for _, r := range resources {
		c := t.Owner(r.Path)
		t.held[c] = append(t.held[c], r.Path)
		if _, ok := t.headed[c]; !ok && isJSON(r.Headers) {
			t.headed[c] = r.Path
		}
	}
	t.read()
	return t
}

// Under is the tree of view, the capture of t under another identity: the two share what the identity leaves as it was.
func (t *Tree) Under(view Store) *Tree {
	u := &Tree{store: view, layout: t.layout}
	u.read()
	return u
}

// read keeps the heads, and what the tree answers from the probes, asked of the store once: a replica's rewrites every
// answer at each call.
func (t *Tree) read() {
	t.heads = map[answerer.ID][]wire.Header{}
	for c, path := range t.headed {
		r, _ := t.store.Resource(path)
		t.heads[c] = generate.General(generate.Headers(r.Headers))
	}
	for _, p := range t.store.Probes() {
		if p.Answer == nil {
			continue
		}
		t.examples = append(t.examples, *p.Answer)
		if p.ID == capdir.ProbeRootIfNoneMatch && p.Tag != "" {
			t.conditional = append(t.conditional, p)
		}
	}
	t.examples = append(t.examples, t.store.Failures()...)
}

// Store is the capture the tree answers from.
func (t *Tree) Store() Store { return t.store }

// Kept is the path the store keeps path's answer under: its own, the slash form of it the capture also answered,
// or the other slash form where only that one was captured, since a service answers both alike.
func (t *Tree) Kept(path string) string {
	if k, ok := t.store.Alias(path); ok {
		return k
	}
	held := t.forms[strings.TrimSuffix(path, "/")]
	if len(held) == 1 || len(held) > 1 && !slices.Contains(held, path) {
		return held[0]
	}
	return path
}

// Owner is the controller that answers for path: the one whose head a failure there bears, the one that answered
// it, or else the one that answered the nearest path above it. What nothing above answered is the BMC's.
func (t *Tree) Owner(path string) answerer.ID {
	c, _ := t.walk(path)
	return c
}

// walk is owner, and how many paths it looked up: no more than the deepest captured path has segments, plus one,
// however long path is.
func (t *Tree) walk(path string) (answerer.ID, int) {
	k := t.Kept(path)
	if c, ok := t.failedBy[k]; ok {
		return c, 1
	}
	p := strings.TrimSuffix(k, "/")
	for i, seen := 0, 0; i < len(p); i++ {
		if p[i] == '/' {
			if seen++; seen > t.depth+1 {
				p = p[:i]
				break
			}
		}
	}
	steps := 0
	for p != "" {
		steps++
		if c, ok := t.owners[p]; ok {
			return c, steps
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			break
		}
		p = p[:i]
	}
	return answerer.BMC, steps
}

// Held is the paths of the resources the controller c answers for, in the store's order.
func (t *Tree) Held(c answerer.ID) []string { return slices.Clone(t.held[c]) }

// Source is the capture the controller c answers from.
func (t *Tree) Source(c answerer.ID) controller.Recorded {
	return &source{t: t, c: c, head: slices.Clone(t.heads[c])}
}

type source struct {
	t    *Tree
	c    answerer.ID
	head []wire.Header
}

func (s *source) Captured(path string) (controller.Resource, bool) {
	if s.t.Owner(path) != s.c {
		return controller.Resource{}, false
	}
	k := s.t.Kept(path)
	r, ok := s.t.store.Resource(k)
	if !ok {
		r, ok = s.t.store.Failure(k)
	}
	if !ok {
		return controller.Resource{}, false
	}
	return s.resource(r), true
}

func (s *source) Query(path, query string) (controller.Resource, bool) {
	if s.t.Owner(path) != s.c {
		return controller.Resource{}, false
	}
	r, ok := s.t.store.Query(s.t.Kept(path), query)
	if !ok {
		return controller.Resource{}, false
	}
	return s.resource(r), true
}

func (s *source) resource(r importer.Resource) controller.Resource { return s.t.resource(r) }

func (t *Tree) resource(r importer.Resource) controller.Resource {
	return controller.Resource{Status: r.Status, Header: generate.Headers(r.Headers), Body: r.Body, Coding: r.Coding,
		Defect: r.Defect != ""}
}

// Example is the first 404 of form f this controller answered, among the probes and then the failures by path,
// without the headers that describe that one resource. A page that names its own path stands for no other.
func (s *source) Example(f profile.Form) (controller.Resource, bool) {
	for _, r := range s.t.examples {
		if r.Status != 404 || r.Form != generate.FormClass(f) || s.t.Owner(r.Path) != s.c ||
			f == profile.Page && bytes.Contains(r.Body, []byte(r.Path)) {
			continue
		}
		return controller.Resource{Status: r.Status, Header: generate.General(generate.Headers(r.Headers)), Body: r.Body,
			Coding: r.Coding}, true
	}
	return controller.Resource{}, false
}

// Head is the head of the first JSON resource this controller answered, by path, without the headers that describe
// that resource alone.
func (s *source) Head() []wire.Header { return s.head }

func isJSON(hs []importer.Header) bool {
	for _, h := range hs {
		if strings.EqualFold(h.Name, "Content-Type") {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Value)), "application/json")
		}
	}
	return false
}
