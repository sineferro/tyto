// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"maps"
	"slices"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// collect reads the input in the order the draws follow. Truncation drops each log entry and empties each log
// entry collection, which are found by their bodies' types.
func (c *collector) collect(d *capdir.Dir, read func(capdir.Request) ([]byte, error), dropLogs bool) error {
	cp := d.Capture
	for _, f := range []func() error{
		func() error { return c.host(cp.Target) },
		func() error { return c.dn(cp.TLS.Subject) },
		func() error { return c.dn(cp.TLS.Issuer) },
	} {
		if err := f(); err != nil {
			return err
		}
	}
	fields := []string{cp.Note, cp.PlatformID, cp.Role, cp.Family}
	for _, m := range []map[string]string{cp.HostState.Start, cp.HostState.End} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			fields = append(fields, k, m[k])
		}
	}
	for _, s := range fields {
		if err := c.shapes(s, false, false); err != nil {
			return err
		}
	}
	members, err := c.first(d, read, dropLogs)
	if err != nil {
		return err
	}
	for i, r := range d.Requests {
		var body []byte
		json, opaque := false, false
		if r.Body != nil {
			data, err := read(r)
			if err != nil {
				return err
			}
			step("read", "")
			o := c.budget.open(i, r.RespHeaders, data)
			body, opaque = o.plain, o.opaque
			json = !opaque && validJSON(body)
			if err := liveShapes(c.live, r.URL, body, json); err != nil {
				return err
			}
		}
		if json && dropLogs {
			switch t, _ := rules.TypeOf(body); {
			case t == typeEntry, t == "" && members[resource(r.URL)]:
				c.dropped[i] = true
				continue
			case t == typeEntries:
				c.cleared[i] = true
				body = emptyMembers(body)
			}
		}
		if err := c.protectPath(r.URL); err != nil {
			return err
		}
		for _, s := range []string{r.URL, r.From} {
			if err := c.field(s); err != nil {
				return err
			}
		}
		for _, hs := range [][][2]string{r.ReqHeaders, r.RespHeaders} {
			for _, h := range hs {
				if err := c.header(h[0], h[1]); err != nil {
					return err
				}
				if err := c.credential(h[0], h[1]); err != nil {
					return err
				}
			}
		}
		switch {
		case r.Body == nil || opaque:
		case json && verbatimBody(r.URL, body):
			c.verbatim[i] = true
			c.types[i], _ = rules.TypeOf(body)
			if err := c.memberNames(body); err != nil {
				return err
			}
		case !json && verbatimURL(r.URL):
			c.verbatim[i] = true
		case json:
			if err := c.body(i, body, c.set.For(r.URL, c.oem)); err != nil {
				return err
			}
		default:
			if err := c.field(string(body)); err != nil {
				return err
			}
		}
	}
	err = d.EachLink(func(l capdir.Link) error {
		if err := c.sessions(l.Pointer); err != nil {
			return err
		}
		for _, s := range []string{l.From, l.Raw, l.Key} {
			if err := c.field(s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range d.Probes {
		if err := c.field(p.Target); err != nil {
			return err
		}
	}
	if err := liveFields(c.live, d); err != nil {
		return err
	}
	for _, r := range d.Volatile.Resources {
		if err := c.field(r.URL); err != nil {
			return err
		}
		for _, ch := range r.Changes {
			if err := c.sessions(ch.Pointer); err != nil {
				return err
			}
		}
	}
	return c.addSecrets()
}

// liveSet is what sanitize's prose guard reads: the input's shapes outside its registries and schemas, and those
// of every notation of each original collected.
func (c *collector) liveSet() map[string]bool {
	for _, o := range c.list {
		forms, err := identity.Notations(o.Class, o.Value)
		if err != nil {
			forms = []string{o.Value}
		}
		for _, f := range forms {
			noteLive(c.live, f, false)
		}
	}
	return c.live
}

// first is the first pass over the bodies, in reading order: it settles which coded bodies are decoded, and finds
// the guards, the attributes a registry types Password and the resources the log entry collections name as members. The
// guards are what the output keeps, so a log entry that truncation drops gives none, nor do the members it clears; a
// body with no type is a dropped entry only once every collection is read, so its guards wait until then.
func (c *collector) first(d *capdir.Dir, read func(capdir.Request) ([]byte, error), dropLogs bool) (map[string]bool, error) {
	members := map[string]bool{}
	type untyped struct {
		url string
		g   *guards
	}
	var waiting []untyped
	for i, r := range d.Requests {
		if r.Body == nil {
			continue
		}
		data, err := read(r)
		if err != nil {
			return nil, err
		}
		o := c.budget.first(i, r.RespHeaders, data)
		body := o.plain
		if o.opaque {
			continue
		}
		t, _ := rules.TypeOf(body)
		if err := c.learn(t, r.Body.File, r.URL, body); err != nil {
			return nil, err
		}
		if !validJSON(body) {
			continue
		}
		oem := oemLeaf(c.oem, body)
		switch {
		case dropLogs && t == typeEntry:
			_ = eachJSONString(body, oem)
		case dropLogs && t == typeEntries:
			_ = eachJSONString(body, oem, entryLeaf(members, body))
			c.guards.body(emptyMembers(body))
		case dropLogs && t == "":
			g := newGuards()
			_ = eachJSONString(body, oem, g.leaf(t, body))
			waiting = append(waiting, untyped{r.URL, g})
		default:
			_ = eachJSONString(body, oem, c.guards.leaf(t, body))
		}
	}
	c.budget.settled()
	for _, w := range waiting {
		if !members[resource(w.url)] {
			c.guards.merge(w.g)
		}
	}
	return members, nil
}

// entryLeaf adds to members the resources a log entry collection names as its members.
func entryLeaf(members map[string]bool, body []byte) func(rules.Leaf) error {
	return func(s rules.Leaf) error {
		if !s.Name && !s.Number && len(s.Names) == 3 && s.Names[0] == "Members" && s.Names[2] == "@odata.id" {
			members[resource(rules.Unquote(body[s.Start:s.End]))] = true
		}
		return nil
	}
}
