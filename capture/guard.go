// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/wire"
)

// guard is the method allowlist. Its zero value allows GET alone.
type guard struct {
	collection      string
	token           string
	named           bool // a token has been named
	created         map[string]bool
	sessions, posts int
}

// plainPath reports whether path is plain under /redfish/v1/: segments of visible ASCII without ?,
// #, % or a backslash, none empty, . or .., and none an Actions element; a trailing slash is allowed.
func plainPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/redfish/v1/")
	return ok && !slices.ContainsFunc(strings.Split(strings.TrimSuffix(rest, "/"), "/"), notPlain)
}

// SetCollection names the session collection the service root gives; one POST to it is allowed
// for each session the run goes on to create. It refuses a second name, and a path that is not
// plain.
func (g *guard) SetCollection(path string) error {
	switch {
	case g.collection != "":
		return errors.New("transport: the session collection is already named")
	case !plainPath(path):
		return errors.New("transport: the session collection is not a plain path under /redfish/v1/")
	}
	g.collection = path
	return nil
}

// Created records a session this run created, by its path, so a DELETE of it is allowed. It
// refuses a path that is not a plain direct child of the collection.
func (g *guard) Created(path string) error {
	if err := g.Stale(path); err != nil {
		return err
	}
	g.sessions++
	return nil
}

// Stale records a session an earlier run of the same capture created and did not delete, by its path,
// so a DELETE of it is allowed; it allows no POST. It refuses a path that is not a plain direct child
// of the collection.
func (g *guard) Stale(path string) error {
	name, ok := strings.CutPrefix(path, strings.TrimSuffix(g.collection, "/")+"/")
	if g.collection == "" || !ok || strings.Contains(name, "/") || notPlain(name) {
		return errors.New("transport: the session is not a direct child of the session collection")
	}
	if g.created == nil {
		g.created = map[string]bool{}
	}
	g.created[path] = true
	return nil
}

func notPlain(segment string) bool {
	return segment == "" || segment == "." || segment == ".." || segment == "Actions" ||
		strings.ContainsFunc(segment, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune(`?#%\`, r) })
}

// Check refuses, with exit.Policy, any request the allowlist does not hold.
func (g *guard) Check(method, target string) error {
	switch {
	case method == "GET":
		return nil
	case method == "DELETE" && g.created[target]:
		return nil
	case method == "POST" && g.collection != "" && target == g.collection && g.posts <= g.sessions:
		g.posts++
		return nil
	}
	return refusal(method, target)
}

// SetToken names the session token the run's requests carry, replacing any named before. Do refuses an
// X-Auth-Token other than the one named, and any If-None-Match.
func (g *guard) SetToken(token string) { g.token, g.named = token, true }

// checkHeaders refuses, with exit.Policy, an If-None-Match, an X-Auth-Token that is not the named one,
// and a header given only as a raw line, whose name and value cannot be checked.
func (g *guard) checkHeaders(method, target string, headers []wire.Header) error {
	for _, h := range headers {
		if h.Raw != "" || strings.EqualFold(h.Name, "If-None-Match") ||
			strings.EqualFold(h.Name, "X-Auth-Token") && (!g.named || h.Value != g.token) {
			return refusal(method, target)
		}
	}
	return nil
}

func refusal(method, target string) error {
	return &exit.Error{Kind: exit.Policy,
		Err: fmt.Errorf("%s %s is not allowed", method, target)}
}

// guardedClient sends through Wire only what Guard allows; a refused request sends nothing.
type guardedClient struct {
	Wire  *wire.Client
	Guard *guard
}

// Do checks r against the guard, then sends it as wire.Client.Do does.
func (c *guardedClient) Do(ctx context.Context, r *wire.Request, sink func(*wire.Response, io.Reader) error) (
	*wire.Response, wire.Exchange, error) {
	if err := c.Guard.checkHeaders(r.Method, r.Target, r.Headers); err != nil {
		return nil, wire.Exchange{}, err
	}
	if err := c.Guard.Check(r.Method, r.Target); err != nil {
		return nil, wire.Exchange{}, err
	}
	return c.Wire.Do(ctx, r, sink)
}

// Probe sends r at most once, as Do does but for its headers: a GET alone, with If-None-Match and one
// X-Auth-Token of any value allowed.
func (c *guardedClient) Probe(ctx context.Context, r *wire.Request, sink func(*wire.Response, io.Reader) error) (
	*wire.Response, wire.Exchange, error) {
	raw := slices.ContainsFunc(r.Headers, func(h wire.Header) bool { return h.Raw != "" })
	if r.Method != "GET" || len(wire.Values(r.Headers, "X-Auth-Token")) > 1 || raw {
		return nil, wire.Exchange{}, refusal(r.Method, r.Target)
	}
	once := *r
	once.Once = true
	return c.Wire.Do(ctx, &once, sink)
}

// recordHeaders returns headers as the [name, value] pairs written to disk, in order, each secret value
// replaced by <redacted:N>, N its length in bytes.
func recordHeaders(headers []wire.Header) [][2]string {
	out := make([][2]string, len(headers))
	for i, h := range headers {
		out[i] = [2]string{h.Name, h.Value}
		switch {
		case credential.Header(h.Name, nil):
			out[i][1] = credential.Redaction(len(h.Value))
		case credential.Challenge(h.Name):
			out[i][1], _, _ = credential.RedactChallengeOf(h.Name, h.Value)
		}
	}
	return out
}
