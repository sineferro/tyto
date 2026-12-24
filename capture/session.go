// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/transport"
	"github.com/sineferro/tyto/internal/wire"
)

// errRoot is a service root that a tolerant reader takes for JSON and the strict one refuses: a name given twice
// anywhere in it, or a byte that is not UTF-8. It may name another session collection to the BMC than to the run,
// so the run ends rather than take the standard one.
var errRoot = errors.New("the service root is not strictly JSON")

// rootLinks are the session collection and the Systems collection the service root names, each the standard
// one when it names none, or when root is no JSON at all, which names nothing. A Systems link the run would not
// read counts as none. A root that is JSON only to a tolerant reader is errRoot.
func rootLinks(root []byte) (collection, systems string, err error) {
	if redfish.Refused(root) {
		return "", "", errRoot
	}
	doc := readStrict[struct {
		Systems struct {
			ID string `json:"@odata.id"`
		}
		Links struct {
			Sessions struct {
				ID string `json:"@odata.id"`
			}
		}
	}](root)
	collection, systems = defaultCollection, defaultSystems
	if id := doc.Links.Sessions.ID; id != "" {
		collection = id
	}
	if id := doc.Systems.ID; readable(id) {
		systems = id
	}
	return collection, systems, nil
}

// readStrict is body read as redfish.Strict reads it into a T, which is empty when the body is refused, whole.
func readStrict[T any](body []byte) T {
	var v T
	if redfish.Strict(body, len(body), &v) != nil {
		var none T
		return none
	}
	return v
}

// nameOf is the top-level Name of body, matched with case; none when the body names it twice or not as text.
func nameOf(body []byte) string {
	return readStrict[struct{ Name string }](body).Name
}

// readable is a Systems link the run reads: a path under /redfish/ without a fragment.
func readable(id string) bool {
	return strings.HasPrefix(id, "/redfish/") && !strings.Contains(id, "#")
}

// login creates the session and makes it the run's. A login that never went out ends the run as
// whatever kept it, and one with no answer leaves the target unreachable. A session the head names,
// whole or cut short, is taken whatever ended the exchange, so the logout deletes it; a 2xx answer
// with none the run can take, one that cannot be read, none before a signal, or none at all to a
// login written whole, may have left one, which is reported.
func (s *state) login(ctx context.Context) *stop {
	// Before there is a session: without the key no resume could know its token
	s.key.Make()
	body, _ := json.Marshal(map[string]string{"UserName": s.r.Auth.User, "Password": s.r.Auth.Password}) // strings always encode
	rep, st := s.do(ctx, call{phase: capdir.PhaseSession, method: "POST", target: s.collection, body: body,
		once: true})
	refused := stopped(capdir.StopAuth)
	head := cmp.Or(rep.resp, rep.partial)
	switch {
	case !rep.sent:
		return cmp.Or(st, stopped(capdir.StopUnreachable))
	case head == nil && st != nil:
		return s.left(st, "no answer came before the run stopped")
	case !rep.answered && rep.written:
		return s.left(stopped(capdir.StopUnreachable), "no answer came")
	case !rep.answered:
		return stopped(capdir.StopUnreachable)
	case head == nil:
		return s.left(refused, "its answer could not be read")
	case head.Status == http.StatusUnauthorized || head.Status == http.StatusForbidden:
		return cmp.Or(st, refused)
	case head.Status < 200 || head.Status > 299:
		return cmp.Or(st, stopped(capdir.StopUnreachable)) // a busy or failing BMC, which a resume can wait out
	}
	token, _ := wire.Get(rep.fields, "X-Auth-Token") // never a trailer's
	location, _ := wire.Get(rep.fields, "Location")
	path := s.sessionPath(location)
	switch {
	case token == "":
		return s.left(cmp.Or(st, refused), "its answer carries no token")
	case s.tc.Guard.Created(path) != nil:
		return s.left(cmp.Or(st, refused), "its Location names no session in the collection on the target")
	}
	s.token, s.session = token, path
	s.took(path)
	s.tc.Guard.SetToken(token)
	if rep.resp == nil {
		return cmp.Or(st, refused)
	}
	return cmp.Or(st, s.keyed())
}

