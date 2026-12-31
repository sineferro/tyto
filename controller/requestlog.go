// SPDX-License-Identifier: BSD-3-Clause

package controller

import "time"

// LogEntry is one request as the controller took it, in arrival order. It never holds a credential. Times are on the node clock.
type LogEntry struct {
	Method   string    `json:"method"`
	Path     string    `json:"path"`
	RawQuery string    `json:"query"`
	Auth     string    `json:"auth"` // the credential presented: "none", "basic", "token" or "other"
	Status   int       `json:"status"`
	At       time.Time `json:"at"`
	Done     time.Time `json:"done"`
	Fault    string    `json:"fault,omitempty"`  // the protocol fault applied to it
	Pinned   bool      `json:"pinned,omitempty"` // an operator's pin changed the answer, or the request set one
	// IPMI is set for a request that came over IPMI, whose method, path, query and auth are empty and whose status is 0.
	IPMI *IPMIRequest `json:"ipmi,omitempty"`
}

// Taken logs r, marked with its fault, as answered with status by a fault in this controller's place, 0 for a request
// the client got no answer to. Nothing else of the controller sees it.
func (s *Sim) Taken(r *Request, status int) {
	if s.table == nil {
		return
	}
	s.table.finish(s.table.arrive(r, presented(r.Header).kind), status, false)
}

// Log is the log of the requests over Redfish, oldest first: those answered or given up, in the order they arrived.
func (s *Sim) Log() []LogEntry {
	if s.table == nil {
		return nil
	}
	return s.table.entries()
}

// Dropped is how many entries the request log gave way to newer ones, so holds no longer.
func (s *Sim) Dropped() int {
	if s.table == nil {
		return 0
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	return s.table.dropped
}

type logged struct {
	LogEntry
	came uint64 // its place among the requests of every surface
	done bool
}

// arrive logs r as taken now, oldest entries giving way to keep the log within its bounds, and counts those that do.
// An entry keeps a prefix of each of its method, path and query, so that no few requests, sent before any
// credential is checked, can push every other one out.
func (t *table) arrive(r *Request, auth string) *logged {
	t.mu.Lock()
	defer t.mu.Unlock()
	clip := func(s string) string { return s[:min(len(s), maxLogField)] }
	t.arrivals++
	e := &logged{LogEntry: LogEntry{Method: clip(r.Method), Path: clip(r.Path), RawQuery: clip(r.RawQuery), Auth: auth,
		At: t.now(), Fault: r.Fault}, came: t.arrivals}
	t.log = append(t.log, e)
	t.logBytes += size(e.LogEntry)
	drop := 0
	for len(t.log)-drop > maxLog || t.logBytes > maxLogBytes && drop < len(t.log) {
		t.logBytes -= size(t.log[drop].LogEntry)
		drop++
	}
	clear(t.log[:drop]) // the array under the log holds no entry the log has dropped
	t.log = t.log[drop:]
	t.dropped += drop
	return e
}

func size(e LogEntry) int {
	return len(e.Method) + len(e.Path) + len(e.RawQuery) + len(e.Auth) + len(e.Fault)
}

func (t *table) finish(e *logged, status int, pinned bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e.Status, e.Done, e.Pinned, e.done = status, t.now(), pinned, true
}

func (t *table) entries() []LogEntry {
	es := t.answered()
	out := make([]LogEntry, 0, len(es))
	for _, e := range es {
		out = append(out, e.LogEntry)
	}
	return out
}

// answered are the entries of the log that are done.
func (t *table) answered() []logged {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]logged, 0, len(t.log))
	for _, e := range t.log {
		if e.done {
			out = append(out, *e)
		}
	}
	return out
}
