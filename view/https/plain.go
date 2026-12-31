// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/tyto/controller"
)

// ServeStream answers the plain HTTP requests that arrive on conn in turn as do does, until one cannot be framed, gets no
// answer or asks for the close, or the stream ends. A chunked write is answered 411 before that end. It applies no fault and
// waits for the next request as long as the caller lets it: it is for a stream of the node's own making, which the caller ends.
// A write that does not finish within stall on clk closes conn, as the far end may be an emulator that stops while its writes
// are not taken.
func ServeStream(ctx context.Context, clk clock.Clock, conn net.Conn,
	do func(context.Context, *controller.Request) controller.Answer, stall time.Duration) {
	br := bufio.NewReader(conn)
	w := stalled{conn, clk, stall}
	for ctx.Err() == nil {
		req, err := wire.ReadRequest(br)
		if unsized(req, err) {
			_ = writeLengthRequired(w)
			return
		}
		if err != nil || req.Length > maxBody {
			return
		}
		if waits(req) {
			if _, err := io.WriteString(w, goOn); err != nil {
				return
			}
		}
		body, err := bounded.Read(req.Body, maxBody)
		if err != nil {
			return
		}
		r := request(req, body, true)
		// An update is taken from a stream alone, and this view cannot ask whether the path is one of its.
		if req.Method == http.MethodPost {
			r.Stream, r.Length = bytes.NewReader(body), int64(len(body))
		}
		a := do(ctx, r)
		if !streamAnswer(w, req.Method, a) || req.Proto != "HTTP/1.1" || wire.Closes(req.Proto, req.Headers) {
			return
		}
	}
}

// request is req as the controller is asked it, with body what was read of it. What a write sets is read from a whole
// body alone: one left unread or streamed sets nothing known here.
func request(req *wire.IncomingRequest, body []byte, whole bool) *controller.Request {
	path, query, _ := strings.Cut(req.Target, "?")
	r := &controller.Request{Method: req.Method, Path: path, RawQuery: query, Header: req.Headers, Body: body}
	if writes(req.Method) {
		if sets, ok := redfish.ReadPatch(body); ok && whole {
			r.Write = &controller.Write{Props: sets}
		}
	}
	return r
}

// writes says whether a request of method is a write.
func writes(method string) bool {
	switch method {
	case http.MethodPatch, http.MethodPut, http.MethodPost, http.MethodDelete:
		return true
	}
	return false
}

// streamAnswer writes a, and says whether the stream may carry another. An answer that goes on has no end to frame the
// next request by, so it is none here.
func streamAnswer(conn io.Writer, method string, a controller.Answer) bool {
	if a.Done != nil {
		defer a.Done()
	}
	if a.Unanswered || a.Feed != nil {
		return false
	}
	a = coded(a)
	w := bufio.NewWriter(conn)
	if wire.WriteHead(w, framed(a)) != nil {
		return false
	}
	if method != http.MethodHead && !controller.EndsAtHead(a.Status) {
		for _, p := range append([][]byte{a.Body}, a.Parts...) {
			_, _ = w.Write(p) // a write that fails fails the flush too
		}
	}
	return w.Flush() == nil
}

// stalled is a conn whose every write closes it where it does not finish within stall on clk.
type stalled struct {
	conn  net.Conn
	clk   clock.Clock
	stall time.Duration
}

func (s stalled) Write(p []byte) (int, error) {
	defer s.clk.AfterFunc(s.stall, func() { _ = s.conn.Close() }).Stop()
	return s.conn.Write(p)
}
