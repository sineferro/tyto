// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
)

// Resource is one captured answer, served as it was recorded.
type Resource struct {
	Status int
	Header []wire.Header
	Body   []byte
	// Coding is the content coding the body came in, gzip or deflate, which an answer of it is sent in; empty for none.
	Coding string
	// Defect is a body the capture holds on purpose that strict JSON refuses: it is answered as captured and read as
	// JSON by nothing, as one that is no JSON is.
	Defect bool
}

// Recorded holds what one controller answered in the capture.
type Recorded interface {
	// Captured is the answer captured at path, a resource or a failure.
	Captured(path string) (Resource, bool)
	// Query is the answer captured at path with exactly the query string query.
	Query(path, query string) (Resource, bool)
	// Example is a captured not-found answer in form f, whose head, and body for a form with no path in it,
	// stand for any path's.
	Example(f profile.Form) (Resource, bool)
	// Head is the head the controller answers with where the capture holds no answer of its own.
	Head() []wire.Header
}

// Opaque is src with each defect it holds bodiless, so that a read of one finds no JSON there, as in a body that is not
// JSON. A controller reads its capture through it, and only its answer to a GET of the defect takes the bytes captured.
func Opaque(src Recorded) Recorded { return opaque{src} }

type opaque struct{ Recorded }

func (o opaque) Captured(path string) (Resource, bool) {
	r, ok := o.Recorded.Captured(path)
	if r.Defect {
		r.Body = nil
	}
	return r, ok
}
