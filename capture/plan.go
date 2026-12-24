// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"errors"
	"math"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

// item is one resource the crawl requests: the URL as first written, and the resource whose body
// first linked it.
type item struct {
	url, key, from string
	sent           bool
	silent         bool     // its answer should have given links, and gave none
	seed           bool     // never tainted
	lifted         bool     // a link that lifts an upload URI's hold named it, so no upload URI holds it
	log            *collCap // the log entry collection it is a page of, or the one it is
	coll           *collCap // the other collection it is a page of, or the one it is
	entry          *collCap // the collection it is an entry or a member of
}

// collCap is what the crawl took of one collection, which the caps hold to: of a log entry collection,
// the pages after the first and the entries it queued; of another, the members it queued, at most most,
// and whether one was left. And what it sent, the pages counted for a log alone.
type collCap struct {
	first          *item
	pages, entries int
	most           int
	cut            bool
	sent           capdir.Cap
}

// crawler is the crawl's queue, taint and links. Its outcome for a link is final only when the run
// ends, since a key can be tainted after a link to it was read, and a queued request can go unsent.
type crawler struct {
	collection string // the session collection
	queue      []*item
	next       int
	byKey      map[string]*item
	tainted    map[string]capdir.Rule // key to the rule that keeps it from ever being requested
	held       map[string][]int       // tainted keys an upload URI alone names, each with the links skipped for it since
	freed      []int                  // links skipped for a held key that a link lifted after
	named      map[string]bool        // keys named under a never-fetched rule, sent or not: no probe aims at one
	paged      map[string]bool        // keys a nextLink names, none of them a log's first page
	links      []capdir.Link
	bytes      int64      // of the links' pointers, raw forms and keys
	caps       []*collCap // the collections reached, in that order
	picks      picked
}

// newCrawler starts a crawl at the root, which is sent already, with the seeds queued after it.
func newCrawler(collection string, seeds []string) (*crawler, *item) {
	c := &crawler{collection: collection, byKey: map[string]*item{}, tainted: map[string]capdir.Rule{},
		held: map[string][]int{}, named: map[string]bool{}, paged: map[string]bool{}}
	root := c.add(&item{url: serviceRoot, sent: true})
	for _, seed := range seeds {
		if _, rule := redfish.Skip(redfish.Link{Raw: seed}, collection); capdir.Rule(rule) != capdir.RuleSession {
			c.add(&item{url: seed, seed: true})
		}
	}
	return c, root
}

// pop is the next request the crawl makes: the next queued resource not sent and not tainted, or nil.
func (c *crawler) pop() *item {
	for c.next < len(c.queue) {
		it := c.queue[c.next]
		c.next++
		if !it.sent && c.tainted[it.key] == "" {
			return it
		}
	}
	return nil
}

// errLinks says a link would pass a bound on the links held; the body's links past that one are never kept.
var errLinks = errors.New("capture: the crawl holds more links than the limits allow")

// record keeps the links of doc, the answer to it, and queues those to fetch. It returns errLinks when a link
// would pass a bound on the links held.
func (c *crawler) record(lim Limits, it *item, doc redfish.Doc) error {
	if it.log == nil && logEntries("", doc.Type) {
		c.reach(it)
	}
	if it.log == nil && it.coll == nil && doc.Members > 0 {
		it.coll = &collCap{first: it, most: lim.MaxMembers, sent: capdir.Cap{Collection: it.key}}
		if uncapped(it.key) {
			it.coll.most = math.MaxInt
		}
		c.caps = append(c.caps, it.coll)
	}
	if first := cmp.Or(it.log, it.coll); first != nil && first.first == it && doc.Count != nil && *doc.Count >= 0 {
		first.sent.Count = doc.Count
	}
	for _, l := range doc.Links {
		ref := redfish.ParseRef(l.Raw)
		n := int64(len(l.Pointer) + len(l.Raw) + len(ref.Key))
		if len(c.links) >= lim.MaxLinks || n > lim.MaxLinkBytes-c.bytes {
			return errLinks
		}
		c.bytes += n
		if page(l.Pointer) {
			c.paged[ref.Key] = true
		}
		rec := capdir.Link{From: it.url, Pointer: l.Pointer, Raw: l.Raw, Key: ref.Key}
		rec.Action, rec.Rule = c.outcome(lim, it, doc.EmptyMembers, l, ref)
		c.links = append(c.links, rec)
	}
	return nil
}

// settle gives each link its final action and returns the links with the caps of the collections reached, each
// log's and those of the others whose members were cut: a fetched link whose key was tainted since takes the
// taint's rule, and one whose key was never requested is unfetched.
func (c *crawler) settle() ([]capdir.Link, []capdir.Cap) {
	caps := []capdir.Cap{}
	for _, cp := range c.caps {
		if cp.sent.Pages > 0 || cp.cut {
			caps = append(caps, cp.sent)
		}
	}
	for _, i := range c.freed {
		c.links[i].Action, c.links[i].Rule = c.relink(c.links[i]), ""
	}
	for i, l := range c.links {
		if rule, ok := c.tainted[l.Key]; ok && l.Action == capdir.ActionFetched {
			l.Action, l.Rule = capdir.ActionSkipped, rule
		}
		if it := c.byKey[l.Key]; l.Action == capdir.ActionFetched && (it == nil || !it.sent) {
			l.Action = capdir.ActionUnfetched
		}
		c.links[i] = l
	}
	return c.links, caps
}

