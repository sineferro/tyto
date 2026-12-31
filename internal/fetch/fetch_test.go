// SPDX-License-Identifier: BSD-3-Clause

package fetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/testing/testkit"
)

const failsafe = 30 * time.Second

var epoch = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func parse(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func serving(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func body(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, text) }
}

// basic is a fetch of both schemes with room for a small image.
func basic() *Fetch {
	return &Fetch{Schemes: []string{"http", "https"}, Max: 1 << 10, Total: time.Minute}
}

// writes is a writer that tells of each write, for a test that waits on what the fetch has taken.
type writes struct {
	bytes.Buffer
	wrote chan int
}

func (w *writes) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	select {
	case w.wrote <- n:
	default:
	}
	return n, err
}

func newWrites() *writes { return &writes{wrote: make(chan int, 64)} }

// run is a fetch in progress, whose result is waited for.
type run struct {
	n    int64
	err  error
	done chan struct{}
}

func start(f *Fetch, ctx context.Context, u string, w io.Writer, t *testing.T) *run {
	r := &run{done: make(chan struct{})}
	url := parse(t, u)
	go func() {
		defer close(r.done)
		r.n, r.err = f.Get(ctx, url, w)
	}()
	return r
}

func (r *run) wait(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(failsafe):
		t.Fatal("the fetch did not end")
	}
}

