// SPDX-License-Identifier: BSD-3-Clause

package httpstream

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const wantsUser = "GET /user HTTP/1.1\r\nHost: x\r\n\r\n"

// service is a handler as the package's callers have: a word, a file of dir, and posts that are read, whose bodies it keeps.
type service struct {
	http.ServeMux
	mu     sync.Mutex
	posted []string
}

func start(dir string) *service {
	s := &service{}
	s.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "u") })
	s.HandleFunc("GET /files/big", func(w http.ResponseWriter, r *http.Request) {
		f, err := os.Open(filepath.Join(dir, "big"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, f)
	})
	s.HandleFunc("GET /unended", func(w http.ResponseWriter, _ *http.Request) {
		for range 1 + maxHeld/1024 {
			_, _ = w.Write(make([]byte, 1024))
		}
	})
	s.HandleFunc("GET /cut", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		panic(http.ErrAbortHandler)
	})
	s.HandleFunc("GET /hinted", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusTeapot)
	})
	post := func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cut", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.posted = append(s.posted, string(b))
		s.mu.Unlock()
	}
	s.HandleFunc("POST /failed", post)
	s.HandleFunc("POST /finished", post)
	return s
}

// taken is the bodies of the posts that came whole.
func (s *service) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posted
}

// filled is a directory with a file big of n bytes.
func filled(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// guest is the far end of a stream that s serves; ended is closed once Serve has returned.
type guest struct {
	net.Conn
	t     *testing.T
	rd    *bufio.Reader
	ended chan struct{}
}

func dial(t *testing.T, s http.Handler) *guest {
	near, far := net.Pipe()
	g := &guest{Conn: far, t: t, rd: bufio.NewReader(far), ended: make(chan struct{})}
	go func() { Serve(t.Context(), near, s); close(g.ended) }()
	return g
}

func (g *guest) send(text string) {
	g.t.Helper()
	if _, err := io.WriteString(g, text); err != nil {
		g.t.Fatal(err)
	}
}

// hear reads the answer to a request of the method.
func (g *guest) hear(method string) (*http.Response, string) {
	g.t.Helper()
	r, err := http.ReadResponse(g.rd, &http.Request{Method: method})
	if err != nil {
		g.t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	if r.ContentLength < 0 {
		g.t.Errorf("an answer with no length: %v", r.Header)
	}
	return r, string(b)
}

func TestStream(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 1<<14)
	s := start(filled(t, big))
	synctest.Test(t, func(t *testing.T) {
		g := dial(t, s)
		for i, c := range []struct {
			method, path, more string
			code               int
			body               string
		}{
			{"GET", "/hinted", "\r\n", 418, ""},
			{"GET", "/files/big", "\r\n", 200, big},
			{"HEAD", "/files/big", "\r\n", 200, ""},
			{"GET", "/files/big", "Range: bytes=1-3\r\n\r\n", 206, "123"},
			{"HEAD", "/none", "\r\n", 404, ""},
			// No connection of the guest's ends the stream that carries them all.
			{"GET", "/user", "Connection: close\r\n\r\n", 200, "u"},
			{"GET", "/user", "Content-Length: 5\r\n\r\nabcde", 200, "u"},
			{"POST", "/failed", "Transfer-Encoding: chunked\r\n\r\n3\r\nwhy\r\n0\r\n\r\n", 200, ""},
			{"GET", "/user", "\r\n", 200, "u"},
		} {
			g.send(fmt.Sprintf("%s %s HTTP/1.1\r\nHost: x\r\n%s", c.method, c.path, c.more))
			if r, body := g.hear(c.method); r.StatusCode != c.code || body != c.body {
				t.Errorf("%d, %s %s: %d and %d bytes, want %d and %d", i, c.method, c.path, r.StatusCode, len(body),
					c.code, len(c.body))
			}
		}
		time.Sleep(time.Hour) // no bound runs between a guest's requests
		g.send(wantsUser)
		if _, body := g.hear("GET"); body != "u" {
			t.Errorf("after an hour: %q", body)
		}
		if got := s.taken(); !slices.Equal(got, []string{"why"}) {
			t.Errorf("posted %q", got)
		}
		g.Close()
		<-g.ended
	})
}

// After what is no request, or half of one, the guest's next is answered.
func TestStreamGoesOn(t *testing.T) {
	s := start("")
	for name, text := range map[string]string{
		"nonsense":       "\x16\x03\x01 what\r\n\r\n",
		"half a request": "GET /openst",
		"half a body":    "POST /finished HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\nhalf",
		"a long header":  "GET / HTTP/1.1\r\nHost: x\r\nA: " + strings.Repeat("a", 4*maxHeader) + "\r\n\r\n",
		"a long body": "POST /finished HTTP/1.1\r\nHost: x\r\nContent-Length: 99999999\r\n\r\n" +
			strings.Repeat("a", 2*maxBody),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := dial(t, s)
				go func() {
					_, _ = io.WriteString(g, text)
					time.Sleep(2 * requestTime)
					_, _ = io.WriteString(g, wantsUser)
				}()
				for {
					r, body := g.hear("GET")
					if r.StatusCode == 200 && body == "u" {
						break
					}
					if r.StatusCode != 400 {
						t.Fatalf("answered %d %q", r.StatusCode, body)
					}
				}
				if got := s.taken(); got != nil {
					t.Errorf("posted %q", got)
				}
				g.Close()
				<-g.ended
			})
		})
	}
}