// The rules record and settle apply, from the queue's to those of a link's outcome.

// add queues it unless its key is queued, and returns the item that holds the key.
func (c *crawler) add(it *item) *item {
	it.key = redfish.ParseRef(it.url).Key
	if old, ok := c.byKey[it.key]; ok {
		return old
	}
	c.byKey[it.key] = it
	c.queue = append(c.queue, it)
	return it
}

// count records it, sent, under the log entry collection it is a page or an entry of; a first page
// reached by its key starts a collection.
func (c *crawler) count(it *item) {
	if it.entry != nil {
		it.entry.sent.Entries++
	}
	switch {
	case it.log != nil:
		it.log.sent.Pages++
	case logEntries(it.key, ""):
		c.reach(it)
	}
}

// reach lists it as a log entry collection, its first page.
func (c *crawler) reach(it *item) {
	it.log = &collCap{first: it, sent: capdir.Cap{Collection: it.key, Pages: 1}}
	c.caps = append(c.caps, it.log)
}

// outcome decides a link when it is read, in the order the crawl's rules give. A link to a tainted key
// is skipped with the taint's rule, and not queued.
func (c *crawler) outcome(lim Limits, from *item, empty bool, l redfish.Link, ref redfish.Ref) (
	action capdir.Action, rule capdir.Rule) {
	if a, r := redfish.Skip(l, c.collection); a != "" {
		action, rule = capdir.Action(a), capdir.Rule(r)
		// A key longer than any link fetched is no target and is not held, since no link to it is fetched.
		if action == capdir.ActionSkipped && kept(rule) && len(ref.Key) <= redfish.MaxLink {
			c.taint(ref.Key, rule)
		}
		return action, rule
	}
	page := page(l.Pointer)
	counter, limit := c.cap(lim, from, page, l.Pointer)
	old, queued := c.byKey[ref.Key]
	over := !queued && counter != nil && *counter >= limit
	if _, ok := c.held[ref.Key]; ok && unwithholds(l) && !over {
		c.freed = append(c.freed, c.held[ref.Key]...)
		delete(c.held, ref.Key)
		delete(c.tainted, ref.Key)
		if queued && !old.sent {
			c.queue = append(c.queue, old) // the crawl may have passed it while it was held
		}
	}
	if rule, ok := c.tainted[ref.Key]; ok {
		if skipped, ok := c.held[ref.Key]; ok {
			c.held[ref.Key] = append(skipped, len(c.links)) // this link's place, once intake records it
		}
		return capdir.ActionSkipped, rule
	}
	url, _, _ := strings.Cut(l.Raw, "#")
	if page && queued && !old.sent && from.log == nil && old.log == nil && old.coll == nil {
		old.coll = from.coll // a page queued by another link, reached as one before it is sent
	}
	if !queued {
		if page && empty || over {
			if counter != nil && from.log == nil {
				from.coll.cut = true
			}
			return capdir.ActionCapped, ""
		}
		old = c.add(&item{url: url, from: from.url})
		if counter != nil {
			*counter++
		}
		switch {
		case page:
			old.log, old.coll = from.log, from.coll
		case counter != nil:
			old.entry = cmp.Or(from.log, from.coll)
		}
	}
	old.lifted = old.lifted || unwithholds(l)
	switch {
	case ref.Fragment:
		return capdir.ActionFragment, ""
	case queued && old.url != url:
		return capdir.ActionAlias, ""
	}
	return capdir.ActionFetched, ""
}

// taint holds key from ever being requested for rule, unless it was sent already or is a seed, or rule is
// upload and a link lifted it. The first rule that names it is its taint's; settle skips the fetched links
// read before. An upload URI's taint is held until a link lifts it, or another rule names it.
func (c *crawler) taint(key string, rule capdir.Rule) {
	c.named[key] = true
	_, tainted := c.tainted[key]
	old := c.byKey[key]
	switch {
	case tainted && withheld(rule):
		delete(c.held, key)
	case tainted, old != nil && (old.sent || old.seed || old.lifted && rule == capdir.RuleUpload):
	case withheld(rule):
		c.tainted[key] = rule
	default:
		c.tainted[key], c.held[key] = rule, nil
	}
}

// cap is the count that limits a link the body of from holds at pointer, and the most it may reach: in a
// log entry collection's body, its pages, for a page, or its entries; in another collection's, its
// members. It is nil for any other link.
func (c *crawler) cap(lim Limits, from *item, page bool, pointer string) (counter *int, limit int) {
	log := from.log
	switch {
	case log == nil && from.coll != nil && redfish.Member(pointer):
		return &from.coll.entries, from.coll.most
	case log == nil:
		return nil, 0
	case page:
		return &log.pages, lim.LogPages
	case redfish.Member(pointer):
		return &log.entries, lim.LogEntries
	}
	return nil, 0
}

// relink is the action of a link skipped for an upload URI that a later link lifted, as if it had never
// been held: what outcome gives a link to a key already queued.
func (c *crawler) relink(l capdir.Link) capdir.Action {
	url, _, _ := strings.Cut(l.Raw, "#")
	switch it := c.byKey[l.Key]; {
	case redfish.ParseRef(l.Raw).Fragment:
		return capdir.ActionFragment
	case it != nil && it.url != url:
		return capdir.ActionAlias
	}
	return capdir.ActionFetched
}
