// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bytes"
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/transport"
	"github.com/sineferro/tyto/internal/wire"
)

// begin starts the crawl at the root, which step 1 sent: the seeds after it, then what the root links.
func (s *state) begin(root reply) *stop {
	root = s.planRoot(root)
	c, rootItem := newCrawler(s.collection, slices.Concat(redfish.Seeds, s.r.Family))
	s.cr, s.root = c, rootItem
	s.keep(rootItem, root)
	var err error
	if body, ok := linkBody(root); ok {
		err = c.intake(s.r.Limits, rootItem, body)
	}
	if s.prior == nil || s.prior.root == nil {
		s.tellSilent(rootItem, root)
	}
	return limitStop(err)
}

// limitStop is the stop a crawl that met a bound on its links ends with.
func limitStop(err error) *stop {
	if err == nil {
		return nil
	}
	return stopped(capdir.StopMaxLinks)
}

// fetchable says whether path may be a probe's target: a plain path, so with no query, outside the
// session collection, that no skip rule names, of a key no tainting rule names, before its own request
// or after.
func (c *crawler) fetchable(path string) bool {
	if !c.eligible(path) {
		return false
	}
	if action, _ := redfish.Skip(redfish.Link{Raw: path}, c.collection); action != "" {
		return false
	}
	return !c.named[redfish.ParseRef(path).Key]
}

// eligible says whether path may be picked as a probe's target: a plain path under /redfish/v1/ that is
// neither the session collection nor under it, segments compared without case. A plain path holds no
// percent-encoding to undo.
func (c *crawler) eligible(path string) bool {
	if !transport.PlainPath(path) {
		return false
	}
	segments := strings.Split(path, "/")
	sessions := strings.Split(strings.TrimRight(c.collection, "/"), "/")
	return len(segments) < len(sessions) || !slices.EqualFunc(segments[:len(sessions)], sessions, strings.EqualFold)
}

// drain requests what is queued, one at a time, in order, reading each body for the links in it.
func (s *state) drain(ctx context.Context) *stop {
	c := s.cr
	for it := c.pop(); it != nil; it = c.pop() {
		if s.redacted(it.url) {
			c.tainted[it.key] = capdir.RuleRedacted
			continue
		}
		before := s.seq
		rep, st := s.get(ctx, call{phase: capdir.PhaseCrawl, target: it.url, from: it.from, links: true})
		if it.sent = s.seq > before; it.sent {
			c.count(it)
			s.keep(it, rep)
		}
		if st != nil {
			return st
		}
		if body, ok := linkBody(rep); ok {
			if err := c.intake(s.r.Limits, it, body); err != nil {
				return limitStop(err)
			}
		}
		s.tellSilent(it, rep)
	}
	return nil
}

// tellSilent logs a 2xx answer to it that should have given links and gave none, since what it links is then missing
// from a capture that ends complete: a root or a collection that names nothing and does not say it is empty, a body that
// does not parse or was not read whole, and a resource right under the root that is no JSON.
func (s *state) tellSilent(it *item, rep reply) {
	if s.r.Log == nil || rep.resp == nil || rep.resp.Status/100 != 2 {
		return
	}
	silent := it.silent
	if _, ok := linkBody(rep); !ok {
		top, under := strings.CutPrefix(it.key, serviceRoot)
		silent = rep.err != nil && mayLink(rep.resp) || it == s.root || under && !strings.ContainsAny(top, "/$")
	}
	if silent {
		s.r.Log.Warn("an answer gave no links: what it should link is not captured", "url", s.scrub.String(it.url),
			"seq", rep.seq)
	}
}

// replay takes the crawl lines of the runs before this one as drain took their answers, so the queue,
// the taint, the caps and the picks stand as they did, and returns the stop the crawl met. A failed line
// is kept, not sent again, but for the last when its run was stopped before it had its answer, which drain sends next.
// Lines the crawl would not have sent, or that cannot be read back, are an error.
func (s *state) replay(lines []capdir.Request, unanswered map[int]bool) (*stop, error) {
	c := s.cr
	for i := 0; i < len(lines); {
		for c.next < len(c.queue) && (c.queue[c.next].sent || c.tainted[c.queue[c.next].key] != "") {
			c.next++
		}
		if c.next >= len(c.queue) || c.queue[c.next].url != lines[i].URL {
			return nil, errors.New("capture: a crawl line the crawl would not have sent")
		}
		it := c.queue[c.next]
		c.next++
		j := i + 1
		for j < len(lines) && lines[j].URL == it.url {
			j++
		}
		if j == len(lines) && unanswered[lines[j-1].Seq] {
			c.next--
			return nil, nil
		}
		it.sent = true
		c.count(it)
		rep, err := s.replyOf(&lines[j-1])
		if err != nil {
			return nil, err
		}
		s.keep(it, rep)
		if body, ok := linkBody(rep); ok {
			if err := c.intake(s.r.Limits, it, body); err != nil {
				return limitStop(err), nil
			}
		}
		i = j
	}
	return nil, nil
}