// An answer that cannot be ended leaves the stream of no use to the next.
func TestStreamEnds(t *testing.T) {
	dir := filled(t, strings.Repeat("a", 1<<20))
	s := start(dir)
	t.Run("a guest that takes no more", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := dial(t, s)
			g.send("GET /files/big HTTP/1.1\r\nHost: x\r\n\r\n")
			if _, err := io.ReadFull(g, make([]byte, 1000)); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			<-g.ended
			if d := time.Since(began); d != answerTime {
				t.Errorf("held for %v", d)
			}
		})
	})
	t.Run("a guest that asks for something else", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := dial(t, s)
			g.send("GET /files/big HTTP/1.1\r\nHost: x\r\n\r\n")
			if _, err := io.CopyN(io.Discard, g, 1<<16); err != nil {
				t.Fatal(err)
			}
			g.send(wantsUser[:1])
			synctest.Wait()
			began := time.Now()
			if n, _ := io.Copy(io.Discard, g); n > 1<<17 || time.Since(began) != 0 {
				t.Errorf("%d bytes more, for %v", n, time.Since(began))
			}
			<-g.ended
		})
	})
	t.Run("a slow guest", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := dial(t, s)
			g.send("GET /files/big HTTP/1.1\r\nHost: x\r\n\r\n")
			for range 16 {
				time.Sleep(answerTime * 9 / 10)
				if _, err := io.CopyN(io.Discard, g, 1<<16); err != nil {
					t.Fatal(err)
				}
			}
			g.Close()
			<-g.ended
		})
	})
	for path, why := range map[string]string{"/unended": "an answer with no length and no end",
		"/cut": "an answer that is given up"} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := dial(t, s)
				g.send("GET " + path + " HTTP/1.1\r\nHost: x\r\n\r\n")
				if n, _ := io.Copy(io.Discard, g); n != 0 {
					t.Errorf("%d bytes of it came", n)
				}
				<-g.ended
			})
		})
	}
	t.Run("the caller, while a handler waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			near, far := net.Pipe()
			ctx, cancel := context.WithCancel(t.Context())
			ended := make(chan struct{})
			go func() {
				Serve(ctx, near, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
				close(ended)
			}()
			if _, err := io.WriteString(far, wantsUser); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			cancel()
			<-ended
		})
	})
	t.Run("a file that shrinks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := dial(t, s)
			g.send("GET /files/big HTTP/1.1\r\nHost: x\r\n\r\n")
			if _, err := io.ReadFull(g, make([]byte, 1000)); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(filepath.Join(dir, "big"), 1000); err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, g)
			<-g.ended
		})
	})
}

// FuzzServe holds what a guest may send to what a handler hears of it and what the guest is sent: whole posts, and answers one
// after the other.
func FuzzServe(f *testing.F) {
	for _, text := range []string{wantsUser, "POST /failed HTTP/1.1\r\nHost: x\r\nContent-Length: 6\r\n\r\na\n\x1b\xffb",
		"POST /finished HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n0\r\n\r\n" + wantsUser,
		"GET /files/../user HTTP/1.0\r\n\r\n", "HEAD /files/big HTTP/1.1\r\nHost: x\r\nRange: bytes=1-,0-0\r\n\r\n",
		"OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n", "\r\n\r\nGET", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"} {
		f.Add([]byte(text))
	}
	dir := f.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), []byte("0123456789"), 0o600); err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, sent []byte) {
		s := start(dir)
		var asked []string
		conn := &recorded{in: strings.NewReader(string(sent))}
		Serve(t.Context(), conn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.Method)
			s.ServeHTTP(w, r)
		}))
		if !conn.closed {
			t.Error("the stream was left open")
		}
		for _, b := range s.taken() {
			if len(b) > maxBody {
				t.Errorf("a post of %d bytes", len(b))
			}
		}
		out := bufio.NewReader(strings.NewReader(conn.out.String()))
		for i, method := range asked {
			r, err := http.ReadResponse(out, &http.Request{Method: method})
			if err == nil {
				_, err = io.Copy(io.Discard, r.Body)
			}
			if err != nil {
				t.Fatalf("answer %d of %d: %v", i, len(asked), err)
			}
		}
		if _, err := out.ReadByte(); err != io.EOF {
			t.Error("more was sent than the answers")
		}
	})
}

// recorded is a stream whose far end has sent all that it will.
type recorded struct {
	net.Conn
	in     *strings.Reader
	out    strings.Builder
	closed bool
}

func (c *recorded) Read(b []byte) (int, error)       { return c.in.Read(b) }
func (c *recorded) Write(b []byte) (int, error)      { return c.out.Write(b) }
func (c *recorded) Close() error                     { c.closed = true; return nil }
func (c *recorded) SetReadDeadline(time.Time) error  { return nil }
func (c *recorded) SetWriteDeadline(time.Time) error { return nil }
