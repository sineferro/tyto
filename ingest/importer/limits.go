// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"cmp"

	"github.com/sineferro/roost/format/capdir"
)

// Limits bound an import. A zero field takes its DefaultLimits value; a negative one admits nothing.
type Limits struct {
	Bytes   int64 // every file the import reads, together
	Records int   // records or request lines
	Body    int   // one body
	Headers int   // the headers of one answer
	Header  int   // the bytes of one header's name and value
	// AllHeaders bounds the headers of every answer together, since each takes memory past its bytes.
	AllHeaders int
	Entries    int // the files and directories a walk of a directory visits, those it skips included
	// Held bounds what the answers hold once imported, each charged its path, headers and body and a fixed cost, and
	// the bytes of an input read whole.
	Held int64
}

// Body is the capture tool's --max-body ceiling, so any body a run may keep imports, and no larger one.
func stated() Limits {
	return Limits{Bytes: 4 << 30, Records: 1 << 20, Body: capdir.MaxBody, Headers: 1 << 10, Header: 64 << 10,
		AllHeaders: 1 << 20, Entries: 1 << 21, Held: 1 << 30}
}

// DefaultLimits are the bounds of an import whose Limits leave a field zero.
func DefaultLimits() Limits { return defaults() }

// maxBytes is the most an import's byte limit counts, far past any input, so that a read adding to it never wraps.
const maxBytes = 1 << 62

// resolve fills the zero fields of l from the defaults; a negative field admits nothing, so is refused up front.
func resolve(l Limits) (Limits, error) {
	if min(l.Bytes, l.Held) < 0 || min(l.Records, l.Body, l.Headers, l.Header, l.AllHeaders, l.Entries) < 0 {
		return l, ErrLimit
	}
	d := defaults()
	l.Bytes = min(l.Bytes, maxBytes)
	l.Bytes, l.Records, l.Body = cmp.Or(l.Bytes, d.Bytes), cmp.Or(l.Records, d.Records), cmp.Or(l.Body, d.Body)
	l.Headers, l.Header = cmp.Or(l.Headers, d.Headers), cmp.Or(l.Header, d.Header)
	l.AllHeaders, l.Entries, l.Held = cmp.Or(l.AllHeaders, d.AllHeaders), cmp.Or(l.Entries, d.Entries), cmp.Or(l.Held, d.Held)
	return l, nil
}

// An imported answer takes about 1.3 KiB past its bytes, measured on answers of a short path and no body, and each
// header a pair of strings held twice over while the list of them grows.
const (
	answerCost = 1300
	headerCost = 64
)

// heldWithin refuses answers that would hold more than lim takes once imported.
func heldWithin(lim Limits, answers []answer) error {
	var n int64
	for _, a := range answers {
		n += answerCost + int64(len(a.url()))
		if a.rec != nil {
			n += int64(len(a.rec.Body))
			for _, h := range a.rec.Headers {
				n += headerCost + int64(len(h.Name)+len(h.Value))
			}
		} else {
			if a.req.Body != nil {
				n += int64(a.req.Body.Len)
			}
			for _, h := range a.req.RespHeaders {
				n += headerCost + int64(len(h[0])+len(h[1]))
			}
		}
		if n > lim.Held {
			return ErrLimit
		}
	}
	return nil
}
