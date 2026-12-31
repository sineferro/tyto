// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/roost/testing/testkit"
)

// long is a bound that no test meets.
const long = time.Hour

// guestEnd is a socket of a service that run serves within b until the test ends, and a dialer of the guest's connections to it.
func guestEnd(t *testing.T, b guestBounds, run func(ctx context.Context, l net.Listener)) func() *net.UnixConn {
	t.Helper()
	path := filepath.Join(testkit.SocketDir(t), "s")
	l, err := net.Listen("unix", path)
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { defer close(over); run(ctx, guestListener{l, make(chan struct{}, b.conns), b.stall}) }()
	t.Cleanup(func() {
		cancel()
		within(t, "the end of the service", func() { <-over })
	})
	return func() *net.UnixConn {
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
		must(t, err)
		t.Cleanup(func() { conn.Close() })
		must(t, conn.SetDeadline(time.Now().Add(failsafe)))
		return conn
	}
}

func answered(t *testing.T, b guestBounds, h http.HandlerFunc) func() *net.UnixConn {
	t.Helper()
	return guestEnd(t, b, func(ctx context.Context, l net.Listener) { answer(ctx, l, h, b) })
}

func get(t *testing.T, conn net.Conn, more string) *http.Response {
	t.Helper()
	_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n"+more+"\r\n")
	must(t, err)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	must(t, err)
	return res
}

// shut says whether the service closed conn, with nothing more on it.
func shut(conn net.Conn) bool {
	n, err := conn.Read(make([]byte, 1))
	return n == 0 && err != nil && !isTimeout(err)
}

func isTimeout(err error) bool {
	e, ok := errors.AsType[net.Error](err)
	return ok && e.Timeout()
}

func TestAnswerBounds(t *testing.T) {
	t.Parallel()
	t.Run("a request that is not whole in time is over", func(t *testing.T) {
		conn := answered(t, guestBounds{conns: 1, ask: 20 * time.Millisecond, stall: long}, says("").ServeHTTP)()
		_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHo")
		must(t, err)
		if _, err := io.Copy(io.Discard, conn); isTimeout(err) {
			t.Error("the connection stays")
		}
	})
	t.Run("a whole answer may take longer than a piece of it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			conn, guest := duplex()
			defer conn.Close()
			l := &oneConn{conn: guest, closed: make(chan struct{})}
			b := guestBounds{conns: 1, ask: time.Minute, stall: time.Minute}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go answer(ctx, guestListener{l, make(chan struct{}, 1), b.stall}, http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, "wh")
					_ = http.NewResponseController(w).Flush()
					time.Sleep(2 * b.stall)
					_, _ = io.WriteString(w, "ole")
				}), b)
			if b, err := io.ReadAll(get(t, conn, "Connection: close\r\n").Body); string(b) != "whole" || err != nil {
				t.Errorf("%q, %v", b, err)
			}
		})
	})
	t.Run("a head that is too long is refused", func(t *testing.T) {
		conn := answered(t, guestBounds{conns: 1, ask: long, stall: long}, says("").ServeHTTP)()
		if res := get(t, conn, "X: "+strings.Repeat("a", 32<<10)+"\r\n"); res.StatusCode != 431 {
			t.Errorf("answered %d", res.StatusCode)
		}
	})
	t.Run("a body is read up to its bound", func(t *testing.T) {
		read := make(chan string, 1)
		dial := answered(t, guestBounds{conns: 2, ask: long, stall: long}, func(_ http.ResponseWriter, r *http.Request) {
			n, err := io.Copy(io.Discard, r.Body)
			read <- fmt.Sprint(n, err != nil)
		})
		for size, want := range map[int]string{128 << 10: "131072 false", 128<<10 + 1: "131072 true"} {
			// Not all of one that is too long may be taken.
			_, _ = fmt.Fprintf(dial(), "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s", size,
				strings.Repeat("a", size))
			within(t, "the reading", func() {
				if got := <-read; got != want {
					t.Errorf("of %d bytes: %q, want %q", size, got, want)
				}
			})
		}
	})
	t.Run("an answer that the guest stops taking is over", func(t *testing.T) {
		over := make(chan error, 1)
		conn := answered(t, guestBounds{conns: 1, ask: long, stall: 20 * time.Millisecond},
			func(w http.ResponseWriter, _ *http.Request) {
				for b := make([]byte, 64<<10); ; {
					if _, err := w.Write(b); err != nil {
						over <- err
						return
					}
				}
			})()
		_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		must(t, err)
		within(t, "the end of the answer", func() { <-over })
	})
	t.Run("a connection past the bound is closed at once, and there is room again once one ends", func(t *testing.T) {
		dial := answered(t, guestBounds{conns: 2, ask: long, stall: long}, says("x").ServeHTTP)
		one, two := dial(), dial()
		get(t, one, "")
		get(t, two, "")
		if !shut(dial()) {
			t.Error("a third is open")
		}
		res := get(t, one, "Connection: close\r\n")
		_, _ = io.Copy(io.Discard, res.Body)
		if !shut(one) {
			t.Fatal("the first is open")
		}
		get(t, dial(), "")
	})
}

