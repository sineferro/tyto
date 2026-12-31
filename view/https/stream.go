// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/libhootl/net/wire"
)

// bodyRate is the slowest a streamed body may arrive, in bytes a second, over its whole length: a body is cut once it
// has taken as long as that rate allows, however steadily it arrives, plus one guard.
const bodyRate = 1 << 20

// bodyTime is how long a streamed body of length bytes may take.
func bodyTime(length int64, guard time.Duration) time.Duration {
	return time.Duration(length/bodyRate)*time.Second + guard
}

// streams says whether c reads the body of req itself, and the most bytes it takes.
func streams(c Controller, req *wire.IncomingRequest) (int64, bool) {
	path, _, _ := strings.Cut(req.Target, "?")
	return c.Streams(req.Method, path)
}

// unsized says whether req, which ReadRequest gave with err, is a write whose body is framed without its length, as a client
// sends one that it does not know the length of.
func unsized(req *wire.IncomingRequest, err error) bool {
	return req != nil && writes(req.Method) && errors.Is(err, wire.ErrTransferEncoding)
}

// lengthRequired answers a body of no declared length: an answer tells the client why, where a closed connection would look
// like a network fault.
func lengthRequired(conn net.Conn, guard time.Duration) error {
	if err := conn.SetWriteDeadline(time.Now().Add(guard)); err != nil {
		return err
	}
	return writeLengthRequired(conn)
}

func writeLengthRequired(w io.Writer) error {
	return wire.WriteResponse(w, &wire.Response{Status: http.StatusLengthRequired, Reason: "Length Required",
		Headers: []wire.Header{{Name: "Content-Length", Value: "0"}, {Name: "Connection", Value: "close"}}})
}

// goOn is the interim answer to a client that waits for one before it sends the body.
const goOn = "HTTP/1.1 100 Continue\r\n\r\n"

// waits says whether the client may hold back the body of req until it is told to go on.
func waits(req *wire.IncomingRequest) bool {
	v, _ := wire.Get(req.Headers, "Expect")
	return strings.EqualFold(v, "100-continue") && req.Proto == "HTTP/1.1" && req.Length > 0
}

// continuer sends the interim answer a client that asked for one waits for, once the controller first reads the body:
// a request the controller refuses unread is never told to send it. It is nil for a request that did not ask.
func continuer(conn net.Conn, req *wire.IncomingRequest, guard time.Duration) func() {
	if !waits(req) {
		return nil
	}
	return func() {
		if conn.SetWriteDeadline(time.Now().Add(guard)) == nil {
			_, _ = io.WriteString(conn, goOn)
		}
	}
}

// deadliner is a connection whose reads are cut at a deadline.
type deadliner interface{ SetReadDeadline(time.Time) error }

// stream is the body of a request as the controller reads it: exactly its declared length, each read under the socket
// guard, renewed by the read, and all of it within the time the length allows from the first read. An abort cuts the
// read under way and every one after it.
type stream struct {
	r     io.Reader
	conn  deadliner
	left  int64 // the bytes the controller has not read
	guard time.Duration
	total time.Duration
	end   time.Time // set at the first read
	first func()
	// drained, where set, is called once the last byte has been read and the deadline lifted: from then on nothing
	// reads the connection for the controller.
	drained func()

	mu      sync.Mutex // orders an abort against a read's renewal, so a renewal never undoes an abort
	aborted bool
}

// newStream is the stream of length bytes read from r, whose reads set deadlines on conn. A read ends no later than
// total from the first read, and first is called once, before the first read.
func newStream(r io.Reader, conn deadliner, length int64, guard, total time.Duration, first func()) *stream {
	return &stream{r: r, conn: conn, left: length, guard: guard, total: total, first: first}
}

// abort cuts the stream's reads, that under way included.
func (s *stream) abort() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.aborted = true
	_ = s.conn.SetReadDeadline(time.Unix(1, 0))
}

func (s *stream) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	if s.first != nil {
		s.first()
		s.first = nil
	}
	if err := s.renew(); err != nil {
		return 0, err
	}
	if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.r.Read(p)
	s.left -= int64(n)
	if err == io.EOF && s.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if s.left == 0 && s.drained != nil && s.lift() {
		s.drained()
	}
	return n, err
}

// renew arms the deadline of the next read, or refuses it once the stream is aborted.
func (s *stream) renew() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aborted {
		return errAborted
	}
	now := time.Now()
	if s.end.IsZero() {
		s.end = now.Add(s.total)
	}
	until := now.Add(s.guard)
	if until.After(s.end) {
		until = s.end
	}
	return s.conn.SetReadDeadline(until)
}

// lift takes the deadline off a stream read to its end, which nothing reads now for the controller, unless it was
// aborted.
func (s *stream) lift() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.aborted && s.conn.SetReadDeadline(time.Time{}) == nil
}

// errAborted is a read of a stream that was aborted.
var errAborted = errors.New("https: the stream was aborted")