// linkBody is the body of a reply that gives links: a 2xx JSON answer read whole. One sent as plain text or as no type
// is JSON when it begins as an object does.
func linkBody(rep reply) ([]byte, bool) {
	if rep.err != nil || rep.resp == nil || !mayLink(rep.resp) ||
		!gives(rep.resp) && !bytes.HasPrefix(bytes.TrimLeft(rep.resp.Body, " \t\r\n"), []byte("{")) {
		return nil, false
	}
	return rep.resp.Body, true
}

// mayLink says whether the crawl reads resp's body to see if it gives links.
func mayLink(resp *wire.Response) bool {
	media := mediaType(resp)
	return gives(resp) || resp.Status/100 == 2 && (media == "" || media == "text/plain")
}

// withoutBOM is body without a leading UTF-8 byte order mark, as the run reads it; its file keeps the mark.
func withoutBOM(body []byte) []byte { return bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")) }

func gives(resp *wire.Response) bool {
	media := mediaType(resp)
	return resp.Status >= 200 && resp.Status <= 299 && (media == "application/json" || strings.HasSuffix(media, "+json"))
}

// mediaType is the media type of resp's first Content-Type, in lower case, without parameters.
func mediaType(resp *wire.Response) string {
	v, _ := wire.Get(resp.Headers, "Content-Type")
	media, _, _ := strings.Cut(v, ";")
	return strings.ToLower(strings.TrimSpace(media))
}

// intake records the links of the body read for it, and the pick it may be for a probe. It returns errLinks when a
// bound on the links is met.
func (c *crawler) intake(lim Limits, it *item, body []byte) error {
	doc, err := redfish.Parse(body, min(lim.MaxLinks-len(c.links), math.MaxInt-1)+1, lim.MaxLinkBytes-c.bytes)
	if err != nil {
		it.silent = true
		return nil
	}
	it.silent = (it.url == serviceRoot || collects(doc) && !c.paged[it.key]) && !names(doc)
	if c.eligible(it.url) {
		c.picks.consider(it.url, doc, body)
	}
	return c.record(lim, it, doc)
}

// collects says whether doc is a collection, and does not say it is empty.
func collects(doc redfish.Doc) bool {
	if doc.Count != nil {
		return *doc.Count != 0 || doc.Members > 0
	}
	return !doc.EmptyMembers && (doc.Members > 0 || strings.Contains(doc.Type, "Collection."))
}

// names says whether doc links anything but itself.
func names(doc redfish.Doc) bool {
	return slices.ContainsFunc(doc.Links, func(l redfish.Link) bool { return l.Pointer != "/@odata.id" })
}

// finish writes what the crawl found: its links and the caps of the collections it reached as settle gives
// them, then the probes, and then volatile.json.
func (s *state) finish() {
	c := s.cr
	if c == nil {
		return
	}
	if s.r.resume != nil && s.w.Rewrite() != nil {
		if s.writeErr == nil {
			s.writeFailed()
		}
		return
	}
	links, caps := c.settle()
	s.c.Caps = append(s.c.Caps, caps...)
	for _, l := range links {
		err := linkHook(l)
		if err == nil {
			sc := s.scrub.String
			err = s.w.AddLink(capdir.Link{From: sc(l.From), Pointer: sc(l.Pointer), Raw: sc(l.Raw), Key: sc(l.Key),
				Action: l.Action, Rule: l.Rule})
		}
		if err != nil {
			if s.writeErr == nil {
				s.writeFailed()
			}
			return
		}
	}
	for _, p := range s.probes {
		p.Target = s.scrub.String(p.Target)
		if err := s.w.AddProbe(p); err != nil {
			if s.writeErr == nil {
				s.writeFailed()
			}
			return
		}
	}
	if s.vol == nil {
		return
	}
	err := volatileHook(*s.vol)
	if err == nil {
		err = s.w.Volatile(s.scrubbedVolatile(*s.vol))
	}
	if err != nil && s.writeErr == nil {
		s.writeFailed()
	}
}

// scrubbedVolatile is v with the run's secrets scrubbed from the paths and pointers it names.
func (s *state) scrubbedVolatile(v capdir.Volatile) capdir.Volatile {
	v.Resources = slices.Clone(v.Resources)
	for i, r := range v.Resources {
		r.URL, r.Changes = s.scrub.String(r.URL), slices.Clone(r.Changes)
		for j := range r.Changes {
			r.Changes[j].Pointer = s.scrub.String(r.Changes[j].Pointer)
		}
		v.Resources[i] = r
	}
	return v
}