// halves is one end of a connection in memory, whose deadlines go by the clock of a synctest bubble.
type halves struct {
	net.Conn // what it writes to
	in       net.Conn
}

// duplex is a connection in memory of which each end can end its own direction.
func duplex() (a, b halves) {
	ab, ba := net.Pipe()
	bb, aa := net.Pipe()
	return halves{ab, aa}, halves{bb, ba}
}

func (h halves) Read(b []byte) (int, error)         { return h.in.Read(b) }
func (h halves) SetReadDeadline(at time.Time) error { return h.in.SetReadDeadline(at) }
func (h halves) CloseWrite() error                  { return h.Conn.Close() }
func (h halves) Close() error                       { return errors.Join(h.Conn.Close(), h.in.Close()) }

func (h halves) SetDeadline(at time.Time) error {
	return errors.Join(h.Conn.SetDeadline(at), h.in.SetReadDeadline(at))
}

// oneConn is a listener that takes one connection.
type oneConn struct {
	conn   net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	if conn := l.conn; conn != nil {
		l.conn = nil
		return conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *oneConn) Addr() net.Addr { return &net.UnixAddr{Net: "unix"} }

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// far is a service that a guest's connections are passed on to, by its listener.
func far(t *testing.T, b guestBounds) (service net.Listener, dial func() *net.UnixConn) {
	t.Helper()
	service, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { service.Close() })
	return service, guestEnd(t, b, func(ctx context.Context, l net.Listener) { pass(ctx, l, service.Addr().String(), b) })
}

