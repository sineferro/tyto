// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// Tree is how BuildTree builds a machine's tree.
type Tree struct {
	Seed   uint64
	Now    time.Time // the crawl's start; required, since every Date and timing is counted from it
	Plant  *Plant    // nil for none
	Family string    // the family the capture directory records; none when empty
}

// BuildTree writes a capture of a machine's tree to out, which must not exist yet: as the capture directory of its
// crawl alone, or as one made as Build makes one, marker included. Its BMC answers as the machine says.
func BuildTree(out string, form Form, t *build.Tree, opts Tree) (Manifest, error) {
	if !slices.Contains([]Form{CrawlDir, CaptureDir, CaptureDirPasses}, form) {
		return nil, fmt.Errorf("fixtures: a machine's tree has no form %d", form)
	}
	b, pl, err := treeBuilder(t, opts)
	if err != nil {
		return nil, err
	}
	return b.emit(pl, out, form, t.PlatformID())
}

// TreeRecords is what the capture tool's crawl of a machine's tree fetches, as Records is for a mockup.
func TreeRecords(t *build.Tree, opts Tree) ([]answerer.Record, Manifest, error) {
	b, pl, err := treeBuilder(t, opts)
	if err != nil {
		return nil, nil, err
	}
	recs := b.crawlRecords()
	m, err := pl.manifest(recordStrings(recs), false)
	return recs, m, err
}

// treeBuilder is the builder of a machine's tree answering as its BMC does, with the plant applied.
func treeBuilder(t *build.Tree, opts Tree) (*builder, *plan, error) {
	if opts.Now.IsZero() {
		return nil, nil, errors.New("fixtures: a machine's tree needs the crawl's start")
	}
	plant := cmp.Or(opts.Plant, &Plant{})
	pl, err := newPlan(plant)
	if err != nil {
		return nil, nil, err
	}
	b := &builder{
		seed: opts.Seed, now: opts.Now.UTC().Truncate(time.Second), files: maps.Clone(t.Files), tree: t,
		capture:      newCapture(),
		pass2Changes: cmp.Or(max(plant.Pass2Changes, 0), capture.DefaultPass2Changes),
	}
	b.capture.Family = opts.Family
	if err := pl.apply(b); err != nil {
		return nil, nil, err
	}
	b.answerTree()
	if err := pl.checkUnheld(b.own, "the builder's own text"); err != nil {
		return nil, nil, err
	}
	return b, pl, nil
}

// draws are a builder's seeded values, as a tree's answers draw them.
type draws struct{ b *builder }

func (d draws) Draw(p, field string) int               { return d.b.draw(p, field) }
func (d draws) Hex(p, field string, digits int) string { return d.b.hex(p, field, digits) }

// answerTree fills in the tree's records, each dated as the crawl reaches it: the root, the other resources by path,
// then the failures.
func (b *builder) answerTree() {
	order := slices.DeleteFunc(slices.Sorted(maps.Keys(b.files)), func(p string) bool { return p == serviceRoot })
	order = append([]string{serviceRoot}, order...)
	for _, f := range b.tree.Failing {
		order = append(order, f.Path)
	}
	at := map[string]time.Time{}
	elapsed := time.Duration(0)
	for i, p := range order {
		if i > 0 {
			elapsed += gap
		}
		elapsed += time.Duration(b.timing(p, i == 0).Total) * time.Millisecond
		at[p] = b.now.Add(elapsed)
	}
	for _, p := range slices.Sorted(maps.Keys(b.files)) {
		body := b.files[p]
		r := record{path: p, status: http.StatusOK, body: body, headers: b.tree.Head(p, body, at[p], draws{b})}
		if doc, err := redfish.Parse(body, math.MaxInt, math.MaxInt64); err == nil {
			r.links, r.empty, r.kind, r.count = doc.Links, doc.EmptyMembers, doc.Type, doc.Count
		}
		b.ownHeaders(r.headers)
		for _, h := range b.headers {
			if h.Path == p {
				r.headers = givenHeaders(r.headers, h)
			}
		}
		b.resources = append(b.resources, r)
	}
	for _, f := range b.tree.Failing {
		r := recordOf(f.Path, b.tree.Error(f.Kind, f.Status, f.Body, at[f.Path]))
		b.own = append(b.own, r.path, string(r.body))
		b.ownHeaders(r.headers)
		b.failures = append(b.failures, r)
	}
}

func recordOf(path string, r build.Response) record {
	return record{path: path, status: r.Status, headers: r.Headers, body: r.Body}
}

// treeReply is the tree's reply to a query it answers itself, or false when the resource as it stands is the answer.
func (b *builder) treeReply(e stubbmc.Entry, query string, crawled record, now time.Time) (record, bool) {
	match, sent := headerOf(e.Headers, "If-None-Match")
	q := build.Request{Target: crawled.path, Query: query, IfNoneMatch: match, Conditional: sent}
	r, ok, err := b.tree.Reply(q, b.files, build.Response{Status: crawled.status, Headers: crawled.headers,
		Body: crawled.body}, now, draws{b})
	if err != nil {
		return b.failing(crawled.path, http.StatusInternalServerError, "", nil), true
	}
	if !ok {
		return record{}, false
	}
	out := recordOf(crawled.path, r)
	out.links, out.empty, out.kind, out.count = crawled.links, crawled.empty, crawled.kind, crawled.count
	return out, true
}

// treeRefused is the tree's answer to a request with no good credentials, or false when the machine gives none.
func (b *builder) treeRefused(path string, now time.Time) (record, bool) {
	r, ok, err := b.tree.Refused(path, now)
	if err != nil {
		return b.failing(path, http.StatusInternalServerError, "", nil), true
	}
	return recordOf(path, r), ok
}
