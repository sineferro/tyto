// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

// LowerBounds sets s's bounds before Start, so a test reaches them in a few requests.
func LowerBounds(s *Server, requests, requestBytes, events, conns, createBody int) {
	s.lim = limits{requests: requests, requestBytes: requestBytes, events: events, conns: conns, createBody: createBody}
}