func TestGet(t *testing.T) {
	t.Run("an image is written whole and its size told", func(t *testing.T) {
		srv := serving(t, body("an image"))
		var got bytes.Buffer
		n, err := basic().Get(t.Context(), parse(t, srv.URL), &got)
		if err != nil || n != 8 || got.String() != "an image" {
			t.Errorf("Get = %d %v, wrote %q", n, err, got.String())
		}
	})
	t.Run("a certificate is not checked", func(t *testing.T) {
		srv := httptest.NewTLSServer(body("secure"))
		t.Cleanup(srv.Close)
		var got bytes.Buffer
		if _, err := basic().Get(t.Context(), parse(t, srv.URL), &got); err != nil || got.String() != "secure" {
			t.Errorf("Get = %v, wrote %q", err, got.String())
		}
	})
	t.Run("a chunked body is whole", func(t *testing.T) {
		srv := serving(t, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "first ")
			w.(http.Flusher).Flush()
			io.WriteString(w, "second")
		})
		var got bytes.Buffer
		if _, err := basic().Get(t.Context(), parse(t, srv.URL), &got); err != nil || got.String() != "first second" {
			t.Errorf("Get = %v, wrote %q", err, got.String())
		}
	})
	t.Run("only a scheme listed is served, as asked or redirected to", func(t *testing.T) {
		srv := serving(t, body("x"))
		f := basic()
		f.Schemes = []string{"https"}
		for _, u := range []string{srv.URL, "ftp://192.0.2.1/x", "file:///etc/hostname"} {
			if _, err := f.Get(t.Context(), parse(t, u), io.Discard); !errors.Is(err, ErrScheme) {
				t.Errorf("Get(%q) = %v, want ErrScheme", u, err)
			}
		}
		tls := httptest.NewTLSServer(http.RedirectHandler(srv.URL, http.StatusFound))
		t.Cleanup(tls.Close)
		if _, err := f.Get(t.Context(), parse(t, tls.URL), io.Discard); !errors.Is(err, ErrScheme) {
			t.Errorf("a redirect to a scheme not listed = %v, want ErrScheme", err)
		}
	})
	t.Run("an address with a login, or none, is refused and nothing is sent", func(t *testing.T) {
		var asked atomic.Int32
		srv := serving(t, func(http.ResponseWriter, *http.Request) { asked.Add(1) })
		with := parse(t, srv.URL)
		with.User = url.UserPassword("user", "secret")
		for _, u := range []*url.URL{with, parse(t, "http:///image")} {
			if _, err := basic().Get(t.Context(), u, io.Discard); !errors.Is(err, ErrAddress) {
				t.Errorf("Get(%s) = %v, want ErrAddress", u.Redacted(), err)
			}
		}
		if asked.Load() != 0 {
			t.Errorf("the server was asked %d times, want none", asked.Load())
		}
	})
	t.Run("a redirect to an address with a login is refused, and the address is not asked", func(t *testing.T) {
		var asked atomic.Int32
		srv := serving(t, func(w http.ResponseWriter, _ *http.Request) { asked.Add(1); io.WriteString(w, "x") })
		to := serving(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://user:secret@"+srv.Listener.Addr().String()+"/x", http.StatusFound)
		})
		if _, err := basic().Get(t.Context(), parse(t, to.URL), io.Discard); !errors.Is(err, ErrAddress) {
			t.Errorf("a redirect to an address with a login = %v, want ErrAddress", err)
		}
		if asked.Load() != 0 {
			t.Errorf("the address redirected to was asked %d times, want none", asked.Load())
		}
	})
	t.Run("nothing of the client is sent", func(t *testing.T) {
		got := make(chan *http.Request, 1)
		srv := serving(t, func(w http.ResponseWriter, r *http.Request) { got <- r; io.WriteString(w, "x") })
		if _, err := basic().Get(t.Context(), parse(t, srv.URL+"/a?b=c"), io.Discard); err != nil {
			t.Fatal(err)
		}
		r := <-got
		if r.Method != http.MethodGet || r.ContentLength > 0 || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Cookie") != "" || r.RequestURI != "/a?b=c" {
			t.Errorf("the request was %s %s with %d body bytes and headers %v", r.Method, r.RequestURI, r.ContentLength, r.Header)
		}
	})
	t.Run("redirects are followed three deep and no more", func(t *testing.T) {
		var srv *httptest.Server
		srv = serving(t, func(w http.ResponseWriter, r *http.Request) {
			depth := strings.Count(r.URL.Path, "r")
			if depth < 4 {
				http.Redirect(w, r, srv.URL+"/"+strings.Repeat("r", depth+1), http.StatusFound)
				return
			}
			io.WriteString(w, "arrived")
		})
		for _, c := range []struct {
			path string
			want error
		}{{"/r", nil}, {"/", ErrAnswer}} {
			var got bytes.Buffer
			_, err := basic().Get(t.Context(), parse(t, srv.URL+c.path), &got)
			if c.want == nil && (err != nil || got.String() != "arrived") || c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("Get(%s) = %v wrote %q, want %v", c.path, err, got.String(), c.want)
			}
		}
	})
	t.Run("an answer that is no image is a bad answer", func(t *testing.T) {
		for _, c := range []struct {
			what string
			h    http.HandlerFunc
		}{
			{"a status that is not 200", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 404) }},
			{"a status that is 206", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(206); io.WriteString(w, "x") }},
			{"a body that breaks off", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				io.WriteString(w, "short")
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}},
		} {
			srv := serving(t, c.h)
			if _, err := basic().Get(t.Context(), parse(t, srv.URL), io.Discard); !errors.Is(err, ErrAnswer) {
				t.Errorf("%s: Get = %v, want ErrAnswer", c.what, err)
			}
		}
	})
	t.Run("a whole body of no byte is an answer that says so, and one that breaks off before is not", func(t *testing.T) {
		for length, want := range map[string]bool{"0": true, "9": false} {
			srv := serving(t, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", length) })
			_, err := basic().Get(t.Context(), parse(t, srv.URL), io.Discard)
			if !errors.Is(err, ErrAnswer) || errors.Is(err, ErrEmpty) != want {
				t.Errorf("of %s bytes: Get = %v", length, err)
			}
		}
	})
	t.Run("a body framed by nothing but the close is a bad answer", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			buf := make([]byte, 4096)
			_, _ = c.Read(buf)
			io.WriteString(c, "HTTP/1.0 200 OK\r\n\r\nan image")
		}()
		if _, err := basic().Get(t.Context(), parse(t, "http://"+ln.Addr().String()), io.Discard); !errors.Is(err, ErrAnswer) {
			t.Errorf("Get = %v, want ErrAnswer", err)
		}
	})
	t.Run("an address that nothing answers at is not answered", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		if _, err := basic().Get(t.Context(), parse(t, "http://"+addr), io.Discard); !errors.Is(err, ErrAddress) {
			t.Errorf("Get = %v, want ErrAddress", err)
		}
	})
	t.Run("an image past the bound is too large, declared or not", func(t *testing.T) {
		big := strings.Repeat("x", 1<<10+1)
		for what, h := range map[string]http.HandlerFunc{
			"declared": body(big),
			"chunked": func(w http.ResponseWriter, _ *http.Request) {
				for range 3 {
					io.WriteString(w, big[:400])
					w.(http.Flusher).Flush()
				}
			},
		} {
			srv := serving(t, h)
			var got bytes.Buffer
			if _, err := basic().Get(t.Context(), parse(t, srv.URL), &got); !errors.Is(err, ErrTooLarge) {
				t.Errorf("%s: Get = %v, want ErrTooLarge", what, err)
			}
			if got.Len() > 1<<10+1 {
				t.Errorf("%s: %d bytes were written, past the bound", what, got.Len())
			}
		}
		srv := serving(t, body(big[:1<<10]))
		if _, err := basic().Get(t.Context(), parse(t, srv.URL), io.Discard); err != nil {
			t.Errorf("an image of exactly the bound = %v, want it taken", err)
		}
	})
	t.Run("a writer that fails ends the fetch with its own word", func(t *testing.T) {
		srv := serving(t, body("an image"))
		if _, err := basic().Get(t.Context(), parse(t, srv.URL), failing{}); !errors.Is(err, ErrWrite) {
			t.Errorf("Get = %v, want ErrWrite", err)
		}
	})
	t.Run("a context that ends as the last byte is written fails the fetch, whole as the body is", func(t *testing.T) {
		srv := serving(t, body("an image"))
		ctx, cancel := context.WithCancel(t.Context())
		w := &endsAt{n: len("an image"), cancel: cancel}
		if _, err := basic().Get(ctx, parse(t, srv.URL), w); !errors.Is(err, context.Canceled) {
			t.Errorf("Get = %v, want context.Canceled", err)
		}
	})
	t.Run("an error never quotes the address or the answer", func(t *testing.T) {
		srv := serving(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "secret-word", 500) })
		_, err := basic().Get(t.Context(), parse(t, srv.URL+"/private-path"), io.Discard)
		if err == nil || strings.Contains(err.Error(), "private-path") || strings.Contains(err.Error(), "secret-word") ||
			strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("the error is %v", err)
		}
	})
}