// keyed refuses, as a policy stop, a secret within a path the run keys on: written scrubbed, the service root,
// the session collection or the session would be another path in the capture than on the BMC. It refuses a token
// too short to be a secret, which the scrub would wreck every body with, or too long, which it would pay for in
// every byte.
func (s *state) keyed() *stop {
	if s.token != "" && !tokenLength(s.token) {
		s.unheld = true
		return stopped(capdir.StopPolicy)
	}
	for _, p := range []string{serviceRoot, s.collection, s.session} {
		if s.scrub.String(p) != p {
			return stopped(capdir.StopPolicy)
		}
	}
	if s.pw.String(s.token) != s.token {
		return stopped(capdir.StopPolicy) // a token holding the password is never known to a resume
	}
	return nil
}

// tokenLength says whether a token's length is one the run takes.
func tokenLength(token string) bool { return len(token) >= minToken && len(token) <= maxToken }

const (
	minToken = 16
	maxToken = 4 << 10
)

// left records why a session a login may have made was not taken, so is reported as left on the BMC,
// and returns st.
func (s *state) left(st *stop, why string) *stop {
	s.lost = fmt.Errorf("a session the login made may be left: %s", why) // the collection is the BMC's to name
	return st
}

// sessionPath is the path a login's Location names: the Location itself when it is a path, else the
// path of an absolute URL on the target's scheme, host and port. A query or a fragment names none,
// nor does any other Location, and none is empty.
func (s *state) sessionPath(location string) string {
	if strings.ContainsAny(location, "?#") {
		return ""
	}
	if strings.HasPrefix(location, "/") {
		return location
	}
	u, err := url.Parse(location)
	t := s.r.Target
	if err != nil || u.User != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, t.Scheme) ||
		!strings.EqualFold(u.Hostname(), t.Hostname()) || port(u) != port(t) {
		return ""
	}
	return u.EscapedPath()
}

// relogin replaces the session. Once another is taken the old one is deleted, whatever stopped the
// login, on the context the logout uses.
func (s *state) relogin(ctx context.Context) *stop {
	old := s.session
	st := s.login(ctx)
	s.reloginAt = s.r.Clock.Now()
	if s.session == old {
		return st
	}
	_, deleted := s.do(s.final, call{phase: capdir.PhaseSession, method: "DELETE", target: old, creds: true, exempt: true})
	return cmp.Or(st, deleted)
}

// logout deletes the session, whatever ended the run, on a context the first signal does not end, and
// says how it went: ok, failed, timeout, or none when no session was made. A failure comes with why,
// and the stop of a DELETE the run could not send.
func (s *state) logout() (string, *stop, error) {
	if s.session == "" {
		if s.lost != nil {
			return "failed", nil, s.lost
		}
		return "none", nil, nil
	}
	if s.recovery > 0 {
		// The BMC was failing its checks when the run stopped: give it the next back-off before the DELETE.
		if s.r.Log != nil {
			s.r.Log.Info("waiting before logging out", "wait_ms", millis(s.recovery))
		}
		s.c.Guards.Backoff++
		if st := s.pause(s.final, s.recovery, false); st != nil {
			err := errors.New("the session was not deleted: the logout was abandoned")
			return "failed", nil, errors.Join(s.lost, err)
		}
	}
	rep, st := s.do(s.final, call{phase: capdir.PhaseSession, method: "DELETE", target: s.session, creds: true, exempt: true,
		unpaced: s.recovery > 0})
	outcome, why := "ok", ""
	switch {
	case errors.Is(rep.err, wire.ErrTimeout):
		outcome, why = "timeout", describe(rep.err, s.r.Limits.MaxBody)
	case rep.resp == nil:
		outcome, why = "failed", describe(rep.err, s.r.Limits.MaxBody)
	case rep.resp.Status < 200 || rep.resp.Status > 299:
		outcome, why = "failed", fmt.Sprintf("status %d", rep.resp.Status)
	}
	var err error
	if why != "" {
		err = fmt.Errorf("the session was not deleted: %s", why) // its path is the BMC's to name
	}
	if s.lost != nil {
		outcome, err = "failed", errors.Join(s.lost, err)
	}
	return outcome, st, err
}

