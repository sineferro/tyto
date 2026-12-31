// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/view/fault"
)

const upload = "/up"

// streamer is a controller that takes the bodies of POSTs to upload as streams of at most limit bytes, and hands what
// it saw of each to read, which answers it; every other request is answered 200.
type streamer struct {
	controllertest.Idle
	limit int64
	read  func(*controller.Request) controller.Answer
	mu    sync.Mutex
	asked []controller.Request
	taken []step
}

func (s *streamer) Streams(method, path string) (int64, bool) {
	return s.limit, method == "POST" && path == upload
}

func (s *streamer) Do(_ context.Context, r *controller.Request) controller.Answer {
	s.mu.Lock()
	s.asked = append(s.asked, *r)
	s.mu.Unlock()
	if r.Path == upload && s.read != nil {
		return s.read(r)
	}
	return controller.Answer{Status: 200, Body: []byte("ok")}
}

func (s *streamer) Taken(r *controller.Request, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taken = append(s.taken, step{"taken", r.Path, r.Fault, status})
}

func (s *streamer) Failure(_ string, status int) controller.Answer {
	return controller.Answer{Status: status}
}

func (s *streamer) requests() []controller.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// hashing reads the whole stream and answers 200 with the SHA-256 of what it held and its length.
func hashing(got chan<- string) func(*controller.Request) controller.Answer {
	return func(r *controller.Request) controller.Answer {
		h := sha256.New()
		n, err := io.Copy(h, r.Stream)
		if err != nil || n != r.Length {
			got <- fmt.Sprintf("read %d of %d: %v", n, r.Length, err)
			return controller.Answer{Status: 500}
		}
		got <- fmt.Sprintf("%x", h.Sum(nil))
		return controller.Answer{Status: 200, Body: []byte("taken")}
	}
}

// served runs s on a fault-capable listener with lim and gives its address and fault table.
func served(t *testing.T, s *streamer, lim Limits) (addr string, fs *fault.Table) {
	t.Helper()
	return servedOn(t, s, listening(t), lim)
}

// servedOn is served on ln.
func servedOn(t *testing.T, s *streamer, ln net.Listener, lim Limits) (addr string, fs *fault.Table) {
	t.Helper()
	clk := clock.NewDriven(epoch)
	fs, err := fault.New(clk, []byte("seed"))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, ln, cert, s, fs, nil, lim, func() { t.Error("an answer panicked") })
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return ln.Addr().String(), fs
}

func postHead(length int64, h ...string) string {
	return "POST " + upload + " HTTP/1.1\r\nHost: x\r\nContent-Length: " + strconv.FormatInt(length, 10) + "\r\n" +
		strings.Join(h, "") + "\r\n"
}

// sendBody sends a head declaring n bytes, then the n bytes as a client that may be answered before it has sent them
// does: its writes may fail once the server has answered and closed.
func sendBody(t *testing.T, c io.Writer, n int) {
	t.Helper()
	send(t, c, postHead(int64(n)))
	go func() { _, _ = io.WriteString(c, strings.Repeat("x", n)) }()
}

// halved is a connection that can end its own side alone, and notes how long it is read after that.
type halved struct {
	net.Conn
	left time.Duration
}

func (*halved) CloseWrite() error { return nil }

func (h *halved) SetReadDeadline(at time.Time) error {
	h.left = time.Until(at)
	return h.Conn.SetReadDeadline(at)
}

// A client that goes on sending holds its place for a second after its last answer, or for the guard where that is shorter.
func TestLinger(t *testing.T) {
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	for guard, most := range map[time.Duration]time.Duration{time.Hour: time.Second, time.Millisecond: time.Millisecond} {
		near, far := net.Pipe()
		raw := &halved{Conn: near}
		cn := &connection{raw: raw, conn: tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}}), guard: guard}
		go func() {
			defer far.Close()
			_, _ = io.Copy(io.Discard, tls.Client(far, &tls.Config{InsecureSkipVerify: true}))
		}()
		if err := cn.conn.Handshake(); err != nil {
			t.Fatal(err)
		}
		cn.end(nil, true)
		if raw.left == 0 || raw.left > most {
			t.Errorf("with a guard of %s the connection is read for %s more, want %s at most", guard, raw.left, most)
		}
		near.Close()
	}
}

