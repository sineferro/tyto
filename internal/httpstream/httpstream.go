// SPDX-License-Identifier: BSD-3-Clause

// Package httpstream answers HTTP on one stream that carries every connection of a virtual machine's guest to an address, and
// shows neither where one begins nor where it ends, as QEMU's guest forwarding to a character device does. net/http would end
// the stream with the first of them. Nothing that a guest sends or is sent reaches an error or a log.
//
// The bounds on a guest that stalls run on the wall clock, since they keep the stream free and model nothing.
package httpstream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	maxHeader   = 16 << 10         // a request's line and header
	maxBody     = 128 << 10        // a request's body
	maxHeld     = 1 << 20          // an answer that a handler gives no length for
	requestTime = 10 * time.Second // from a request's first byte to its last
	answerTime  = 5 * time.Second  // for each piece of an answer to be taken
)

// errGone says that the guest asks for something else in the middle of an answer.
var errGone = errors.New("httpstream: the answer is not wanted any more")

// errLong is an answer with no length that is too long to hold.
var errLong = errors.New("httpstream: the answer has no length and is too long")

// Serve has h answer the guest's requests on conn, one after the other, until conn or ctx ends, and closes it. What is no whole
// request is passed over. A guest that takes no more of an answer, or asks for something else before it has a file whole, ends
// the stream, since the rest would go to its next connection: the caller then makes a new one and serves that.
func Serve(ctx context.Context, conn net.Conn, h http.Handler) {
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	in := &io.LimitedReader{R: conn}
	rd := bufio.NewReader(in)
	for {
		in.N = maxHeader
		_ = conn.SetReadDeadline(time.Time{})
		if _, err := rd.Peek(1); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(requestTime))
		r, err := http.ReadRequest(rd)
		if err == nil {
			in.N = maxBody
			a := &answer{conn: conn, rd: rd, bare: r.Method == http.MethodHead, header: http.Header{}}
			ask(h, a, r.WithContext(context.WithValue(ctx, http.ServerContextKey, h))) // which has a proxy say that it was cut
			if a.end() != nil {
				return
			}
			_, err = io.Copy(io.Discard, r.Body)
		}
		if err != nil {
			_, _ = rd.Discard(rd.Buffered())
		}
	}
}

// ask has h write the answer to r, which is none where h gives it up in the middle as it would one of net/http's.
func ask(h http.Handler, a *answer, r *http.Request) {
	defer func() {
		switch p := recover(); p {
		case nil:
		case http.ErrAbortHandler:
			a.err = http.ErrAbortHandler
		default:
			panic(p)
		}
	}()
	h.ServeHTTP(a, r)
}

// answer writes the answer to one request. Only its length ends it on a stream that stays open, so what a handler writes
// without stating one is held until it is whole.
type answer struct {
	conn   net.Conn
	rd     *bufio.Reader // what the guest sends
	bare   bool          // the answer to a HEAD, which has no body
	header http.Header
	code   int
	begun  bool
	left   int64 // of the length that was stated
	held   bytes.Buffer
	asked  chan struct{} // closed once the guest sends something in the middle of the answer
	err    error
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(code int) {
	if a.code == 0 && code >= http.StatusOK { // an interim answer is let go
		a.code = code
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	if a.header.Get("Content-Length") == "" {
		if a.held.Len()+len(b) > maxHeld {
			a.err = errLong
			return 0, a.err
		}
		return a.held.Write(b)
	}
	a.begin()
	if a.asked != nil {
		select {
		case <-a.asked:
			a.err = errGone
		default:
		}
	}
	a.send(b)
	if a.asked == nil && a.left > 0 {
		_ = a.conn.SetReadDeadline(time.Time{})
		a.asked = make(chan struct{})
		go func() { _, _ = a.rd.Peek(1); close(a.asked) }()
	}
	return len(b), a.err
}

func (a *answer) begin() {
	if a.begun {
		return
	}
	a.begun = true
	a.left, a.err = strconv.ParseInt(a.header.Get("Content-Length"), 10, 64)
	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %d %s\r\n", a.code, http.StatusText(a.code))
	_ = a.header.Write(&head)
	head.WriteString("\r\n")
	a.left += int64(head.Len())
	a.send(head.Bytes())
}

func (a *answer) send(b []byte) {
	if a.err != nil || len(b) == 0 {
		return
	}
	_ = a.conn.SetWriteDeadline(time.Now().Add(answerTime))
	var n int
	n, a.err = a.conn.Write(b)
	a.left -= int64(n)
}

// end sends what is held. It fails where the stream does not stand at the end of the answer.
func (a *answer) end() error {
	if a.asked != nil {
		_ = a.conn.SetReadDeadline(time.Unix(1, 0)) // ends the wait for the guest
		<-a.asked
	}
	if a.err != nil {
		return a.err
	}
	a.WriteHeader(http.StatusOK)
	if a.header.Get("Content-Length") == "" {
		a.header.Set("Content-Length", strconv.Itoa(a.held.Len()))
	}
	a.begin()
	if a.bare {
		return a.err
	}
	a.send(a.held.Bytes())
	if a.err == nil && a.left != 0 {
		return io.ErrShortWrite
	}
	return a.err
}