// deleteStale sends one DELETE of each session earlier runs left, as a resume does once logged in, and
// records how each went. A path the BMC gave the run's own new session names no earlier one now, so it is
// gone. A stop ends it, and the rest wait for the next resume.
func (s *state) deleteStale() *stop {
	outcomes := []string{}
	defer func() { s.j.Runs[len(s.j.Runs)-1].StaleLogout = outcomes }()
	found, st := s.unhide()
	if st != nil {
		return st
	}
	if n := len(s.hidden) - len(found); n > 0 {
		// Unseen is not gone: the listing may be paged, capped, or no collection at all.
		for range n {
			outcomes = append(outcomes, "failed")
		}
		s.staleErr = errors.Join(s.staleErr, fmt.Errorf("%d sessions of earlier runs possibly left: known by digest, "+
			"not found in the session listing", n))
	}
	for _, path := range append(slices.Clone(s.stale), slices.Sorted(maps.Keys(found))...) {
		if path == s.session {
			outcomes = append(outcomes, "gone")
			continue
		}
		guarded := s.tc.Guard.Stale(path)
		outcome, why := "failed", "it is no session of the collection"
		var st *stop
		if guarded == nil {
			outcome, why, st = s.deleteOne(path)
		}
		if outcome == "ok" || outcome == "gone" || guarded != nil {
			s.undeleted = slices.DeleteFunc(s.undeleted, func(p string) bool { return p == path })
			if d, ok := found[path]; ok {
				s.hidden = slices.DeleteFunc(s.hidden, func(h capdir.Digest) bool { return h == d })
			}
		}
		if why != "" {
			s.staleErr = errors.Join(s.staleErr, fmt.Errorf("a session of an earlier run was not deleted: %s", why))
		}
		if outcomes = append(outcomes, outcome); st != nil {
			return st
		}
	}
	return nil
}

// unhide finds the sessions earlier runs left that the journal knows by digest alone, listing the collection: it
// returns the members matched, each with its digest. A digest no member matches is kept, for a later resume.
func (s *state) unhide() (found map[string]capdir.Digest, st *stop) {
	if len(s.hidden) == 0 {
		return nil, nil
	}
	rep, st := s.get(s.final, call{phase: capdir.PhaseSession, target: s.collection, keep: true})
	if st != nil || rep.resp == nil || rep.resp.Status != http.StatusOK {
		return nil, st
	}
	_, _, ids := collection(rep.resp.Body, s.r.Limits)
	found = map[string]capdir.Digest{}
	for _, d := range s.hidden {
		for _, id := range ids {
			if p := s.hiddenPath(d, id); p != "" {
				found[p] = d
				break
			}
		}
	}
	return found, nil
}

// hiddenPath is the session path d is the digest of, when it is the member id less any trailing slash. None is the
// digest of a path with one: a login's guard refuses such a path, and a path read back from a line is scrubbed, so
// holds no secret to hide.
func (s *state) hiddenPath(d capdir.Digest, id string) string {
	if bare := strings.TrimSuffix(id, "/"); s.key.Matches(digestsOf([]capdir.Digest{d})[0], bare) {
		return bare
	}
	return ""
}

// deleteOne sends the DELETE of an earlier run's session, and says how it went and why not well, with the
// stop the DELETE met.
func (s *state) deleteOne(path string) (outcome, why string, st *stop) {
	rep, st := s.do(s.final, call{phase: capdir.PhaseSession, method: "DELETE", target: path, creds: true, exempt: true,
		stale: true})
	switch {
	case errors.Is(rep.err, wire.ErrTimeout):
		return "timeout", "timeout", st
	case rep.resp == nil:
		return "failed", describe(rep.err, s.r.Limits.MaxBody), st
	case rep.resp.Status == http.StatusNotFound:
		return "gone", "", st
	case rep.resp.Status < 200 || rep.resp.Status > 299:
		return "failed", fmt.Sprintf("status %d", rep.resp.Status), st
	}
	return "ok", "", st
}