// endsAt is a writer that ends a context once it has taken n bytes.
type endsAt struct {
	n      int
	cancel context.CancelFunc
}

func (e *endsAt) Write(p []byte) (int, error) {
	if e.n -= len(p); e.n <= 0 {
		e.cancel()
	}
	return len(p), nil
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A transport takes no proxy from the environment, which net/http reads once a process, so that a test that sets it may come
// too late to see it read.
func TestTransport(t *testing.T) {
	f := &Fetch{Schemes: []string{"https"}, Total: 42 * time.Second}
	tr := f.transport()
	if tr.Proxy != nil || tr.TLSHandshakeTimeout != f.Total {
		t.Errorf("a fetch's transport takes a proxy (%v) or gives its handshake %v, want none and the total, %v",
			tr.Proxy != nil, tr.TLSHandshakeTimeout, f.Total)
	}
}

// A dial that a cancelled fetch began is ended with the fetch, though the server holds its handshake for as long as the
// transport would wait.
func TestDialEnds(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	accepted, closed := make(chan struct{}), make(chan struct{})
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		close(accepted)
		_, _ = io.Copy(io.Discard, c)
		close(closed)
	}()
	f := basic()
	f.Total = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	r := start(f, ctx, "https://"+l.Addr().String()+"/x", io.Discard, t)
	<-accepted
	cancel()
	r.wait(t)
	select {
	case <-closed:
	case <-time.After(failsafe):
		t.Fatal("the connection outlived the fetch")
	}
}

// stalling is a server that sends head bytes of its body at once, and then holds until the test lets it go.
func stalling(t *testing.T, head string) (srv *httptest.Server, sent, release chan struct{}) {
	t.Helper()
	sent, release = make(chan struct{}, 1), make(chan struct{})
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, head)
		w.(http.Flusher).Flush()
		sent <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv, sent, release
}

// toldClock is a driven clock that tells of each reading of its time.
type toldClock struct {
	*clock.Driven
	read chan<- struct{}
}

func (c toldClock) Now() time.Time {
	now := c.Driven.Now()
	select {
	case c.read <- struct{}{}:
	default:
	}
	return now
}

