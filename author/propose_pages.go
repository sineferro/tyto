// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
)

// pageSize proposes the members a page of the type holds, over the pages of every capture of the family the value stands
// for.
func (p *proposer) pageSize(g Gap) {
	owner, typ := relayOf(g.Pointer), path.Base(g.Pointer)
	f := p.familyAt(g, g.Pointer)
	n, from, notes := pageOf(pagesOf(p.speaking(g.Pointer, f.At), owner, typ))
	if n > 0 {
		f.Value = statedFrom(n, from)
	}
	f.Judgements = slices.Concat(notes, p.unread())
	p.put(f)
}

// The bounds on a page read: the bytes of a link to the next, and the members it steps by.
const (
	maxLink = 1 << 10
	maxPage = 1 << 16
	// maxSteps is the most steps a judgement names.
	maxSteps = 8
)

// What keeps a page from giving a size, as a judgement says it of the pages it counts.
const (
	oddLink = "link to the next by no $skip that is read in their own path"
	oddTop  = "ask by $top for another count than they step by"
	oddStep = "step to the next by no member, or by more than a page is read to hold"
)

// pageShape is a page of a collection a capture shows with a link to the next: the controller and the collection's type,
// its members, and the members its link steps past its own start, or else what is odd in it.
type pageShape struct {
	owner, typ    string
	members, step int
	odd           string
}

// pageShapeOf is the page r answers with, where it is one a next link leads to: an answer to no query, or to $skip alone.
func pageShapeOf(r importer.Resource) (pageShape, bool) {
	start := 0
	if r.Query != "" {
		q, err := redfish.ParseQuery(r.Query)
		if err != nil || q.Skip == nil || strings.Contains(r.Query, "&") {
			return pageShape{}, false
		}
		start = *q.Skip
	}
	typ := pagedType(r)
	if typ == "" {
		return pageShape{}, false
	}
	m, _ := object(r.Body)
	l, _ := memberOf(m, "Members").(List)
	next, _ := memberOf(m, "Members@odata.nextLink").(string)
	own, _ := memberOf(m, "@odata.id").(string)
	x := pageShape{owner: ownerOf(r), typ: typ, members: len(l)}
	x.step, x.odd = skipOf(next, start, r.Path, own)
	return x, true
}

// skipOf is the members the link to the next page steps by from the page that starts at member start of a collection, by
// its path or the one it names itself by; or 0 and what is odd in the link. An absolute link is read by its path, as a
// client follows it to the service that gave it.
func skipOf(link string, start int, paths ...string) (int, string) {
	if len(link) > maxLink {
		return 0, oddLink
	}
	if scheme, rest, ok := strings.Cut(link, "://"); ok && (scheme == "http" || scheme == "https") {
		link = strings.TrimLeftFunc(rest, func(r rune) bool { return r != '/' && r != '?' })
	}
	bare := func(s string) string {
		s, _, _ = strings.Cut(s, "?")
		return strings.TrimSuffix(s, "/")
	}
	_, raw, _ := strings.Cut(link, "?")
	q, err := redfish.ParseQuery(raw)
	if err != nil || q.Skip == nil || q.Unknown ||
		!slices.ContainsFunc(paths, func(p string) bool { return bare(p) == bare(link) }) {
		return 0, oddLink
	}
	switch n := *q.Skip - start; {
	case n <= 0 || n > maxPage:
		return 0, oddStep
	case q.Top != nil && *q.Top != n:
		return 0, oddTop
	default:
		return n, ""
	}
}

// pagesOf are the pages of the collections of the type that the controller owner answered in the captures.
func pagesOf(captures []shapes, owner, typ string) []pageShape {
	var out []pageShape
	for _, s := range captures {
		for _, x := range s.pages {
			if x.owner == owner && x.typ == typ {
				out = append(out, x)
			}
		}
	}
	return out
}

// pageOf is the page size the pages give, 0 for none, and where it is from, with the judgements they leave. It is the
// one step every page's link takes: the captures' where a page shows as many members, as one may be cut short, else a
// reading of the links that is the characteriser's to own.
func pageOf(pages []pageShape) (int, profile.From, []string) {
	steps, odd := map[int]int{}, map[string]int{}
	full, over := 0, 0
	for _, x := range pages {
		switch {
		case x.odd != "":
			odd[x.odd]++
			continue
		case x.members == x.step:
			full++
		case x.members > x.step:
			over++
		}
		steps[x.step]++
	}
	if over > 0 {
		odd["show more members than they step by"] = over
	}
	var notes []string
	for _, why := range slices.Sorted(maps.Keys(odd)) {
		notes = append(notes, fmt.Sprintf("%d of %d pages %s: say how many a page holds", odd[why], len(pages), why))
	}
	switch {
	case len(pages) == 0:
		return 0, "", []string{"no page of the type is read: say how many a page holds"}
	case len(steps) > 1:
		var by []string
		for _, n := range slices.Sorted(maps.Keys(steps)) {
			by = append(by, fmt.Sprintf("%d in %d", n, steps[n]))
		}
		more := ""
		if len(by) > maxSteps {
			by, more = by[:maxSteps], ", and others"
		}
		notes = append(notes, "the pages step to the next by "+strings.Join(by, ", ")+more+": say how many a page holds")
	}
	if len(notes) > 0 {
		return 0, "", notes
	}
	step := pages[0].step
	switch {
	case full == 0:
		return step, profile.Manual, []string{"read off the step of the links to the next page: no page is seen full, so " +
			"the size is yours to own"}
	case full < len(pages):
		notes = []string{fmt.Sprintf("%d of %d pages show fewer members than they step by", len(pages)-full, len(pages))}
	}
	return step, profile.Capture, notes
}
