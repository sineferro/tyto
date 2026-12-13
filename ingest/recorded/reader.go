// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
)

// messageID is the MessageId of the first extended-info entry of a Redfish error body, or empty where it has none.
func messageID(body []byte) string {
	var e struct {
		Error struct {
			Info []struct {
				MessageID string `json:"MessageId"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Error.Info) == 0 {
		return ""
	}
	return e.Error.Info[0].MessageID
}

// canonical is raw, a query string, as its parameters each decoded once and ordered, so that two spellings of one
// set of parameters are one. It reports false for a query with an escape that cannot be read, or that decodes to a
// control byte, which could pass for the separators of the form.
func canonical(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	parts := strings.Split(raw, "&")
	for i, p := range parts {
		name, value, has := strings.Cut(p, "=")
		name, nameErr := url.PathUnescape(name)
		value, valueErr := url.PathUnescape(value)
		if nameErr != nil || valueErr != nil || strings.ContainsFunc(name+value, func(c rune) bool { return c < ' ' }) {
			return "", false
		}
		parts[i] = name + "\x00" + value
		if has {
			parts[i] += "\x00="
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "\x01"), true
}

// asked is one captured answer to a path with a query.
type asked struct {
	path   string
	answer importer.Resource
}

// queries are the capture's answers to paths with a query, by their query as a set of parameters.
type queries struct {
	once sync.Once
	by   map[string][]asked
}

func (t *Tree) askedBy() map[string][]asked {
	t.queried.once.Do(func() {
		t.queried.by = map[string][]asked{}
		for _, q := range t.store.Queries() {
			if key, ok := canonical(q.Query); ok {
				t.queried.by[key] = append(t.queried.by[key], asked{q.Path, q})
			}
		}
	})
	return t.queried.by
}

// reader is what controller c reads of the capture beyond its own resources. The BMC's reads every relayed
// controller's answers too, which a composite expand inlines and a level that reads no query answers.
type reader struct {
	t     *Tree
	c     answerer.ID
	forms map[answerer.ID]NotReady
}

// NotReady is one relay's not-ready answer: the family's body for it, which a captured not-ready error equals, and
// how a captured answer is told to be it.
type NotReady struct {
	Body  []byte
	Match profile.Match
}

// Reader is what controller c reads of the capture beyond its own resources; forms are the relays' not-ready answers.
func (t *Tree) Reader(c answerer.ID, forms map[answerer.ID]NotReady) controller.Reader {
	return reader{t, c, forms}
}

func (r reader) reads(path string) bool { return r.c == answerer.BMC || r.t.Owner(path) == r.c }

func (r reader) Resource(path string) (controller.Resource, bool) {
	if !r.reads(path) {
		return controller.Resource{}, false
	}
	res, ok := r.t.store.Resource(r.t.Kept(path))
	if !ok {
		return controller.Resource{}, false
	}
	return r.t.resource(res), true
}

// marks says whether body is the not-ready error of a relay told by its MessageId: it names the one the relay's body
// names. A body with no MessageId marks nothing.
func (f NotReady) marks(body []byte) bool {
	id := messageID(f.Body)
	return f.Match == profile.ByMessageID && id != "" && messageID(body) == id
}

// NotReady is the body of a relay's not-ready answer: a 503 Redfish error bearing the MessageId of the not-ready body
// of any relay told by it, or under the tree of a relay told by status, a 503 with no body, answered as that relay's
// body. A family with neither has no such answer. A relay is not told by the controller that owns the path: a failure
// is attributed by its head, and a shut answer bears the BMC's.
func (r reader) NotReady(path string) ([]byte, bool) {
	f, ok := r.t.store.Failure(r.t.Kept(path))
	if !ok || !r.reads(path) || f.Status != 503 {
		return nil, false
	}
	if form, ok := r.forms[r.t.Owner(path)]; ok && form.Match == profile.ByStatus && len(f.Body) == 0 && len(form.Body) > 0 {
		return form.Body, true
	}
	if f.Form != importer.FormRedfish {
		return nil, false
	}
	for _, form := range r.forms {
		if form.marks(f.Body) {
			return f.Body, true
		}
	}
	return nil, false
}

// Expands are this controller's captured answers to an $expand alone, in path order.
func (r reader) Expands() []controller.Queried {
	var out []controller.Queried
	for _, a := range r.t.store.Queries() {
		q, err := redfish.ParseQuery(a.Query)
		if err != nil || q.Expand == nil || strings.Contains(a.Query, "&") || r.t.Owner(a.Path) != r.c {
			continue
		}
		out = append(out, controller.Queried{Path: a.Path, Query: a.Query, Answer: r.t.resource(a)})
	}
	return out
}

func (r reader) Asked(path, raw string) (controller.Resource, bool) {
	key, ok := canonical(raw)
	if !ok || !r.reads(path) {
		return controller.Resource{}, false
	}
	want := strings.TrimSuffix(r.t.Kept(path), "/")
	for _, a := range r.t.askedBy()[key] {
		if strings.TrimSuffix(a.path, "/") == want {
			return r.t.resource(a.answer), true
		}
	}
	return controller.Resource{}, false
}

// Conditional is the answer of the capture's conditional probe, for the resource it read with the tag it sent.
func (r reader) Conditional(path, tag string) (controller.Resource, bool) {
	want := strings.TrimSuffix(r.t.Kept(path), "/")
	for _, p := range r.t.store.Probes() {
		if p.ID == capdir.ProbeRootIfNoneMatch && p.Answer != nil && p.Tag != "" && p.Tag == tag && r.t.Owner(p.Target) == r.c &&
			strings.TrimSuffix(r.t.Kept(p.Target), "/") == want {
			return r.t.resource(*p.Answer), true
		}
	}
	return controller.Resource{}, false
}
