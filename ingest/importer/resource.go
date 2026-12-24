// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"bytes"
	"slices"
	"strings"

	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/redfish"
)

// Header is one response header as the input holds it.
type Header = answerer.Header

// Record is one answered request, as the importer takes it in memory.
type Record = answerer.Record

// BodyClass is the class of a failure's body.
type BodyClass string

const (
	FormRedfish BodyClass = "redfish" // a JSON object with a top-level error
	FormHTML    BodyClass = "html"
	FormEmpty   BodyClass = "empty"
	FormText    BodyClass = "text"
	FormOther   BodyClass = "other"
)

// Split is a request target as the store keys it: the path, the query after the first "?", and whether there is one.
// Neither is decoded, so that each names the answer as the wire carried it.
func Split(target string) (path, query string, queried bool) { return strings.Cut(target, "?") }

// Resource is one answer as captured. What a store hands out is a copy, but for what it lends.
type Resource struct {
	Path    string
	Query   string // the exact query string after "?" of a query's answer
	Status  int
	Headers []Header // as the input holds them: merged in records, in wire order and unmerged in a capture directory
	Merged  bool     // a header arrived more than once
	// Escaped indexes, in a capture directory, the Headers whose values were not UTF-8, so are written as capture
	// writes them: each invalid byte as \xNN and a backslash as \\.
	Escaped []int
	Body    []byte
	// Coding is the content coding a capture directory's body came in, gzip or deflate, which it was decoded from; the
	// head names none. It is empty for a body that came as it is kept.
	Coding     string
	Controller answerer.ID
	// Defect is the fault of a body declared to be captured as strict JSON refuses it: it is served as captured, and
	// nothing reads it as JSON. It is empty for every other body.
	Defect    redfish.Fault
	Generated bool           // a BMC answer the BMC made itself for a tree it relays, not relayed
	Truncated bool           // a log entry collection whose Members@odata.count exceeds the members present
	Form      BodyClass      // failures only
	Timing    *capdir.Timing // capture directories only
}

// Probe is one line of a capture directory's probe list, with the answer its request got when it was sent.
type Probe struct {
	ID      capdir.ProbeID
	Target  string
	Outcome capdir.Outcome
	Tag     string // the one If-None-Match the probe sent, or none
	Answer  *Resource
}

func (r Resource) copied() Resource {
	r.Headers, r.Body, r.Escaped = slices.Clone(r.Headers), bytes.Clone(r.Body), slices.Clone(r.Escaped)
	if r.Timing != nil {
		r.Timing = new(*r.Timing)
	}
	return r
}
