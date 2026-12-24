// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
)

// ServeStream answers the plain HTTP requests that arrive on conn in turn as c does, until one cannot be framed, gets no
// answer or asks for the close, or the stream ends. It applies no fault and waits for the next request as long as the
// caller lets it: it is for a stream of the node's own making, which the caller ends. A write that does not finish within
// stall on clk closes conn, as the far end may be an emulator that stops while its writes are not taken.
func ServeStream(ctx context.Context, clk clock.Clock, conn net.Conn, c Controller, stall time.Duration) {
	br := bufio.NewReader(conn)
	w := stalled{conn, clk, stall}
	for ctx.Err() == nil {
		req, err := wire.ReadRequest(br)
		if err != nil || req.Length > maxBody {
			return
		}
		body, err := io.ReadAll(io.LimitReader(req.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			return
		}
		path, query, _ := strings.Cut(req.Target, "?")
		r := &controller.Request{Method: req.Method, Path: path, RawQuery: query, Header: req.Headers, Body: body}
		switch req.Method {
		case http.MethodPatch, http.MethodPut, http.MethodPost, http.MethodDelete:
			if sets, ok := rf.Sets(body); ok {
				r.Write = &controller.Write{Props: sets}
			}
		}
		if !streamAnswer(w, req.Method, c.Do(ctx, r)) || req.Proto != "HTTP/1.1" || wire.Closes(req.Proto, req.Headers) {
			return
		}
	}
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
	if method != http.MethodHead {
		for _, p := range append([][]byte{a.Body}, a.Parts...) {
			if _, err := w.Write(p); err != nil {
				return false
			}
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