func TestStreamedBodies(t *testing.T) {
	const limit = 4 << 20
	t.Run("T-MODEL-345", func(t *testing.T) {
		t.Run("a body past the buffering cap and within the limit is streamed whole, never buffered", func(t *testing.T) {
			got := make(chan string, 1)
			s := &streamer{limit: limit, read: hashing(got)}
			addr, _ := served(t, s, defaults)
			c := tlsDial(t, addr)
			body := strings.Repeat("0123456789abcdef", 3<<16) // 3 MiB
			send(t, c, postHead(int64(len(body)))+body)
			br := bufio.NewReader(c)
			if head, b := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" || b != "taken" {
				t.Fatalf("answered %q %q, want 200 taken", head, b)
			}
			if want := fmt.Sprintf("%x", sha256.Sum256([]byte(body))); <-got != want {
				t.Error("the controller hashed other bytes than the client sent")
			}
			r := s.requests()[0]
			if r.Body != nil || r.Write != nil || r.Unread || r.Length != int64(len(body)) {
				t.Errorf("the controller got %+v, want a stream of %d bytes, no buffered body, no write, not unread", r,
					len(body))
			}
			// The connection is whole after a body read to its end: the next request is framed where this one ended.
			send(t, c, "GET /next HTTP/1.1\r\nHost: x\r\n\r\n")
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("the request after a streamed body was answered %q, want 200", head)
			}
		})
		t.Run("a declared length over the limit is refused unread, and the connection closes", func(t *testing.T) {
			s := &streamer{limit: limit}
			addr, _ := served(t, s, defaults)
			c := tlsDial(t, addr)
			br := bufio.NewReader(c)
			send(t, c, postHead(limit+1))
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Fatalf("answered %q, want the controller's answer", head)
			}
			closedUnanswered(t, br, "the connection after an image over the limit")
			if r := s.requests(); len(r) != 1 || !r[0].Unread || r[0].Stream != nil || r[0].Body != nil {
				t.Errorf("the controller got %+v, want one request flagged unread with no stream", r)
			}
		})
		t.Run("a body past the buffering cap on a path the controller does not stream stays refused", func(t *testing.T) {
			s := &streamer{limit: limit}
			addr, _ := served(t, s, defaults)
			c := tlsDial(t, addr)
			send(t, c, "POST /other HTTP/1.1\r\nHost: x\r\nContent-Length: "+strconv.Itoa(maxBody+1)+"\r\n\r\n")
			readAnswer(t, bufio.NewReader(c))
			if r := s.requests(); len(r) != 1 || !r[0].Unread || r[0].Stream != nil {
				t.Errorf("the controller got %+v, want one request flagged unread", r)
			}
		})
		t.Run("an upload of no declared length is answered 411 unread, and the connection closes", func(t *testing.T) {
			for name, head := range map[string]string{
				"chunked":           "Transfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n",
				"no Content-Length": "Content-Type: application/octet-stream\r\n\r\nhello",
			} {
				s := &streamer{limit: limit}
				addr, _ := served(t, s, defaults)
				c := tlsDial(t, addr)
				br := bufio.NewReader(c)
				send(t, c, "POST "+upload+" HTTP/1.1\r\nHost: x\r\n"+head)
				if h, b := readAnswer(t, br); statusLine(h) != "HTTP/1.1 411 Length Required" || b != "" {
					t.Errorf("%s: answered %q %q, want a bare 411", name, h, b)
				}
				closedUnanswered(t, br, "the connection after an upload of no declared length")
				if r := s.requests(); len(r) != 0 {
					t.Errorf("%s: the controller got %+v, want nothing", name, r)
				}
			}
		})
		t.Run("a chunked write to a path that is not streamed is answered 411 too, and the connection ends", func(t *testing.T) {
			s := &streamer{limit: limit}
			addr, _ := served(t, s, defaults)
			for _, method := range []string{"PATCH", "PUT", "POST", "DELETE"} {
				c := tlsDial(t, addr)
				br := bufio.NewReader(c)
				send(t, c, method+" /other HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n")
				if h, b := readAnswer(t, br); statusLine(h) != "HTTP/1.1 411 Length Required" || b != "" ||
					!slices.Contains(h, "Connection: close") {
					t.Errorf("%s: answered %q %q, want a bare 411 that closes", method, h, b)
				}
				closedUnanswered(t, br, "the connection after a chunked "+method)
			}
			if r := s.requests(); len(r) != 0 {
				t.Errorf("the controller got %+v, want nothing", r)
			}
		})
		t.Run("a write of no body needs no length off the upload path", func(t *testing.T) {
			s := &streamer{limit: limit}
			addr, _ := served(t, s, defaults)
			c := tlsDial(t, addr)
			send(t, c, "DELETE /other HTTP/1.1\r\nHost: x\r\n\r\n")
			if h, _ := readAnswer(t, bufio.NewReader(c)); statusLine(h) != "HTTP/1.1 200 OK" {
				t.Errorf("answered %q, want the controller's answer", h)
			}
		})
		t.Run("what else cannot be framed is closed unanswered", func(t *testing.T) {
			for name, text := range map[string]string{
				"a chunked read":     "GET /other HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
				"a length of no use": "PATCH /other HTTP/1.1\r\nHost: x\r\nContent-Length: five\r\n\r\nhello",
			} {
				addr, _ := served(t, &streamer{limit: limit}, defaults)
				c := tlsDial(t, addr)
				send(t, c, text)
				closedUnanswered(t, c, name)
			}
		})
		t.Run("an upload that declares no bytes is handed over, an empty stream", func(t *testing.T) {
			got := make(chan string, 1)
			s := &streamer{limit: limit, read: hashing(got)}
			addr, _ := served(t, s, defaults)
			c := tlsDial(t, addr)
			send(t, c, postHead(0))
			if h, _ := readAnswer(t, bufio.NewReader(c)); statusLine(h) != "HTTP/1.1 200 OK" {
				t.Errorf("answered %q, want the controller's answer", h)
			}
			if r := s.requests(); len(r) != 1 || r[0].Stream == nil || r[0].Length != 0 {
				t.Errorf("the controller got %+v, want one empty stream", r)
			}
		})
	})

	t.Run("a body the controller leaves unread closes the connection after the answer", func(t *testing.T) {
		s := &streamer{limit: limit, read: func(*controller.Request) controller.Answer {
			return controller.Answer{Status: 401, Body: []byte("no")}
		}}
		addr, _ := served(t, s, defaults)
		c := tlsDial(t, addr)
		br := bufio.NewReader(c)
		sendBody(t, c, 64<<10)
		if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 401 Unauthorized" {
			t.Fatalf("answered %q, want 401", head)
		}
		closedUnanswered(t, br, "the connection after a body left unread")
	})

	t.Run("a client that sends its whole body before it reads still gets the answer to a body left unread",
		func(t *testing.T) {
			const size = 5 << 20
			s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
				if r.Unread {
					return controller.Answer{Status: 413}
				}
				_, _ = io.CopyN(io.Discard, r.Stream, 16)
				return controller.Answer{Status: 401, Header: []wire.Header{{Name: "connection", Value: "keep-alive"}},
					Body: []byte("no")}
			}}
			addr, _ := served(t, s, defaults)
			for _, tt := range []struct{ name, head, want string }{
				{"over the limit of a stream", postHead(size), "HTTP/1.1 413 Request Entity Too Large"},
				{"over the limit of a buffered body", strings.Replace(postHead(size), upload, "/other", 1), "HTTP/1.1 200 OK"},
				{"read in part", postHead(limit), "HTTP/1.1 401 Unauthorized"},
				{"of no declared length", "POST " + upload + " HTTP/1.1\r\nHost: x\r\n\r\n", "HTTP/1.1 411 Length Required"},
			} {
				c := tlsDial(t, addr)
				send(t, c, tt.head)
				if _, err := io.WriteString(c, strings.Repeat("x", limit)); err != nil {
					t.Errorf("%s: the body was cut off: %v", tt.name, err)
					continue
				}
				br := bufio.NewReader(c)
				head, _ := readAnswer(t, br)
				closes := slices.Contains(head, "Connection: close")
				if statusLine(head) != tt.want || !closes || slices.Contains(head, "connection: keep-alive") {
					t.Errorf("%s: answered %q, want %s and that the connection closes", tt.name, head, tt.want)
				}
				closedUnanswered(t, br, "the connection after a body "+tt.name)
			}
		})

	t.Run("a client that goes on sending after an answer to a body left unread does not keep its connection",
		func(t *testing.T) {
			addr, _ := served(t, &streamer{limit: limit}, Limits{Conns: 1, Guard: 50 * time.Millisecond})
			c := tlsDial(t, addr)
			send(t, c, postHead(limit+1))
			readAnswer(t, bufio.NewReader(c))
			for cut := false; !cut; {
				_, err := io.WriteString(c, "x")
				cut = err != nil
			}
			next := tlsDial(t, addr)
			send(t, next, "GET /next HTTP/1.1\r\nHost: x\r\n\r\n")
			if head, _ := readAnswer(t, bufio.NewReader(next)); statusLine(head) != "HTTP/1.1 200 OK" {
				t.Errorf("the next connection is answered %q, want 200", head)
			}
		})

	t.Run("an unread body that is itself a request is never answered as one", func(t *testing.T) {
		s := &streamer{limit: limit, read: func(*controller.Request) controller.Answer {
			return controller.Answer{Status: 401, Body: []byte("no")}
		}}
		addr, _ := served(t, s, defaults)
		c := tlsDial(t, addr)
		br := bufio.NewReader(c)
		inner := "GET " + upload + " HTTP/1.1\r\nHost: x\r\n\r\n"
		send(t, c, postHead(int64(len(inner)))+inner)
		readAnswer(t, br)
		closedUnanswered(t, br, "the connection after an unread body that holds a request")
		if r := s.requests(); len(r) != 1 {
			t.Errorf("the controller was asked %d times, want once: the body is not a request", len(r))
		}
	})

	t.Run("a body the controller reads in part closes the connection, one read whole does not", func(t *testing.T) {
		s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
			_, _ = io.CopyN(io.Discard, r.Stream, 10)
			return controller.Answer{Status: 200, Body: []byte("part")}
		}}
		addr, _ := served(t, s, defaults)
		c := tlsDial(t, addr)
		br := bufio.NewReader(c)
		send(t, c, postHead(1000)+strings.Repeat("x", 1000))
		readAnswer(t, br)
		closedUnanswered(t, br, "the connection after a body read in part")
	})

	t.Run("what the controller waits on once it has read a body ends when its client goes, and only then", func(t *testing.T) {
		for _, length := range []int{10, 0} {
			for _, goes := range []bool{true, false} {
				ctl := &drainer{read: make(chan struct{}), release: make(chan struct{}), ended: make(chan bool, 1)}
				c := tlsDial(t, started(t, ctl))
				send(t, c, postHead(int64(length))+strings.Repeat("x", length))
				<-ctl.read
				if goes {
					c.Close()
				} else {
					close(ctl.release)
				}
				select {
				case ended := <-ctl.ended:
					if ended != goes {
						t.Errorf("%d bytes, client gone %v: the controller's wait ended by the client = %v", length, goes, ended)
					}
				case <-time.After(failsafe):
					t.Fatalf("%d bytes, client gone %v: the controller still waits", length, goes)
				}
			}
		}
	})

	t.Run("100 Continue is sent when the controller first reads, and not to a request it refuses unread", func(t *testing.T) {
		reading := make(chan struct{})
		s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
			for _, h := range r.Header {
				if strings.EqualFold(h.Name, "X-Refuse") {
					return controller.Answer{Status: 401}
				}
			}
			<-reading
			_, _ = io.Copy(io.Discard, r.Stream)
			return controller.Answer{Status: 200, Body: []byte("taken")}
		}}
		addr, _ := served(t, s, defaults)
		t.Run("asked and read", func(t *testing.T) {
			c := tlsDial(t, addr)
			br := bufio.NewReader(c)
			send(t, c, postHead(5, "Expect: 100-continue\r\n"))
			close(reading)
			line, err := br.ReadString('\n')
			if err != nil || line != "HTTP/1.1 100 Continue\r\n" {
				t.Fatalf("the first line the client read is %q, %v; want the 100 Continue it waits for", line, err)
			}
			if blank, _ := br.ReadString('\n'); blank != "\r\n" {
				t.Fatalf("the interim answer ends in %q, want a blank line", blank)
			}
			send(t, c, "hello")
			if head, b := readAnswer(t, br); statusLine(head) != "HTTP/1.1 200 OK" || b != "taken" {
				t.Errorf("answered %q %q, want 200 taken", head, b)
			}
		})
		t.Run("asked by a request that is not HTTP/1.1", func(t *testing.T) {
			c := tlsDial(t, addr)
			br := bufio.NewReader(c)
			send(t, c, strings.Replace(postHead(5, "Expect: 100-continue\r\n"), "HTTP/1.1", "HTTP/1.0", 1)+"hello")
			if line, err := br.ReadString('\n'); err != nil || strings.Contains(line, "100") {
				t.Errorf("the first line the client read is %q, %v; want no 100 Continue for an HTTP/1.0 request", line, err)
			}
		})
		t.Run("asked and refused unread", func(t *testing.T) {
			c := tlsDial(t, addr)
			br := bufio.NewReader(c)
			send(t, c, postHead(5, "Expect: 100-continue\r\n", "X-Refuse: 1\r\n"))
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 401 Unauthorized" {
				t.Errorf("the first answer is %q, want the 401 with no 100 before it", head)
			}
			closedUnanswered(t, br, "the connection after a refusal of an Expect request")
		})
	})

	t.Run("T-MODEL-346", func(t *testing.T) {
		t.Run("a client that stalls mid-body is cut at the guard", func(t *testing.T) {
			untilTaken(t, func() bool {
				failed := make(chan error, 1)
				s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
					_, err := io.Copy(io.Discard, r.Stream)
					failed <- err
					return controller.Answer{Unanswered: true}
				}}
				ln := watchingOn(t)
				servedOn(t, s, ln, Limits{Conns: defaults.Conns, Guard: 50 * time.Millisecond})
				d := dialWatched(t, ln)
				c := d.secure(t)
				if !d.took(c, postHead(1000)+strings.Repeat("x", 100)) {
					return false
				}
				var err error
				select {
				case err = <-failed:
				case <-time.After(failsafe):
					t.Fatal("the controller was never handed the stream")
				}
				var ne net.Error
				if !errors.As(err, &ne) || !ne.Timeout() {
					t.Errorf("the stalled body read ended with %v, want a timeout", err)
				}
				closedUnanswered(t, bufio.NewReader(c), "the connection of a client that stalled mid-body")
				return true
			})
		})
	})

	t.Run("an aborted stream ends its reads at once, and the connection closes unanswered", func(t *testing.T) {
		reading, failed := make(chan *controller.Request, 1), make(chan error, 1)
		s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
			reading <- r
			_, err := io.Copy(io.Discard, r.Stream)
			failed <- err
			return controller.Answer{Unanswered: true}
		}}
		addr, _ := served(t, s, Limits{Conns: defaults.Conns, Guard: time.Hour})
		c := tlsDial(t, addr)
		send(t, c, postHead(1000)+strings.Repeat("x", 10))
		r := <-reading
		if r.Abort == nil {
			t.Fatal("a streamed request carries no abort")
		}
		r.Abort()
		r.Abort() // a second abort is no different
		if err := <-failed; err == nil {
			t.Error("an aborted stream read on to its end, want it cut")
		}
		closedUnanswered(t, bufio.NewReader(c), "the connection of an aborted stream")
	})
	t.Run("a stream's time counts from its first read, not from when the request came", func(t *testing.T) {
		const guard = 200 * time.Millisecond
		late := make(chan struct{})
		s := &streamer{limit: limit, read: func(r *controller.Request) controller.Answer {
			time.Sleep(3 * guard) // the controller begins reading later than the whole body may take
			close(late)
			if _, err := io.Copy(io.Discard, r.Stream); err != nil {
				return controller.Answer{Status: 500}
			}
			return controller.Answer{Status: 200, Body: []byte("taken")}
		}}
		addr, _ := served(t, s, Limits{Conns: defaults.Conns, Guard: guard})
		c := tlsDial(t, addr)
		send(t, c, postHead(10))
		<-late
		send(t, c, strings.Repeat("x", 10))
		if h, b := readAnswer(t, bufio.NewReader(c)); statusLine(h) != "HTTP/1.1 200 OK" || b != "taken" {
			t.Errorf("answered %q %q, want the body read whole after a late first read", h, b)
		}
	})

	t.Run("T-MODEL-347", func(t *testing.T) {
		t.Run("a protocol fault on the upload path answers before the body is read", func(t *testing.T) {
			s := &streamer{limit: limit}
			addr, fs := served(t, s, defaults)
			fault := Fault{Kind: Status, Method: "POST", Path: upload, Rule: fault.Rule{Probability: 1}, Code: 503,
				Body: ErrorBody}
			if _, err := fs.Add(fault); err != nil {
				t.Fatal(err)
			}
			c := tlsDial(t, addr)
			br := bufio.NewReader(c)
			sendBody(t, c, 64<<10)
			if head, _ := readAnswer(t, br); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
				t.Fatalf("answered %q, want the fault's 503", head)
			}
			closedUnanswered(t, br, "the connection after a fault answered an unread upload")
			if r := s.requests(); len(r) != 0 {
				t.Errorf("the controller was asked %+v, want nothing: the fault took the request", r)
			}
			s.mu.Lock()
			got := slices.Clone(s.taken)
			s.mu.Unlock()
			if len(got) != 1 || got[0].status != 503 {
				t.Errorf("the controller was told %+v, want the fault taken as a 503", got)
			}
		})
	})
}

