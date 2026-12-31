// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// guestBounds bound what a guest can hold of a service at a socket that the program connects to for each of its connections. They
// run on the wall clock, as the guest and the service do.
type guestBounds struct {
	conns int           // at once
	ask   time.Duration // for a whole request to come, and between two on one connection
	stall time.Duration // for a piece of an answer to be taken, and to come once the guest has ended its side
	dial  time.Duration // for a service elsewhere to be reached
	rest  time.Duration // for the guest to end its side of a connection after the service
}

var defaultGuestBounds = guestBounds{conns: 64, ask: 30 * time.Second, stall: time.Minute, dial: 30 * time.Second,
	rest: 10 * time.Minute}

const (
	maxGuestHead = 16 << 10               // a request's line and header
	maxGuestBody = 128 << 10              // its body
	acceptAgain  = 100 * time.Millisecond // after a connection could not be taken
)

// guestListener is a socket that the program connects to. It closes a connection past its places at once: the program waits as it
// connects where nobody takes the connection, and the whole guest with it.
type guestListener struct {
	net.Listener
	places chan struct{}
	stall  time.Duration
}

func (l guestListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.places <- struct{}{}:
			return &guestConn{conn.(stream), l.stall, sync.OnceFunc(func() { <-l.places })}, nil
		default:
			conn.Close()
		}
	}
}

type guestConn struct {
	stream
	stall time.Duration
	leave func()
}

func (c *guestConn) Write(b []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(c.stall))
	return c.stream.Write(b)
}

func (c *guestConn) Close() error {
	c.leave()
	return c.stream.Close()
}

// answer has h answer the guest's requests at l until ctx ends. Nothing that a guest sends reaches a log.
func answer(ctx context.Context, l net.Listener, h http.Handler, b guestBounds) {
	srv := &http.Server{Handler: http.MaxBytesHandler(h, maxGuestBody), ReadTimeout: b.ask, MaxHeaderBytes: maxGuestHead,
		ErrorLog: log.New(io.Discard, "", 0)}
	defer context.AfterFunc(ctx, func() { srv.Close() })()
	_ = srv.Serve(l)
}

// pass carries each of the guest's connections at l to one of its own to addr, byte for byte, until ctx ends.
func pass(ctx context.Context, l net.Listener, addr string, b guestBounds) {
	var open sync.WaitGroup
	defer open.Wait()
	defer l.Close()
	defer context.AfterFunc(ctx, func() { l.Close() })()
	for {
		conn, err := l.Accept()
		if err == nil {
			open.Go(func() { passOne(ctx, conn.(*guestConn), addr, b) })
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(acceptAgain):
		}
	}
}

// stream is a connection of which each side ends its own direction.
type stream interface {
	net.Conn
	CloseWrite() error
}

func passOne(ctx context.Context, guest stream, addr string, b guestBounds) {
	conn, err := (&net.Dialer{Timeout: b.dial}).DialContext(ctx, "tcp", addr)
	if err != nil {
		guest.Close()
		return
	}
	join(ctx, guest, conn.(stream), b)
}

// join carries what each of guest and service sends to the other until both have ended or one breaks, and closes both.
func join(ctx context.Context, guest, service stream, b guestBounds) {
	defer guest.Close()
	defer service.Close()
	end := func() { guest.Close(); service.Close() }
	defer context.AfterFunc(ctx, end)()
	var over atomic.Bool // the guest has ended its side
	carry := func(to stream, from io.Reader, wait time.Duration) {
		_, err := io.Copy(to, from)
		if from == guest {
			over.Store(true)
		}
		if err != nil || to.CloseWrite() != nil || to.SetReadDeadline(time.Now().Add(wait)) != nil {
			end()
		}
	}
	var asked sync.WaitGroup
	asked.Go(func() { carry(service, guest, b.stall) })
	carry(guest, readerFunc(func(p []byte) (int, error) {
		n, err := service.Read(p)
		if over.Load() {
			_ = service.SetReadDeadline(time.Now().Add(b.stall))
		}
		return n, err
	}), b.rest)
	asked.Wait()
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
