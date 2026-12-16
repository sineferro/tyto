// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"mime"
	"strings"

	"github.com/sineferro/tyto/internal/format/trace"
)

const (
	maxBoundary = 200
	maxPartHead = 16 << 10
	// maxPadding is how much transport padding may follow a boundary before it is taken for data.
	maxPadding = 256
	// maxPartStored is the most bytes a part that is not a file is stored to.
	maxPartStored = 1 << 20
)

type splitState int

const (
	seeking splitState = iota // before the first boundary, or inside a part
	afterBoundary
	inHead
	finished
)

type openPart struct {
	head   []trace.Field
	h      hash.Hash
	n      int64
	file   bool
	index  int
	side   *trace.Sidecar
	failed bool // its sidecar could not be made
}

// partSplitter finds the parts of a multipart body as it streams by, holding no more than a part's head.
type partSplitter struct {
	// store, when set, makes the sidecar of the part of this number, which is not a file, nil when it cannot.
	store func(part int) *trace.Sidecar
	// lost is called for a part whose sidecar a fault cut.
	lost func()

	delim []byte
	buf   []byte
	state splitState
	// inPart says a part is open, else the stream is before the first boundary.
	inPart bool
	cur    openPart
	parts  []trace.Part
	// sides are the closed parts' sidecars, by index into parts, which Parts settles: closing one waits for the
	// disk, which the data path never does.
	sides map[int]*trace.Sidecar
	// kept are the sidecars Parts kept, which a line that is lost drops.
	kept []*trace.Sidecar
}

// newPartSplitter splits bodies of contentType; false when it names no multipart boundary.
func newPartSplitter(contentType string) (*partSplitter, bool) {
	media, params, err := mime.ParseMediaType(contentType)
	b := params["boundary"]
	if err != nil || !strings.HasPrefix(media, "multipart/") || b == "" || len(b) > maxBoundary {
		return nil, false
	}
	// The first boundary needs no CRLF before it; a CRLF standing there makes it the same as the rest.
	return &partSplitter{delim: []byte("\r\n--" + b), buf: []byte("\r\n")}, true
}

func (s *partSplitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && s.state != finished {
		chunk := p[:min(len(p), 64<<10)]
		p = p[len(chunk):]
		s.buf = append(s.buf, chunk...)
		for s.step() {
		}
	}
	return n, nil
}

// step moves the split on by what is buffered, and says whether it can go further.
func (s *partSplitter) step() bool {
	switch s.state {
	case seeking:
		i := bytes.Index(s.buf, s.delim)
		if i < 0 {
			keep := min(len(s.buf), len(s.delim)-1)
			s.data(s.buf[:len(s.buf)-keep])
			s.buf = s.buf[len(s.buf)-keep:]
			return false
		}
		s.data(s.buf[:i])
		// Resliced, not copied: a run of false boundaries would otherwise copy the buffer once each.
		s.buf = s.buf[i+len(s.delim):]
		s.state = afterBoundary
	case afterBoundary:
		return s.boundary()
	case inHead:
		return s.head()
	}
	return s.state != finished
}

// boundary reads what follows a boundary: the closing dashes, or padding and the line's end. Anything else
// means that what looked like a boundary was data.
func (s *partSplitter) boundary() bool {
	if len(s.buf) < 2 {
		return false
	}
	if s.buf[0] == '-' && s.buf[1] == '-' {
		s.closePart()
		s.state = finished
		return false
	}
	i := 0
	for i < len(s.buf) && i <= maxPadding && (s.buf[i] == ' ' || s.buf[i] == '\t') {
		i++
	}
	switch {
	case i <= maxPadding && len(s.buf) < i+2:
		return false
	case i <= maxPadding && s.buf[i] == '\r' && s.buf[i+1] == '\n':
		s.closePart()
		s.buf = s.buf[i+2:]
		if s.state != finished {
			s.state = inHead
		}
	default:
		s.data(s.delim)
		s.state = seeking
	}
	return true
}

