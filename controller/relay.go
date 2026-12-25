// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"net/http"
	"slices"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine"
)

// Relayer answers for another controller's tree, on the exposing controller's view of the machine, while it is open.
type Relayer interface {
	Open(snap machine.Instant) bool
	Relay(ctx context.Context, r *Request, view View) Answer
	// Failure is the relayed controller's error at status for path, as the relay passes it on.
	Failure(path string, status int, view View) Answer
	// NotReady is the body the exposing controller answers a path the relay owns with while it is shut; empty for
	// the exposing controller's own general error.
	NotReady() []byte
	// Queries are how deep an expand inlines the relayed controller's resources.
	Queries() profile.Queries
	// Owner is the relayed controller, whose clock its resources show wherever they are inlined; nil where there is none.
	Owner() *Sim
}

// Relays says whether the controller would relay r rather than answer it itself: it is up, a relay owns r's path, and
// where it keeps sessions, r's credentials are known to it, as it checks them before it relays.
func (s *Sim) Relays(r *Request) bool {
	return !s.Down() && s.relayOf(r.Path) != nil && (s.table == nil || s.recognised(presented(r.Header)))
}

// recognised is known without its effects, for a question asked before the request is answered: the answer then
// authenticates once.
func (s *Sim) recognised(c credentials) bool {
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	return s.table.recognises(c)
}

// relayOf is the relay that answers path, or nil where the controller answers it itself.
func (s *Sim) relayOf(path string) Relayer {
	if s.route == nil {
		return nil
	}
	return s.route(path)
}

// Shut is the answer to path while the relay that owns it is shut, as of snap.
func (s *Sim) Shut(path string, snap machine.Instant) Answer {
	return s.notReady(s.relayOf(path), snap)
}

// notReady is the answer to a path rl owns while it is shut: 503 on this controller's own head, in the relay's
// not-ready form, or this controller's general error where the relay gives none.
func (s *Sim) notReady(rl Relayer, snap machine.Instant) Answer {
	var body []byte
	if rl != nil {
		body = rl.NotReady()
	}
	if len(body) == 0 {
		body = errorBody(s.errs, "GeneralError")
	}
	return Answer{Status: http.StatusServiceUnavailable, Header: s.dated(typed(s.src.Head(), profile.Redfish), snap.Now()),
		Body: slices.Clone(body), Standin: rl != nil}
}