func TestPass(t *testing.T) {
	t.Parallel()
	bounds := guestBounds{conns: 4, stall: long, dial: failsafe, rest: long}
	take := func(t *testing.T, l net.Listener) *net.TCPConn {
		t.Helper()
		conn, err := l.Accept()
		must(t, err)
		t.Cleanup(func() { conn.Close() })
		must(t, conn.SetDeadline(time.Now().Add(failsafe)))
		return conn.(*net.TCPConn)
	}
	t.Run("two at once are carried byte for byte, each to the end of either side", func(t *testing.T) {
		service, dial := far(t, bounds)
		a := dial()
		fa := take(t, service)
		b := dial()
		fb := take(t, service)
		say := func(from, to net.Conn, words string) {
			t.Helper()
			_, err := io.WriteString(from, words)
			must(t, err)
			got := make([]byte, len(words))
			if _, err := io.ReadFull(to, got); err != nil || string(got) != words {
				t.Fatalf("%q came as %q, %v", words, got, err)
			}
		}
		say(a, fa, "is\x00this\r\n")
		say(b, fb, "no HTTP")
		say(fb, b, "to b")
		say(fa, a, "to a")
		must(t, a.CloseWrite())
		if _, err := io.Copy(io.Discard, fa); err != nil {
			t.Errorf("the service sees the guest's end as %v", err)
		}
		whole := bytes.Repeat([]byte("after the end "), 1<<16)
		go func() { _, _ = fa.Write(whole); fa.Close() }()
		if got, err := io.ReadAll(a); err != nil || !bytes.Equal(got, whole) {
			t.Errorf("after its end the guest got %d bytes of %d, %v", len(got), len(whole), err)
		}
		must(t, fb.SetLinger(0))
		fb.Close()
		if !shut(b) {
			t.Error("a connection that the service broke stays with the guest")
		}
		if _, err := b.Write([]byte("x")); err == nil {
			t.Error("the guest may still send on it")
		}
	})
	t.Run("where nobody listens the guest's connection is closed", func(t *testing.T) {
		service, dial := far(t, bounds)
		service.Close()
		if !shut(dial()) {
			t.Error("it stays")
		}
	})
	t.Run("a guest that does not end after the service is let go in time", func(t *testing.T) {
		b := bounds
		b.rest = 20 * time.Millisecond
		service, dial := far(t, b)
		conn := dial()
		must(t, take(t, service).CloseWrite())
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Errorf("the guest sees the service's end as %v", err)
		}
		within(t, "the end of the connection", func() {
			for err := error(nil); err == nil; {
				_, err = conn.Write([]byte("x"))
			}
		})
	})
	t.Run("a service that says nothing is let go in time after the guest's end, and not before", func(t *testing.T) {
		b := bounds
		b.stall = 20 * time.Millisecond
		service, dial := far(t, b)
		conn := dial()
		held := take(t, service)
		for _, piece := range []string{"a", "b"} {
			_, err := io.WriteString(held, piece)
			must(t, err)
			if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
				t.Fatalf("while the guest has not ended, %q does not come: %v", piece, err)
			}
			time.Sleep(5 * b.stall)
		}
		must(t, conn.CloseWrite())
		if !shut(conn) {
			t.Error("the guest's connection stays")
		}
		_, _ = io.Copy(io.Discard, held)
	})
	t.Run("a service may take longer than that for a whole answer after the guest's end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := guestBounds{stall: time.Minute, rest: time.Minute}
			conn, guest := duplex()
			held, service := duplex()
			go join(t.Context(), guest, service, b)
			must(t, conn.CloseWrite())
			_, _ = io.Copy(io.Discard, held) // until the end has come
			var said sync.WaitGroup
			defer said.Wait()
			said.Go(func() {
				defer held.Close()
				for _, piece := range []string{"w", "h", "o", "le"} {
					time.Sleep(b.stall - 1)
					_, _ = io.WriteString(held, piece)
				}
			})
			if got, err := io.ReadAll(conn); string(got) != "whole" || err != nil {
				t.Errorf("%q, %v", got, err)
			}
		})
	})
	t.Run("one past the bound is closed", func(t *testing.T) {
		b := bounds
		b.conns = 1
		service, dial := far(t, b)
		dial()
		take(t, service)
		if !shut(dial()) {
			t.Error("a second is open")
		}
	})
	t.Run("a failure to take one is not the end", func(t *testing.T) {
		service, err := net.Listen("tcp", "127.0.0.1:0")
		must(t, err)
		defer service.Close()
		dial := guestEnd(t, bounds, func(ctx context.Context, l net.Listener) {
			pass(ctx, &failsOnce{Listener: l}, service.Addr().String(), bounds)
		})
		dial()
		take(t, service)
	})
}

// failsOnce is a listener whose first Accept fails, as it does where the process has no descriptor left.
type failsOnce struct {
	net.Listener
	failed bool
}

func (l *failsOnce) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		return nil, errors.New("no descriptors")
	}
	return l.Listener.Accept()
}