func (s *partSplitter) head() bool {
	var head []byte
	switch end := bytes.Index(s.buf, []byte("\r\n\r\n")); {
	case bytes.HasPrefix(s.buf, []byte("\r\n")):
		s.buf = s.buf[2:]
	case end > maxPartHead, end < 0 && len(s.buf) > maxPartHead+3: // a blank line within the cap is not yet whole
		s.state = finished
		return false
	case end >= 0:
		head = bytes.Clone(s.buf[:end])
		s.buf = s.buf[end+4:]
	default:
		return false
	}
	s.open(head)
	s.state = seeking
	return true
}

func (s *partSplitter) open(head []byte) {
	s.inPart = true
	s.cur = openPart{h: sha256.New(), index: len(s.parts) + 1, head: []trace.Field{}, file: true}
	for line := range strings.SplitSeq(string(head), "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && name != "" && len(s.cur.head) < trace.MaxFields {
			s.cur.head = append(s.cur.head, trace.Field{Name: trace.Text(name), Value: trace.Text(strings.Trim(value, " \t"))})
		}
	}
	if s.cur.file = s.isFile(); !s.cur.file && s.store != nil {
		s.cur.side = s.store(s.cur.index)
		s.cur.failed = s.cur.side == nil
	}
}

// isFile is whether the part is, or cannot be told not to be, a file: only a form field that names no file
// is stored.
func (s *partSplitter) isFile() bool {
	for _, f := range s.cur.head {
		if !strings.EqualFold(string(f.Name), "Content-Disposition") {
			continue
		}
		disp, params, err := mime.ParseMediaType(string(f.Value))
		_, named := params["filename"]
		_, ext := params["filename*"]
		return err != nil || disp != "form-data" || named || ext
	}
	return true
}

func (s *partSplitter) data(b []byte) {
	if !s.inPart || len(b) == 0 {
		return
	}
	s.cur.h.Write(b)
	s.cur.n += int64(len(b))
	if s.cur.side != nil {
		_, _ = s.cur.side.Write(b)
	}
}

// closePart ends the open part, if any, and ends the split at the part limit.
func (s *partSplitter) closePart() {
	if !s.inPart {
		return
	}
	s.inPart = false
	p := trace.Part{Headers: s.cur.head, Len: s.cur.n, SHA256: hex.EncodeToString(s.cur.h.Sum(nil))}
	switch {
	case s.cur.file:
		p.Reason = trace.ReasonUpload
	case s.cur.failed:
		p.Reason = trace.ReasonError
	case s.cur.side == nil:
		p.Reason = trace.ReasonSize
	default:
		if s.sides == nil {
			s.sides = map[int]*trace.Sidecar{}
		}
		s.sides[len(s.parts)] = s.cur.side
		s.cur.side = nil
	}
	s.parts = append(s.parts, p)
	if len(s.parts) == trace.MaxParts {
		s.state = finished
	}
}

// Parts are the parts found, at most trace.MaxParts: each one's headers, length and hash, and the sidecar of
// one that is not a file and fits. It waits for the sidecars to reach the disk, once the body has ended.
func (s *partSplitter) Parts() []trace.Part {
	for i, side := range s.sides {
		p := &s.parts[i]
		switch body, err := side.Close(); {
		case err != nil:
			side.Drop()
			p.Reason = trace.ReasonError
			if s.lost != nil {
				s.lost()
			}
		case body.Truncated || body.Len > maxPartStored:
			side.Drop()
			p.Reason = trace.ReasonSize
		default:
			p.File = body.File
			s.kept = append(s.kept, side)
		}
	}
	s.sides = nil
	return s.parts
}

// Close drops the sidecar of a part the body ended in.
func (s *partSplitter) Close() {
	if s.cur.side != nil {
		s.cur.side.Drop()
		s.cur.side = nil
	}
}