// drainer reads a streamed body whole and then waits, as a controller that fetches does, until it is released or its
// context ends, and says which.
type drainer struct {
	controllertest.Idle
	read, release chan struct{}
	ended         chan bool
}

func (d *drainer) Streams(method, path string) (int64, bool) {
	return 1 << 10, method == "POST" && path == upload
}

func (d *drainer) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if _, err := io.ReadAll(r.Stream); err != nil {
		return controller.Answer{Unanswered: true}
	}
	close(d.read)
	select {
	case <-ctx.Done():
		d.ended <- true
	case <-d.release:
		d.ended <- false
	}
	return controller.Answer{Status: 200}
}

// deadlined is a reader whose deadline the stream sets, as a socket's, noting each.
type deadlined struct {
	r     io.Reader
	set   []time.Time
	reads int
}

func (d *deadlined) Read(p []byte) (int, error) { d.reads++; return d.r.Read(p) }

func (d *deadlined) SetReadDeadline(t time.Time) error { d.set = append(d.set, t); return nil }

func TestStreamDeadlines(t *testing.T) {
	t.Run("the deadlines of a stream", func(t *testing.T) {
		testStreamDeadlines(t)
	})
}

func testStreamDeadlines(t *testing.T) {
	t.Run("each read renews the guard", func(t *testing.T) {
		const guard = time.Minute
		d := &deadlined{r: strings.NewReader(strings.Repeat("x", 100))}
		st := newStream(d, d, 100, guard, time.Hour, nil)
		buf := make([]byte, 10)
		for i := range 5 {
			before := time.Now()
			if _, err := st.Read(buf); err != nil {
				t.Fatal(err)
			}
			after := time.Now()
			got := d.set[len(d.set)-1]
			if len(d.set) != i+1 || got.Before(before.Add(guard)) || got.After(after.Add(guard)) {
				t.Fatalf("read %d set deadlines %v, want one renewed to a guard from now", i, d.set)
			}
		}
	})
	t.Run("no deadline passes the total the body may take", func(t *testing.T) {
		d := &deadlined{r: strings.NewReader(strings.Repeat("x", 100))}
		st := newStream(d, d, 100, time.Hour, time.Second, nil)
		before := time.Now()
		if _, err := st.Read(make([]byte, 10)); err != nil {
			t.Fatal(err)
		}
		if got := d.set[0]; got.After(before.Add(time.Second + time.Minute)) {
			t.Errorf("the deadline is %v, want none past the second the body may take", got.Sub(before))
		}
	})
	t.Run("a stream aborted reads nothing more, and no read renews its deadline", func(t *testing.T) {
		d := &deadlined{r: strings.NewReader(strings.Repeat("x", 100))}
		st := newStream(d, d, 100, time.Minute, time.Hour, nil)
		st.abort()
		if n, err := st.Read(make([]byte, 10)); n != 0 || err == nil {
			t.Errorf("a read after the abort gave %d bytes, %v; want none and an error", n, err)
		}
		if len(d.set) != 1 || !d.set[0].Before(time.Now()) || d.reads != 0 {
			t.Errorf("deadlines %v and %d reads after an abort, want the one past deadline and no read", d.set, d.reads)
		}
	})
	t.Run("a stream read to its end lifts its deadline and then says so, once", func(t *testing.T) {
		d := &deadlined{r: strings.NewReader(strings.Repeat("x", 100))}
		st := newStream(d, d, 40, time.Minute, time.Hour, nil)
		drained := 0
		st.drained = func() {
			if drained++; !d.set[len(d.set)-1].IsZero() {
				t.Errorf("the stream said it was read to its end under the deadline %v, want none", d.set[len(d.set)-1])
			}
		}
		buf := make([]byte, 10)
		for i := range 3 {
			if _, err := st.Read(buf); err != nil || drained != 0 {
				t.Fatalf("read %d: %v, and the stream said it was read to its end %d times", i, err, drained)
			}
		}
		if b, err := io.ReadAll(st); err != nil || len(b) != 10 || drained != 1 {
			t.Errorf("the rest read %d bytes, %v, and the stream said it was read to its end %d times, want 10 and once",
				len(b), err, drained)
		}
	})
	t.Run("a stream gives exactly its length and no more", func(t *testing.T) {
		d := &deadlined{r: strings.NewReader(strings.Repeat("x", 100))}
		st := newStream(d, d, 40, time.Minute, time.Hour, nil)
		b, err := io.ReadAll(st)
		if err != nil || len(b) != 40 || st.left != 0 {
			t.Errorf("read %d bytes, %v, %d left; want 40 and none left", len(b), err, st.left)
		}
	})
}

