// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"slices"
	"strconv"

	"github.com/sineferro/tyto/internal/format/trace"
)

// MaxBodyStored is the most a request body is stored to; a body over it is only counted.
const MaxBodyStored = 1 << 20

// recorder takes a body as it streams by. It never fails and never holds the body.
type recorder struct {
	s      *server
	n      int64
	side   *trace.Sidecar // nil when the body is not stored
	h      hash.Hash      // of a body not stored
	reason string         // why it is not
	parts  *partSplitter
	scan   *uploadScanner
	// keep, when set, holds the first bytes of the body, for a session create's user name.
	keep *head
}

// maxHead is the most of a session create's body kept to read its user name from.
const maxHead = 16 << 10

// head is the first maxHead bytes of what is written to it.
type head struct {
	b    []byte
	over bool
}

func (h *head) Write(p []byte) {
	if room := maxHead - len(h.b); len(p) > room {
		p, h.over = p[:room], true
	}
	h.b = append(h.b, p...)
}

// store starts a recorder that keeps at most most bytes of a body in the sidecar named file; with no
// sidecar, it is told why none is kept.
func (s *server) store(file string, most int64, reason string) *recorder {
	r := &recorder{s: s, reason: reason}
	if reason == "" {
		if side, err := s.w.Sidecar(file, most); err == nil {
			r.side = side
			return r
		}
		s.lost()
		r.reason = trace.ReasonError
	}
	r.h = sha256.New()
	return r
}

// lost counts a line, or a body, the run could not record.
func (s *server) lost() {
	s.mu.Lock()
	s.gaps++
	s.mu.Unlock()
}

func (r *recorder) Write(p []byte) (int, error) {
	r.n += int64(len(p))
	if r.side != nil {
		_, _ = r.side.Write(p)
	} else {
		r.h.Write(p)
	}
	if r.parts != nil {
		_, _ = r.parts.Write(p)
	}
	if r.scan != nil {
		_, _ = r.scan.Write(p)
	}
	if r.keep != nil {
		r.keep.Write(p)
	}
	return len(p), nil
}

// pending says whether the body has a sidecar whose closing waits for the disk.
func (r *recorder) pending() bool { return r != nil && (r.side != nil || r.parts != nil) }

// body is what was recorded of the body, of content type typ. It waits for the sidecars to reach the disk, so it
// is for once the body has gone by.
func (r *recorder) body(typ string) *trace.Body {
	var b trace.Body
	if r.side != nil {
		var err error
		if b, err = r.side.Close(); err != nil {
			r.s.lost()
		}
	} else {
		b = trace.Body{Len: r.n, SHA256: hex.EncodeToString(r.h.Sum(nil)), Reason: r.reason}
	}
	b.Type = trace.Text(typ)
	if r.parts != nil {
		r.parts.Close()
		b.Parts = r.parts.Parts()
	}
	return &b
}

// sidecars are what the recorders stored their bodies in. It is for once body has closed them.
func sidecars(recs ...*recorder) []*trace.Sidecar {
	var out []*trace.Sidecar
	for _, r := range recs {
		if r == nil {
			continue
		}
		if r.side != nil {
			out = append(out, r.side)
		}
		if r.parts != nil {
			out = append(out, r.parts.kept...)
		}
	}
	return out
}

// drop removes the sidecars of bodies no line names, and gives back what they held of the trace.
func drop(sides []*trace.Sidecar) {
	for _, side := range sides {
		side.Drop()
	}
}

// held says whether the request holds a place in the queue for its bodies, taking one if it can.
func (x *exch) held() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.place {
		x.place = x.s.q.hold()
	}
	return x.place
}

// store is the server's store for one of the request's bodies, which is not stored, and is lost, when the queue
// has no place for the request.
func (x *exch) store(file string, most int64) *recorder {
	if !x.held() {
		x.s.lost()
		return x.s.store(file, 0, trace.ReasonError)
	}
	return x.s.store(file, most, "")
}

// requestRecorder is the recorder of a request body of n bytes to its path: not stored when it is an upload or
// over 1 MiB, and then its parts, if it is multipart, are listed.
func (x *exch) requestRecorder(contentType string) *recorder {
	s := x.s
	file := "bodies/" + strconv.Itoa(x.seq) + ".req"
	switch {
	case s.isUpload(x.path):
		r := s.store(file, 0, trace.ReasonUpload)
		if parts, ok := newPartSplitter(contentType); ok {
			parts.store = func(i int) *trace.Sidecar {
				if !x.held() {
					s.lost()
					return nil
				}
				side, err := s.w.Sidecar(file+"."+strconv.Itoa(i), MaxBodyStored)
				if err != nil {
					s.lost()
				}
				return side
			}
			parts.lost = s.lost
			r.parts = parts
		}
		return r
	case x.cl > MaxBodyStored:
		return s.store(file, 0, trace.ReasonSize)
	}
	return x.store(file, min(s.lim.Body, MaxBodyStored))
}

// isUpload says whether an answer named path as an upload target.
func (s *server) isUpload(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.uploads, path)
}

func (s *server) learn(paths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range paths {
		if len(s.uploads) == MaxUploadURIs {
			return
		}
		if !slices.Contains(s.uploads, p) {
			s.uploads = append(s.uploads, p)
		}
	}
}
