// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
)

// errFed is the end of an answer whose body went on: nothing framed it, so the connection ends with it.
var errFed = errors.New("https: a fed answer ended the connection")

// fedHead is the head of a, whose body goes on: it states no length, and that the connection ends with the body.
func fedHead(a controller.Answer) *wire.Response {
	headers := make([]wire.Header, 0, len(a.Header)+1)
	for _, h := range a.Header {
		if !strings.EqualFold(h.Name, "Content-Length") && !strings.EqualFold(h.Name, "Transfer-Encoding") {
			headers = append(headers, h)
		}
	}
	headers = append(headers, wire.Header{Name: "Connection", Value: "close"})
	return &wire.Response{Status: a.Status, Reason: http.StatusText(a.Status), Headers: headers}
}

// fed writes a, whose body goes on: its head with no length, its body, then each part its feed sends, as it comes, each
// write under the guard, until the feed closes, the client goes or ctx ends.
func fed(ctx context.Context, conn *tls.Conn, br *bufio.Reader, w *bufio.Writer, a controller.Answer,
	guard time.Duration) error {
	// Nothing more is read of the connection but its end, which says the client has gone: what it sends meanwhile is
	// dropped.
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	gone, cancel := context.WithCancel(ctx)
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer cancel()
		_, _ = io.Copy(io.Discard, br)
	}()
	defer func() {
		_ = conn.SetReadDeadline(time.Unix(1, 0)) // a deadline already past ends the read
		<-read
	}()
	write := func(parts ...[]byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(guard)); err != nil {
			return err
		}
		for _, p := range parts {
			if _, err := w.Write(p); err != nil {
				return err
			}
		}
		return w.Flush()
	}
	if err := wire.WriteHead(w, fedHead(a)); err != nil {
		return err
	}
	if err := write(append([][]byte{a.Body}, a.Parts...)...); err != nil {
		return err
	}
	for {
		select {
		case p, ok := <-a.Feed:
			if !ok {
				return errFed
			}
			if err := write(p); err != nil {
				return err
			}
		case <-gone.Done():
			return errFed
		}
	}
}