func TestStalls(t *testing.T) {
	driven := func() (*Fetch, *clock.Driven) {
		clk := clock.NewDriven(epoch)
		f := basic()
		f.Clock, f.Idle, f.Total = clk, 30*time.Second, 30*time.Minute
		return f, clk
	}
	armed := func(t *testing.T, clk *clock.Driven) {
		t.Helper()
		if err := clk.BlockUntil(2, failsafe); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a server that sends no byte for the idle bound has stalled", func(t *testing.T) {
		f, clk := driven()
		srv, sent, _ := stalling(t, "")
		w := newWrites()
		r := start(f, t.Context(), srv.URL, w, t)
		<-sent
		armed(t, clk)
		clk.Advance(30 * time.Second)
		// The head may reach the fetch as the clock moves, which makes it a byte of that moment and the bound run on from it:
		// the idle timer is then armed again beside the total's.
		if clk.Waiters() == 2 {
			clk.Advance(30 * time.Second)
		}
		r.wait(t)
		if !errors.Is(r.err, ErrStalled) {
			t.Errorf("Get = %v, want ErrStalled", r.err)
		}
	})
	t.Run("a server that never answers has stalled too", func(t *testing.T) {
		f, clk := driven()
		accepted := make(chan struct{}, 1)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- struct{}{}
				t.Cleanup(func() { c.Close() })
			}
		}()
		r := start(f, t.Context(), "http://"+ln.Addr().String(), io.Discard, t)
		<-accepted
		armed(t, clk)
		clk.Advance(30 * time.Second)
		r.wait(t)
		if !errors.Is(r.err, ErrStalled) {
			t.Errorf("Get = %v, want ErrStalled", r.err)
		}
	})
	t.Run("a byte restarts the idle bound", func(t *testing.T) {
		f, clk := driven()
		var srv *httptest.Server
		step := make(chan struct{})
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			for range 3 {
				io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				select {
				case <-step:
				case <-r.Context().Done():
					return
				}
			}
			<-r.Context().Done()
		}))
		t.Cleanup(func() { srv.Close() })
		w := newWrites()
		r := start(f, t.Context(), srv.URL, w, t)
		<-w.wrote
		armed(t, clk)
		for range 2 {
			clk.Advance(20 * time.Second)
			step <- struct{}{}
			<-w.wrote
		}
		select {
		case <-r.done:
			t.Fatalf("the fetch ended with %v after bytes came within the bound", r.err)
		default:
		}
		clk.Advance(30 * time.Second)
		r.wait(t)
		if !errors.Is(r.err, ErrStalled) || w.Len() != 3 {
			t.Errorf("Get = %v after %d bytes, want ErrStalled after 3", r.err, w.Len())
		}
	})
	t.Run("the head of an answer restarts the idle bound", func(t *testing.T) {
		f, clk := driven()
		read := make(chan struct{}, 8)
		f.Clock = toldClock{clk, read}
		asked, head, rest := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1")
			asked <- struct{}{}
			for _, step := range []chan struct{}{head, rest} {
				select {
				case <-step:
				case <-r.Context().Done():
					return
				}
				w.(http.Flusher).Flush()
			}
			io.WriteString(w, "x")
		}))
		t.Cleanup(srv.Close)
		r := start(f, t.Context(), srv.URL, io.Discard, t)
		<-asked
		armed(t, clk)
		<-read // the start's
		clk.Advance(20 * time.Second)
		close(head)
		select {
		case <-read:
		case <-time.After(failsafe):
			t.Fatal("the head was not timed")
		}
		clk.Advance(20 * time.Second)
		close(rest)
		if r.wait(t); r.err != nil {
			t.Errorf("Get = %v, want the image, whose head came 20 s before", r.err)
		}
	})
	t.Run("a server that sends on is cut off at the total", func(t *testing.T) {
		f, clk := driven()
		step := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			for {
				io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				select {
				case <-step:
				case <-r.Context().Done():
					return
				}
			}
		}))
		t.Cleanup(srv.Close)
		w := newWrites()
		r := start(f, t.Context(), srv.URL, w, t)
		<-w.wrote
		armed(t, clk)
	feed:
		for range 70 {
			clk.Advance(29 * time.Second)
			select {
			case step <- struct{}{}:
			case <-r.done:
				break feed
			}
			select {
			case <-w.wrote:
			case <-r.done:
				break feed
			}
		}
		r.wait(t)
		if !errors.Is(r.err, ErrStalled) {
			t.Errorf("Get = %v, want ErrStalled", r.err)
		}
	})
	t.Run("a context that ends ends the fetch at once, with its own error", func(t *testing.T) {
		f, clk := driven()
		srv, sent, _ := stalling(t, "x")
		ctx, cancel := context.WithCancel(t.Context())
		w := newWrites()
		r := start(f, ctx, srv.URL, w, t)
		<-sent
		<-w.wrote
		armed(t, clk)
		cancel()
		r.wait(t)
		if !errors.Is(r.err, context.Canceled) || errors.Is(r.err, ErrStalled) {
			t.Errorf("Get = %v, want context.Canceled", r.err)
		}
		if n := clk.Waiters(); n != 0 {
			t.Errorf("%d timers are left armed", n)
		}
	})
}

// A server that never answers has stalled at the idle bound, whatever the clock is advanced by while its timer is armed.
func TestIdleArmedAsTheClockMoves(t *testing.T) {
	const idle = 30 * time.Second
	// Not stalling's, whose head would count as progress where it came before the clock's second move.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(srv.Close)
	for _, during := range []time.Duration{idle, time.Second} {
		clk := clocktest.NewStepping(epoch)
		f := basic()
		f.Clock, f.Idle, f.Total = clk, idle, 0
		clk.Next(during)
		r := start(f, t.Context(), srv.URL, newWrites(), t)
		if during < idle {
			testkit.Must(t, clk.BlockUntil(1, failsafe))
			clk.Advance(idle - during)
		}
		r.wait(t)
		if !errors.Is(r.err, ErrStalled) {
			t.Errorf("advanced by %v as it was armed: Get = %v, want ErrStalled", during, r.err)
		}
	}
}
