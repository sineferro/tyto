// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
)

// seen is one request as the scripted controller received it, body read in full.
type seen struct {
	method, path, query string
	header              []wire.Header
	body                string
}

// scripted answers every request with the same answer and records what it was asked.
type scripted struct {
	controllertest.Idle
	answer controller.Answer
	mu     sync.Mutex
	asked  []seen
}

func (s *scripted) Do(_ context.Context, r *controller.Request) controller.Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, seen{r.Method, r.Path, r.RawQuery, r.Header, string(r.Body)})
	return s.answer
}

func (s *scripted) requests() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seen(nil), s.asked...)
}

// recorded is a listener that notes when it is closed and, while it has errors queued, fails Accept with them;
// a nil in the queue is one real Accept.
type recorded struct {
	net.Listener
	mu     sync.Mutex
	errs   []error
	closed chan struct{}
	once   sync.Once
}

func listening(t *testing.T, errs ...error) *recorded {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	return &recorded{Listener: ln, errs: errs, closed: make(chan struct{})}
}

func (r *recorded) Accept() (net.Conn, error) {
	r.mu.Lock()
	if len(r.errs) > 0 {
		err := r.errs[0]
		r.errs = r.errs[1:]
		r.mu.Unlock()
		if err == nil {
			return r.Listener.Accept()
		}
		return nil, err
	}
	r.mu.Unlock()
	return r.Listener.Accept()
}

func (r *recorded) Close() error {
	r.once.Do(func() { close(r.closed) })
	return r.Listener.Close()
}

func (r *recorded) wasClosed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

// startedWith runs serve on ln until the test ends, and checks it returned nil.
func startedWith(t *testing.T, c Controller, ln net.Listener, clk clock.Clock, lim Limits) string {
	t.Helper()
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, ln, cert, c, nil, nil, clk, lim, func() { t.Error("a connection's answer panicked") })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v after its context ended, want nil", err)
		}
	})
	return ln.Addr().String()
}

// serving runs the exported Serve on ln with lim until the test ends, and checks it returned nil.
func serving(t *testing.T, ln net.Listener, c Controller, lim Limits) string {
	t.Helper()
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln, cert, c, nil, nil, lim, func() {}) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v after its context ended, want nil", err)
		}
	})
	return ln.Addr().String()
}

// started serves c with the shipped limits.
func started(t *testing.T, c Controller) string {
	t.Helper()
	return startedWith(t, c, listening(t), clock.NewDriven(epoch), defaults)
}

func tlsDial(t *testing.T, addr string) *tls.Conn {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// send writes raw to w, failing the test at once when it cannot.
func send(t *testing.T, w io.Writer, raw string) {
	t.Helper()
	if _, err := io.WriteString(w, raw); err != nil {
		t.Fatal(err)
	}
}

// readAnswer reads one response: its head's lines as sent, and its Content-Length body.
func readAnswer(t *testing.T, br *bufio.Reader) (head []string, body string) {
	t.Helper()
	length := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading a response head: %v after %q", err, head)
		}
		line = strings.TrimSuffix(line, "\r\n")
		if line == "" {
			break
		}
		head = append(head, line)
		if name, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				t.Fatalf("Content-Length line %q", line)
			}
		}
	}
	if length < 0 {
		t.Fatalf("response %q has no Content-Length", head)
	}
	b := make([]byte, length)
	if _, err := io.ReadFull(br, b); err != nil {
		t.Fatalf("reading a %d-byte body: %v", length, err)
	}
	return head, string(b)
}

// closedUnanswered fails unless the server closes the connection without writing a byte.
func closedUnanswered(t *testing.T, r io.Reader, what string) {
	t.Helper()
	b, err := io.ReadAll(r)
	if len(b) != 0 || err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) &&
		!strings.Contains(err.Error(), "connection reset") {
		t.Errorf("%s: read %q, %v; want the connection closed with nothing written", what, b, err)
	}
}

// watching is a listener that hands each connection it accepts to conns, wrapped, while conns has room.
type watching struct {
	net.Listener
	conns chan *watched
}

func watchingOn(t *testing.T) *watching {
	t.Helper()
	return &watching{Listener: listening(t), conns: make(chan *watched, 64)}
}

func (l *watching) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	w := &watched{Conn: c, closed: make(chan struct{}), progress: make(chan struct{}, 1)}
	select {
	case l.conns <- w:
	default:
	}
	return w, nil
}

// watched is the server's end of a connection. It notes the bytes read through it, a write made while open after one
// failed, and when it is closed.
type watched struct {
	net.Conn
	read     atomic.Int64
	progress chan struct{}
	failed   atomic.Bool
	late     atomic.Bool
	once     sync.Once
	closed   chan struct{}
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	w.read.Add(int64(n))
	select {
	case w.progress <- struct{}{}:
	default:
	}
	return n, err
}

func (w *watched) Write(p []byte) (int, error) {
	if w.failed.Load() {
		select {
		case <-w.closed:
		default:
			w.late.Store(true)
		}
	}
	n, err := w.Conn.Write(p)
	if err != nil {
		w.failed.Store(true)
	}
	return n, err
}

func (w *watched) Close() error {
	w.once.Do(func() { close(w.closed) })
	return w.Conn.Close()
}

// dialed is a client connection that counts the bytes it sends, with the server's end of it.
type dialed struct {
	net.Conn
	sent   atomic.Int64
	server *watched
}

func (d *dialed) Write(p []byte) (int, error) {
	n, err := d.Conn.Write(p)
	d.sent.Add(int64(n))
	return n, err
}

// dialWatched connects to ln, closing the connection when the test ends.
func dialWatched(t *testing.T, ln *watching) *dialed {
	t.Helper()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	for w := range ln.conns {
		if w.RemoteAddr().String() == c.LocalAddr().String() {
			return &dialed{Conn: c, server: w}
		}
	}
	t.Fatal("the listener's connections ended")
	return nil
}

// secure is a TLS client over d, its handshake made by its first write.
func (d *dialed) secure(t *testing.T) *tls.Conn {
	t.Helper()
	c := tls.Client(d, &tls.Config{InsecureSkipVerify: true})
	t.Cleanup(func() { c.Close() })
	return c
}

// took writes data to w, which sends through d, and reports whether the server read everything d had sent before it
// closed the connection.
func (d *dialed) took(w io.Writer, data string) bool {
	if _, err := io.WriteString(w, data); err != nil {
		return false
	}
	for d.server.read.Load() < d.sent.Load() {
		select {
		case <-d.server.progress:
		case <-d.server.closed:
			return d.server.read.Load() >= d.sent.Load()
		}
	}
	return true
}

// untilTaken runs try, which makes its own server, until it reports that the server took what each of its clients
// sent. A short guard runs on wall time from the accept, so on a loaded machine it can run out in the handshake, before
// a request the test needs is read; such an attempt proves nothing.
func untilTaken(t *testing.T, try func() bool) {
	t.Helper()
	for range 100 {
		if try() {
			return
		}
	}
	t.Fatal("the guard cut every attempt before a client's bytes were read")
}
