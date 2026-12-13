// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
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
	if body, ok := linkBody(root); ok {
		return limitStop(c.intake(s.r.Limits, rootItem, body))
	}
	return nil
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
	}
	return nil
}

// replay takes the crawl lines of the runs before this one as drain took their answers, so the queue,
// the taint, the caps and the picks stand as they did, and returns the stop the crawl met. A failed line
// is kept, not sent again. Lines the crawl would not have sent, or that cannot be read back, are an error.
func (s *state) replay(lines []capdir.Request) (*stop, error) {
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

// linkBody is the body of a reply that gives links: a 2xx JSON answer read whole.
func linkBody(rep reply) ([]byte, bool) {
	if rep.err != nil || rep.resp == nil || !gives(rep.resp) {
		return nil, false
	}
	return rep.resp.Body, true
}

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
		return nil
	}
	if c.eligible(it.url) {
		c.picks.consider(it.url, doc, body)
	}
	return c.record(lim, it, doc)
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