// collection reads a collection, holding no more links than the crawl does: the count it reports,
// if any, how many members it lists, and the ids of those whose links it holds, in order. A member
// whose id is given twice has the last.
func collection(body []byte, lim Limits) (*int, int, []string) {
	doc, err := redfish.Parse(body, lim.MaxLinks, lim.MaxLinkBytes)
	if err != nil {
		return nil, 0, nil // a body that is not a collection lists none
	}
	var ids []string
	last := ""
	for _, l := range doc.Links {
		switch {
		case !redfish.Member(l.Pointer):
		case l.Pointer == last:
			ids[len(ids)-1] = l.Raw
		default:
			ids, last = append(ids, l.Raw), l.Pointer
		}
	}
	return doc.Count, doc.Members, ids
}

// readBack says whether rep is a 200 whose body a resume reads back as the run read it: a body past --max-body is
// kept to it, cut where the run may have read it whole, so neither reads it.
func readBack(rep reply) bool {
	return rep.resp != nil && rep.resp.Status == http.StatusOK && !errors.Is(rep.err, wire.ErrBodyOver)
}

// snapshot reads the session collection: the count it reports, or the members it lists, and
// whether the run's own session is among them. The members are not followed. An answer other than
// 200, or past --max-body, counts nothing; a stop before one reads no snapshot.
func (s *state) snapshot(ctx context.Context) (*capdir.SessionCount, *stop) {
	rep, st := s.get(ctx, call{phase: capdir.PhaseSession, target: s.collection, keep: true})
	switch {
	case st != nil:
		return nil, st
	case !readBack(rep):
		return &capdir.SessionCount{}, nil
	}
	count, n, ids := collection(rep.resp.Body, s.r.Limits)
	if count != nil {
		n = *count
	}
	return &capdir.SessionCount{Count: n, Own: s.session != "" && slices.Contains(ids, s.session)}, nil
}

// members lists the members of the Systems collection, from done when an earlier run read it.
func (s *state) members(ctx context.Context, done *reply) ([]string, *stop) {
	var rep reply
	var st *stop
	if done != nil {
		rep = *done
	} else {
		rep, st = s.get(ctx, call{phase: capdir.PhaseHost, target: s.systems, keep: true})
	}
	if st != nil || !readBack(rep) {
		return nil, st
	}
	_, n, ids := collection(rep.resp.Body, s.r.Limits)
	if len(ids) < n {
		ids = append(ids, "") // the members it holds no id for, one key with no state
	}
	return ids, nil
}

// maxSystems bounds the systems the host phase reads, far past the few a node holds.
const maxSystems = 256

// hostFacts is a system's body cut to what powerStates reads of it, read as it reads them.
func hostFacts(body []byte) []byte {
	doc := readStrict[struct{ PowerState string }](body) // a body without one leaves it empty
	out, _ := json.Marshal(struct{ PowerState, Name string }{doc.PowerState, nameOf(body)})
	return out
}

// powerStates reads each system's PowerState; one that does not answer 200 with one, whose body is past --max-body,
// or is not read, is empty. The relays are the systems whose Name holds the run's relay name. A system an earlier run
// read is taken from its line in done.
func (s *state) powerStates(ctx context.Context, systems []string, done map[string]*reply) (
	states map[string]string, relays []string, _ *stop) {
	states = map[string]string{}
	for i, id := range systems {
		states[id] = ""
		if i >= maxSystems || !transport.PlainPath(id) {
			continue
		}
		var rep reply
		if l := done[id]; l != nil {
			rep = *l
		} else {
			var st *stop
			if rep, st = s.get(ctx, call{phase: capdir.PhaseHost, target: id, from: s.systems, keep: true}); st != nil {
				return nil, nil, st
			}
		}
		if readBack(rep) {
			states[id] = readStrict[struct{ PowerState string }](rep.resp.Body).PowerState // none leaves it empty
			if s.r.Relay != "" && strings.Contains(nameOf(rep.resp.Body), s.r.Relay) {
				relays = append(relays, strings.TrimRight(id, "/")+"/")
			}
		}
	}
	return states, relays, nil
}