func TestBodyTime(t *testing.T) {
	t.Run("a body may take a second a mebibyte, and a guard", func(t *testing.T) {
		for _, c := range []struct {
			length int64
			want   time.Duration
		}{{0, time.Second}, {bodyRate - 1, time.Second}, {bodyRate, 2 * time.Second}, {10 * bodyRate, 11 * time.Second}} {
			if got := bodyTime(c.length, time.Second); got != c.want {
				t.Errorf("bodyTime(%d) = %v, want %v: a second a mebibyte, and a guard", c.length, got, c.want)
			}
		}
	})
}

func TestStreamKeepsMemoryFlat(t *testing.T) {
	t.Run("a body far over memory is hashed in flat memory", func(t *testing.T) {
		keepsMemoryFlat(t)
	})
}

func keepsMemoryFlat(t *testing.T) {
	size := int64(1 << 30)
	if testing.Short() {
		size = 128 << 20
	}
	const slack = 24 << 20
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	var (
		mu   sync.Mutex
		peak uint64
	)
	base := heap()
	s := &streamer{limit: 4 << 30, read: func(r *controller.Request) controller.Answer {
		buf := make([]byte, 32<<10)
		var n, next int64
		for {
			k, err := r.Stream.Read(buf)
			n += int64(k)
			if n >= next {
				h := heap()
				mu.Lock()
				peak = max(peak, h)
				mu.Unlock()
				next += 128 << 20
			}
			if err != nil {
				break
			}
		}
		return controller.Answer{Status: 200, Body: []byte(strconv.FormatInt(n, 10))}
	}}
	addr, _ := served(t, s, Limits{Conns: defaults.Conns, Guard: time.Minute})
	c := tlsDial(t, addr)
	br := bufio.NewReader(c)
	go func() {
		chunk := make([]byte, 1<<20)
		_, _ = io.WriteString(c, postHead(size))
		for sent := int64(0); sent < size; sent += int64(len(chunk)) {
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	if _, b := readAnswer(t, br); b != strconv.FormatInt(size, 10) {
		t.Fatalf("the controller read %s bytes, want %d", b, size)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak == 0 || peak > base+slack {
		t.Errorf("the live heap peaked at %d bytes over a base of %d for a %d byte image, want under %d over it",
			peak, base, size, slack)
	}
}

// FuzzStream holds a stream to its declared length: it gives exactly those bytes of the source, no byte past them, and a
// source that ends short is an unexpected end.
func FuzzStream(f *testing.F) {
	f.Add([]byte("hello world"), uint8(5), uint8(3))
	f.Add([]byte("hi"), uint8(9), uint8(1))
	f.Add([]byte{}, uint8(0), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, length, chunk uint8) {
		d := &deadlined{r: iotest.OneByteReader(bytes.NewReader(data))}
		st := newStream(d, d, int64(length), time.Minute, time.Hour, nil)
		got, err := io.ReadAll(&chunked{r: st, n: int(chunk) + 1})
		want := data[:min(len(data), int(length))]
		switch {
		case !bytes.Equal(got, want):
			t.Fatalf("read %q of a length %d over %q", got, length, data)
		case len(data) >= int(length) && (err != nil || st.left != 0):
			t.Fatalf("a whole stream ended %v with %d left", err, st.left)
		case len(data) < int(length) && !errors.Is(err, io.ErrUnexpectedEOF):
			t.Fatalf("a short source ended %v, want an unexpected end", err)
		}
	})
}

// chunked reads at most n bytes at a time.
type chunked struct {
	r io.Reader
	n int
}

func (c *chunked) Read(p []byte) (int, error) { return c.r.Read(p[:min(len(p), c.n)]) }

// A client that asks may hold back any body until it is told to go on, a login as well as an image.
func TestContinueBeforeABodyReadWhole(t *testing.T) {
	const head = "POST /redfish/v1/SessionService/Sessions HTTP/1.1\r\nHost: x\r\nExpect: 100-continue\r\nContent-Length: "
	t.Run("a body to come", func(t *testing.T) {
		ctl := &scripted{}
		c := tlsDial(t, started(t, ctl))
		br := bufio.NewReader(c)
		send(t, c, head+"5\r\n\r\n")
		line, err := br.ReadString('\n')
		if blank, _ := br.ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" || blank != "\r\n" {
			t.Fatalf("the client read %q %q, %v; want the 100 Continue it waits for", line, blank, err)
		}
		send(t, c, "hello")
		readAnswer(t, br)
		if r := ctl.requests(); len(r) != 1 || r[0].body != "hello" {
			t.Errorf("the controller was asked %+v, want one request with the body", r)
		}
	})
	t.Run("none, or one over the limit", func(t *testing.T) {
		for _, length := range []string{"0", strconv.Itoa(maxBody + 1)} {
			c := tlsDial(t, started(t, &scripted{}))
			send(t, c, head+length+"\r\n\r\n")
			if head, _ := readAnswer(t, bufio.NewReader(c)); strings.Contains(statusLine(head), " 100 ") {
				t.Errorf("a length of %s is told to go on: %q", length, head)
			}
		}
	})
}
