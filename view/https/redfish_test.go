// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/view/fault"
)

var epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

const failsafe = 10 * time.Second

// recordAlert is the type of a TLS alert record.
const recordAlert = 21

// recording is a connection that notes the type of each TLS record read through it.
type recording struct {
	net.Conn
	buf  []byte
	kind byte
}

func (r *recording) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.buf = append(r.buf, p[:n]...)
	for len(r.buf) >= 5 {
		size := 5 + int(r.buf[3])<<8 + int(r.buf[4])
		if len(r.buf) < size {
			break
		}
		r.kind, r.buf = r.buf[0], r.buf[size:]
	}
	return n, err
}

func (r *recording) last() byte { return r.kind }

func TestServe(t *testing.T) {
	answer := controller.Answer{
		Status: 200,
		Header: []wire.Header{
			{Name: "odata-version", Value: "4.0"}, {Name: "ETag", Value: `"1"`}, {Name: "ETag", Value: `"1"`},
			{Name: "content-length", Value: "999"}, {Name: "Transfer-Encoding", Value: "chunked"},
		},
		Body: []byte(`{"Id":"RootService"}`),
	}
	wantHead := []string{"HTTP/1.1 200 OK", "odata-version: 4.0", `ETag: "1"`, `ETag: "1"`, "content-length: 20"}

	t.Run("the answer is written as given, framed by its own length alone, where its head had a length", func(t *testing.T) {
		addr := started(t, &scripted{answer: answer})
		c := tlsDial(t, addr)
		send(t, c, "GET /redfish/v1 HTTP/1.1\r\nHost: x\r\n\r\n")
		head, body := readAnswer(t, bufio.NewReader(c))
		if !reflect.DeepEqual(head, wantHead) || body != string(answer.Body) {
			t.Errorf("response %q %q, want %q %q", head, body, wantHead, answer.Body)
		}
	})
	t.Run("a head with no length gets one at its end, and one with two keeps the first", func(t *testing.T) {
		for _, c := range []struct {
			header []wire.Header
			want   []string
		}{
			{[]wire.Header{{Name: "A", Value: "1"}}, []string{"HTTP/1.1 404 Not Found", "A: 1", "Content-Length: 2"}},
			{[]wire.Header{{Name: "Content-Length", Value: "1"}, {Name: "A", Value: "1"}, {Name: "Content-Length", Value: "7"}},
				[]string{"HTTP/1.1 404 Not Found", "Content-Length: 2", "A: 1"}},
		} {
			c2 := tlsDial(t, started(t, &scripted{answer: controller.Answer{Status: 404, Header: c.header, Body: []byte("no")}}))
			send(t, c2, "GET /x HTTP/1.1\r\n\r\n")
			if head, body := readAnswer(t, bufio.NewReader(c2)); !reflect.DeepEqual(head, c.want) || body != "no" {
				t.Errorf("head %q body %q, want %q and the body", head, body, c.want)
			}
		}
	})
	t.Run("an answer in parts is written whole, framed by its whole length, and is done once written", func(t *testing.T) {
		done := make(chan struct{}, 2)
		parted := controller.Answer{Status: 200, Header: []wire.Header{{Name: "Content-Length", Value: "1"}},
			Body: []byte("ab"), Parts: [][]byte{[]byte("cd"), nil, []byte("efg")}, Done: func() { done <- struct{}{} }}
		c := tlsDial(t, started(t, &scripted{answer: parted}))
		send(t, c, "GET /x HTTP/1.1\r\n\r\n")
		head, body := readAnswer(t, bufio.NewReader(c))
		if want := []string{"HTTP/1.1 200 OK", "Content-Length: 7"}; !reflect.DeepEqual(head, want) || body != "abcdefg" {
			t.Errorf("head %q body %q, want %q and abcdefg", head, body, want)
		}
		<-done
		if len(done) != 0 {
			t.Error("the answer was done twice")
		}
	})
	t.Run("an answer to a client already gone is done all the same", func(t *testing.T) {
		done := make(chan struct{}, 1)
		ctl := &held{scripted: scripted{answer: controller.Answer{Status: 200, Body: []byte("x"),
			Done: func() { done <- struct{}{} }}}, entered: make(chan struct{}), release: make(chan struct{})}
		c := tlsDial(t, started(t, ctl))
		send(t, c, "GET /x HTTP/1.1\r\n\r\n")
		<-ctl.entered
		c.Close()
		close(ctl.release)
		<-done
	})
	t.Run("what the controller waits on ends when its client goes, and only then", func(t *testing.T) {
		for _, goes := range []bool{true, false} {
			ctl := &waited{entered: make(chan struct{}), release: make(chan struct{}), ended: make(chan bool, 1)}
			c := tlsDial(t, started(t, ctl))
			send(t, c, "GET /x?$select=Id HTTP/1.1\r\n\r\n")
			<-ctl.entered
			if goes {
				c.Close()
			} else {
				close(ctl.release)
			}
			select {
			case ended := <-ctl.ended:
				if ended != goes {
					t.Errorf("client gone %v: the controller's wait ended by the client = %v", goes, ended)
				}
			case <-time.After(failsafe):
				t.Fatalf("client gone %v: the controller still waits", goes)
			}
		}
	})
	t.Run("the request reaches the controller as sent", func(t *testing.T) {
		ctl := &scripted{answer: answer}
		c := tlsDial(t, started(t, ctl))
		br := bufio.NewReader(c)
		for _, raw := range []string{
			"PATCH /redfish/v1/Systems/1?$expand=.($levels=1)&only HTTP/1.1\r\nX-Auth-Token: a\r\nx-case: B\r\n" +
				"Content-Length: 2\r\n\r\nhi",
			"GET /redfish/v1/ HTTP/1.1\r\nHost: x\r\n\r\n",
		} {
			send(t, c, raw)
			readAnswer(t, br)
		}
		want := []seen{
			{"PATCH", "/redfish/v1/Systems/1", "$expand=.($levels=1)&only",
				[]wire.Header{
					{Name: "X-Auth-Token", Value: "a", Raw: "X-Auth-Token: a"}, {Name: "x-case", Value: "B", Raw: "x-case: B"},
					{Name: "Content-Length", Value: "2", Raw: "Content-Length: 2"},
				}, "hi"},
			{"GET", "/redfish/v1/", "", []wire.Header{{Name: "Host", Value: "x", Raw: "Host: x"}}, ""},
		}
		if got := ctl.requests(); !reflect.DeepEqual(got, want) {
			t.Errorf("the controller saw %+v, want %+v", got, want)
		}
	})
	t.Run("requests on one connection are answered in turn until one asks to close", func(t *testing.T) {
		ctl := &scripted{answer: answer}
		c := tlsDial(t, started(t, ctl))
		br := bufio.NewReader(c)
		const three = "GET /a HTTP/1.1\r\n\r\nGET /b HTTP/1.1\r\n\r\nGET /c HTTP/1.1\r\nConnection: close\r\n\r\n"
		send(t, c, three)
		for range 3 {
			if head, _ := readAnswer(t, br); !reflect.DeepEqual(head, wantHead) {
				t.Errorf("head %q, want %q", head, wantHead)
			}
		}
		closedUnanswered(t, br, "after Connection: close")
		var paths []string
		for _, r := range ctl.requests() {
			paths = append(paths, r.path)
		}
		if !reflect.DeepEqual(paths, []string{"/a", "/b", "/c"}) {
			t.Errorf("the controller was asked for %q, want /a, /b and /c in order", paths)
		}
	})
	t.Run("a body up to the cap is delivered whole", func(t *testing.T) {
		ctl := &scripted{answer: answer}
		c := tlsDial(t, started(t, ctl))
		full := strings.Repeat("x", maxBody)
		send(t, c, "POST /a HTTP/1.1\r\nContent-Length: "+strconv.Itoa(maxBody)+"\r\n\r\n"+full)
		readAnswer(t, bufio.NewReader(c))
		if got := ctl.requests(); len(got) != 1 || got[0].body != full {
			t.Fatalf("the controller saw %d requests, want one with the %d-byte body", len(got), maxBody)
		}
	})
	t.Run("a malformed request closes the connection unanswered", func(t *testing.T) {
		ctl := &scripted{answer: answer}
		c := tlsDial(t, started(t, ctl))
		send(t, c, "GET /a HTTP/1.1\r\nno colon here\r\n\r\n")
		closedUnanswered(t, c, "a malformed head")
		if got := ctl.requests(); len(got) != 0 {
			t.Errorf("the controller saw %+v, want nothing", got)
		}
	})
	t.Run("ending the context closes an idle connection and Serve returns", func(t *testing.T) {
		cert, err := Certificate(epoch)
		if err != nil {
			t.Fatal(err)
		}
		ln := listening(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- Serve(ctx, ln, cert, &scripted{answer: answer}, nil, nil, Limits{}, func() {}) }()
		c := tlsDial(t, ln.Addr().String())
		send(t, c, "GET /a HTTP/1.1\r\n\r\n")
		br := bufio.NewReader(c)
		readAnswer(t, br)
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve = %v, want nil", err)
		}
		closedUnanswered(t, br, "an idle connection at shutdown")
		if !ln.wasClosed() {
			t.Errorf("the listener is still open after Serve returned")
		}
	})
	t.Run("a body the controller leaves unread is drained before the next request", func(t *testing.T) {
		ctl := &ignoring{scripted: scripted{answer: answer}}
		c := tlsDial(t, started(t, ctl))
		br := bufio.NewReader(c)
		const two = "POST /a HTTP/1.1\r\nContent-Length: 19\r\n\r\nGET /x HTTP/1.1\r\n\r\nGET /b HTTP/1.1\r\n\r\n"
		send(t, c, two)
		readAnswer(t, br)
		readAnswer(t, br)
		var paths []string
		for _, r := range ctl.requests() {
			paths = append(paths, r.path)
		}
		if !reflect.DeepEqual(paths, []string{"/a", "/b"}) {
			t.Errorf("the controller was asked for %q, want /a then /b: the first body is no request", paths)
		}
	})
	t.Run("an HTTP/1.0 request is answered, then the connection closes", func(t *testing.T) {
		c := tlsDial(t, started(t, &scripted{answer: answer}))
		br := bufio.NewReader(c)
		send(t, c, "GET /a HTTP/1.0\r\n\r\n")
		if head, _ := readAnswer(t, br); !reflect.DeepEqual(head, wantHead) {
			t.Errorf("head %q, want %q", head, wantHead)
		}
		closedUnanswered(t, br, "after an HTTP/1.0 answer")
	})
}

// ignoring is a controller that never reads the request body.
type ignoring struct{ scripted }

func (g *ignoring) Do(_ context.Context, r *controller.Request) controller.Answer {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, seen{method: r.Method, path: r.Path})
	return g.answer
}

// held is a controller whose answer waits until release is closed; entered is closed once it is asked.
type held struct {
	scripted
	entered, release chan struct{}
	once             sync.Once
}

func (h *held) Do(ctx context.Context, r *controller.Request) controller.Answer {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return h.scripted.Do(ctx, r)
}

// waited is a controller that waits for its release or its request's end, and tells which came.
type waited struct {
	controllertest.Idle
	entered, release chan struct{}
	ended            chan bool
}

func (w *waited) Do(ctx context.Context, _ *controller.Request) controller.Answer {
	close(w.entered)
	select {
	case <-ctx.Done():
		w.ended <- true
	case <-w.release:
		w.ended <- false
	}
	return controller.Answer{Status: 200}
}

// stalledAnswer serves the answer made with a done hook, on a fresh listener under lim, to a client that sends req and
// never reads, and returns once the answer is done, with the connection the server took and the listener's address.
func stalledAnswer(t *testing.T, lim Limits, req string, answer func(done func()) controller.Answer) (*watched, string) {
	t.Helper()
	var (
		w    *watched
		addr string
	)
	untilTaken(t, func() bool {
		stalled := make(chan struct{})
		ln := watchingOn(t)
		addr = startedWith(t, &scripted{answer: answer(func() { close(stalled) })}, ln, clock.NewDriven(epoch), lim)
		d := dialWatched(t, ln)
		if !d.took(d.secure(t), req) {
			return false
		}
		<-stalled
		w = d.server
		return true
	})
	return w, addr
}

func TestServeGuards(t *testing.T) {
	answer := controller.Answer{Status: 200, Body: []byte("ok")}
	short := Limits{Conns: defaults.Conns, Guard: 50 * time.Millisecond}
	t.Run("a client that stops reading an answer is cut off, and the answer is done", func(t *testing.T) {
		part := make([]byte, 64<<10)
		big := func(done func()) controller.Answer {
			parts := make([][]byte, 1024)
			for i := range parts {
				parts[i] = part
			}
			return controller.Answer{Status: 200, Parts: parts, Done: done}
		}
		stalledAnswer(t, short, "GET /x HTTP/1.1\r\n\r\n", big)
		// A client that keeps reading, under a guard it never stalls past, gets the answer whole.
		read := make(chan struct{})
		steady := Limits{Conns: defaults.Conns, Guard: 5 * time.Second}
		c2 := tlsDial(t, startedWith(t, &scripted{answer: big(func() { close(read) })}, listening(t), clock.NewDriven(epoch),
			steady))
		send(t, c2, "GET /x HTTP/1.1\r\n\r\n")
		if _, body := readAnswer(t, bufio.NewReader(c2)); len(body) != 1024*len(part) {
			t.Errorf("a steady client read %d bytes, want %d", len(body), 1024*len(part))
		}
		<-read
	})
	t.Run("a cut connection frees its slot without a close_notify to the peer that stopped reading", func(t *testing.T) {
		part := make([]byte, 64<<10)
		parts := make([][]byte, 1024)
		for i := range parts {
			parts[i] = part
		}
		// The second request declares a body past the limit, so its answer is written without reading one.
		for name, req := range map[string]string{
			"a request":                "GET /x HTTP/1.1\r\n\r\n",
			"a request over the limit": "POST /x HTTP/1.1\r\nContent-Length: 2097152\r\n\r\n",
		} {
			t.Run(name, func(t *testing.T) {
				cut := func(done func()) controller.Answer { return controller.Answer{Status: 200, Parts: parts, Done: done} }
				w, addr := stalledAnswer(t, Limits{Conns: 1, Guard: 50 * time.Millisecond}, req, cut)
				<-w.closed
				// A close_notify to a peer that is not reading waits out crypto/tls's own five second write
				// deadline, holding the slot. It is a write after the failed one, so none may come before the close.
				if w.late.Load() {
					t.Fatal("the connection was written to after its answer failed, before it was closed")
				}
				// The slot is freed just after the close; each refused attempt ends at once.
				for range 100000 {
					over, err := net.Dial("tcp", addr)
					if err != nil {
						t.Fatal(err)
					}
					err = tls.Client(over, &tls.Config{InsecureSkipVerify: true}).Handshake()
					over.Close()
					if err == nil {
						return
					}
					runtime.Gosched()
				}
				t.Fatal("the slot of a cut connection was never freed")
			})
		}
	})
	t.Run("a connection that ends normally is closed with a close_notify", func(t *testing.T) {
		raw, err := net.Dial("tcp", started(t, &scripted{answer: answer}))
		if err != nil {
			t.Fatal(err)
		}
		seen := &recording{Conn: raw}
		// TLS 1.2 keeps a record's type in the clear, so an alert can be told from data.
		c := tls.Client(seen, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12})
		defer c.Close()
		br := bufio.NewReader(c)
		send(t, c, "GET /a HTTP/1.1\r\nConnection: close\r\n\r\n")
		readAnswer(t, br)
		if err := c.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("after a closing answer the client read %v, want io.EOF", err)
		}
		if got := seen.last(); got != recordAlert {
			t.Errorf("the last record the server sent has type %d, want %d, a close_notify alert", got, recordAlert)
		}
	})
	t.Run("a client that stalls before or during the handshake or a head is cut off", func(t *testing.T) {
		untilTaken(t, func() bool {
			ln := watchingOn(t)
			startedWith(t, &scripted{answer: answer}, ln, clock.NewDriven(epoch), short)
			closedUnanswered(t, dialWatched(t, ln), "a client silent before its handshake")
			half := dialWatched(t, ln)
			if !half.took(half, "\x16\x03\x01") {
				return false
			}
			closedUnanswered(t, half, "a client stalled inside its handshake")
			partial := dialWatched(t, ln)
			pc := partial.secure(t)
			if !partial.took(pc, "GET /a HTTP/1.1\r\nHost: x\r\n") {
				return false
			}
			closedUnanswered(t, pc, "a client stalled inside a head")
			idle := dialWatched(t, ln)
			ic := idle.secure(t)
			if !idle.took(ic, "GET /a HTTP/1.1\r\n\r\n") {
				return false
			}
			br := bufio.NewReader(ic)
			readAnswer(t, br)
			closedUnanswered(t, br, "a client idle after its answer")
			return true
		})
	})
	t.Run("a client that stalls inside its body is cut off before the controller is asked", func(t *testing.T) {
		untilTaken(t, func() bool {
			ctl := &scripted{answer: answer}
			ln := watchingOn(t)
			startedWith(t, ctl, ln, clock.NewDriven(epoch), short)
			stalling := dialWatched(t, ln)
			stalled := stalling.secure(t)
			if !stalling.took(stalled, "POST /a HTTP/1.1\r\nContent-Length: 10\r\n\r\nhi!") {
				return false
			}
			if err := stalled.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(stalled)
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatal("a client stalled inside its body still holds its connection")
			}
			if len(b) != 0 {
				t.Errorf("a client stalled inside its body was answered %q", b)
			}
			after := dialWatched(t, ln)
			later := after.secure(t)
			if !after.took(later, "GET /b HTTP/1.1\r\n\r\n") {
				return false
			}
			if head, _ := readAnswer(t, bufio.NewReader(later)); head[0] != "HTTP/1.1 200 OK" {
				t.Errorf("a later connection got %q", head)
			}
			if got := ctl.requests(); len(got) != 1 || got[0].path != "/b" {
				t.Errorf("the controller was asked %+v, want only /b: a part body never reaches it", got)
			}
			return true
		})
	})
	t.Run("the guard does not run while the controller answers", func(t *testing.T) {
		untilTaken(t, func() bool {
			ctl := &held{scripted: scripted{answer: answer}, entered: make(chan struct{}), release: make(chan struct{})}
			ln := watchingOn(t)
			startedWith(t, ctl, ln, clock.NewDriven(epoch), short)
			release := sync.OnceFunc(func() { close(ctl.release) })
			t.Cleanup(release)
			holding := dialWatched(t, ln)
			slow := holding.secure(t)
			if !holding.took(slow, "POST /a HTTP/1.1\r\nContent-Length: 2\r\n\r\nhi") {
				return false
			}
			select {
			case <-ctl.entered:
			case <-time.After(failsafe):
				t.Fatal("the controller was never asked")
			}
			// A connection that stalls after the answer began runs out its guard later than the answer's would have.
			closedUnanswered(t, dialWatched(t, ln), "a client silent before its handshake")
			release()
			br := bufio.NewReader(slow)
			if head, body := readAnswer(t, br); head[0] != "HTTP/1.1 200 OK" || body != "ok" {
				t.Errorf("the held answer is %q %q, want 200 ok", head, body)
			}
			if !holding.took(slow, "GET /b HTTP/1.1\r\n\r\n") {
				return false
			}
			if head, _ := readAnswer(t, br); head[0] != "HTTP/1.1 200 OK" {
				t.Errorf("the next request after a long answer got %q", head)
			}
			if got := ctl.requests(); len(got) != 2 || got[0].body != "hi" {
				t.Errorf("the controller saw %+v, want the body hi, then /b", got)
			}
			return true
		})
	})
	t.Run("connections over the cap are closed at once and the rest keep serving", func(t *testing.T) {
		capped := Limits{Conns: 2, Guard: time.Hour}
		addr := startedWith(t, &scripted{answer: answer}, listening(t), clock.NewDriven(epoch), capped)
		var kept []*tls.Conn
		for range 2 {
			c := tlsDial(t, addr)
			send(t, c, "GET /a HTTP/1.1\r\n\r\n")
			readAnswer(t, bufio.NewReader(c))
			kept = append(kept, c)
		}
		over, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer over.Close()
		closedUnanswered(t, over, "a connection over the cap")
		br := bufio.NewReader(kept[0])
		send(t, kept[0], "GET /b HTTP/1.1\r\n\r\n")
		if head, _ := readAnswer(t, br); head[0] != "HTTP/1.1 200 OK" {
			t.Errorf("a connection under the cap got %q after the refusal", head)
		}
	})
}

var errAccept = errors.New("accept failed")

// ending hands out conn once, having ended the Serve it hands it to; it then waits to be closed.
type ending struct {
	conn   net.Conn
	cancel context.CancelFunc
	once   sync.Once
	closed chan struct{}
	handed bool
}

func (l *ending) Accept() (net.Conn, error) {
	if !l.handed {
		l.handed = true
		l.cancel()
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *ending) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *ending) Addr() net.Addr { return &net.TCPAddr{} }

// handingBack is an ending listener shared with whoever serves next.
type handingBack struct {
	*ending
	back []net.Conn
}

func (l *handingBack) Return(c net.Conn) { l.back = append(l.back, c) }

func (*handingBack) Took() (Surface, int) { return nil, 0 }

func TestServeEnding(t *testing.T) {
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	listener := func(t *testing.T) (*ending, net.Conn, context.Context) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		ours, theirs := net.Pipe()
		t.Cleanup(func() { ours.Close(); theirs.Close() })
		return &ending{conn: ours, cancel: cancel, closed: make(chan struct{})}, theirs, ctx
	}
	t.Run("a connection taken once Serve is ending goes back to a shared listener, unserved", func(t *testing.T) {
		l, _, ctx := listener(t)
		ln := &handingBack{ending: l}
		ctl := &scripted{answer: controller.Answer{Status: 200}}
		if err := serve(ctx, ln, cert, ctl, nil, nil, clock.NewDriven(epoch), defaults, func() {}); err != nil {
			t.Errorf("Serve = %v, want it ended cleanly", err)
		}
		if len(ln.back) != 1 || ln.back[0] != l.conn {
			t.Errorf("the listener got back %v, want the connection it handed out", ln.back)
		}
	})
	t.Run("one taken by a Serve that owns its listener is closed", func(t *testing.T) {
		l, client, ctx := listener(t)
		ctl := &scripted{answer: controller.Answer{Status: 200}}
		if err := serve(ctx, l, cert, ctl, nil, nil, clock.NewDriven(epoch), defaults, func() {}); err != nil {
			t.Errorf("Serve = %v, want it ended cleanly", err)
		}
		if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("the client reads %v, want the connection closed", err)
		}
	})
}

func TestServeAcceptErrors(t *testing.T) {
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("an Accept error that is not transient ends Serve, closing everything", func(t *testing.T) {
		ln := listening(t)
		ctl := &scripted{answer: controller.Answer{Status: 200}}
		done := make(chan error, 1)
		failNext := &failAfterFirst{recorded: ln}
		go func() {
			done <- serve(context.Background(), failNext, cert, ctl, nil, nil, clock.NewDriven(epoch), defaults, func() {})
		}()
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := <-done; !errors.Is(err, errAccept) {
			t.Errorf("Serve = %v, want the Accept error", err)
		}
		closedUnanswered(t, c, "a connection open when Accept failed")
		if !ln.wasClosed() {
			t.Errorf("the listener is still open after Serve returned")
		}
	})
	t.Run("running out of descriptors is waited out on the clock serve is given, then serving goes on", func(t *testing.T) {
		emfile := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.EMFILE)}
		enfile := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.ENFILE)}
		clk := clock.NewDriven(epoch)
		addr := startedWith(t, &scripted{answer: controller.Answer{Status: 200, Body: []byte("ok")}},
			listening(t, emfile, enfile, nil, emfile), clk, defaults)
		// waited advances the clock by d once serve waits, and reports whether that wait is still running. Only a
		// running wait is read here, since nothing else can arm a timer until it ends.
		waited := func(d time.Duration) bool {
			t.Helper()
			if err := clk.BlockUntil(1, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			clk.Advance(d)
			return clk.Waiters() > 0
		}
		if !waited(minBackoff - time.Nanosecond) {
			t.Fatalf("the first wait is shorter than %v", minBackoff)
		}
		clk.Advance(time.Nanosecond)
		if !waited(2*minBackoff - time.Nanosecond) {
			t.Fatalf("the second wait is shorter than twice the first")
		}
		clk.Advance(time.Nanosecond)
		ok := func(what string) {
			t.Helper()
			c := tlsDial(t, addr)
			send(t, c, "GET /a HTTP/1.1\r\n\r\n")
			if head, body := readAnswer(t, bufio.NewReader(c)); head[0] != "HTTP/1.1 200 OK" || body != "ok" {
				t.Errorf("%s: the answer is %q %q, want 200 ok", what, head, body)
			}
		}
		ok("after two transient errors")
		if waited(minBackoff) {
			t.Errorf("after an Accept succeeded, the next wait did not start again from %v", minBackoff)
		}
		ok("after the third transient error")
	})
	t.Run("a context that ends while descriptors are short ends Serve cleanly", func(t *testing.T) {
		emfile := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.EMFILE)}
		clk := clock.NewDriven(epoch)
		ctx := &unwatched{Context: context.Background(), done: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			done <- serve(ctx, listening(t, emfile), cert, &scripted{}, nil, nil, clk, defaults, func() {})
		}()
		if err := clk.BlockUntil(1, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		close(ctx.done)
		if err := <-done; err != nil {
			t.Errorf("Serve = %v, want nil once its context ended", err)
		}
	})
}

// unwatched is a context whose AfterFunc never runs: what Serve sees when it ends before the function it registered
// has started.
type unwatched struct {
	context.Context
	done chan struct{}
}

func (u *unwatched) Done() <-chan struct{} { return u.done }

func (u *unwatched) Err() error {
	select {
	case <-u.done:
		return context.Canceled
	default:
		return nil
	}
}

func (*unwatched) AfterFunc(func()) func() bool { return func() bool { return true } }

// failAfterFirst accepts one connection, then fails every Accept with errAccept.
type failAfterFirst struct {
	*recorded
	mu   sync.Mutex
	done bool
}

func (f *failAfterFirst) Accept() (net.Conn, error) {
	f.mu.Lock()
	first := !f.done
	f.done = true
	f.mu.Unlock()
	if !first {
		return nil, errAccept
	}
	return f.recorded.Accept()
}

func TestCertificate(t *testing.T) {
	for _, now := range []time.Time{epoch, epoch.Add(1000 * time.Hour)} {
		cert, err := Certificate(now)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if !leaf.NotBefore.Equal(now) || !leaf.NotAfter.After(now) {
			t.Errorf("valid %v to %v, want from %v", leaf.NotBefore, leaf.NotAfter, now)
		}
		if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil ||
			string(leaf.RawIssuer) != string(leaf.RawSubject) {
			t.Errorf("the certificate is not self-signed: %v", err)
		}
	}
}

// headOnly reads one response head and returns its lines as sent.
func headOnly(t *testing.T, br *bufio.Reader) []string {
	t.Helper()
	var head []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading a response head: %v after %q", err, head)
		}
		if line = strings.TrimSuffix(line, "\r\n"); line == "" {
			return head
		}
		head = append(head, line)
	}
}

func TestHeadAnswers(t *testing.T) {
	t.Run("a HEAD answer states its body's length and writes none, and the connection goes on", func(t *testing.T) {
		addr := started(t, &scripted{answer: controller.Answer{Status: 200, Body: []byte("hello")}})
		c := tlsDial(t, addr)
		br := bufio.NewReader(c)
		send(t, c, "HEAD /a HTTP/1.1\r\n\r\nGET /a HTTP/1.1\r\n\r\n")
		if head := headOnly(t, br); len(head) != 2 || head[0] != "HTTP/1.1 200 OK" || head[1] != "Content-Length: 5" {
			t.Errorf("HEAD = %q, want 200 stating 5 bytes", head)
		}
		if head, body := readAnswer(t, br); head[0] != "HTTP/1.1 200 OK" || body != "hello" {
			t.Errorf("the GET after a HEAD on one connection = %q %q, want 200 hello", head, body)
		}
	})
	t.Run("an answer to any other method carries its body", func(t *testing.T) {
		addr := started(t, &scripted{answer: controller.Answer{Status: 401, Body: []byte("denied")}})
		c := tlsDial(t, addr)
		br := bufio.NewReader(c)
		for _, m := range []string{"GET", "OPTIONS", "DELETE", "head"} {
			send(t, c, m+" /a HTTP/1.1\r\n\r\n")
			if _, body := readAnswer(t, br); body != "denied" {
				t.Errorf("%s answered with %q, want the body", m, body)
			}
		}
	})
}

func TestBackoffOnWallTime(t *testing.T) {
	emfile := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.EMFILE)}
	addr := serving(t, listening(t, emfile, emfile, emfile, nil),
		&scripted{answer: controller.Answer{Status: 200, Body: []byte("ok")}}, Limits{})
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("no handshake after three transient errors with no clock driven: %v", err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(failsafe)); err != nil {
		t.Fatal(err)
	}
	send(t, c, "GET /a HTTP/1.1\r\n\r\n")
	if head, body := readAnswer(t, bufio.NewReader(c)); head[0] != "HTTP/1.1 200 OK" || body != "ok" {
		t.Errorf("after three transient errors the answer is %q %q, want 200 ok with no clock driven", head, body)
	}
}

func TestLimits(t *testing.T) {
	t.Run("the given limits are used, and a zero field takes the default", func(t *testing.T) {
		for _, c := range []struct {
			given Limits
			want  Limits
		}{
			{Limits{}, Limits{Conns: 256, Guard: 10 * time.Second}},
			{Limits{Conns: 3}, Limits{Conns: 3, Guard: 10 * time.Second}},
			{Limits{Guard: 2 * time.Second}, Limits{Conns: 256, Guard: 2 * time.Second}},
			{Limits{Conns: 1000, Guard: time.Minute}, Limits{Conns: 1000, Guard: time.Minute}},
			{Limits{Conns: -1, Guard: -time.Second}, Limits{Conns: 256, Guard: 10 * time.Second}},
			{Limits{Conns: MaxConns, Guard: maxGuard}, Limits{Conns: MaxConns, Guard: maxGuard}},
			{Limits{Conns: MaxConns + 1, Guard: maxGuard + 1}, Limits{Conns: MaxConns, Guard: maxGuard}},
			{Limits{Conns: 1 << 62, Guard: 1 << 62}, Limits{Conns: MaxConns, Guard: maxGuard}},
		} {
			if got := c.given.resolved(); got != c.want {
				t.Errorf("%+v resolves to %+v, want %+v", c.given, got, c.want)
			}
		}
	})
	t.Run("Serve holds connections to the cap it is given", func(t *testing.T) {
		addr := serving(t, listening(t), &scripted{answer: controller.Answer{Status: 200}}, Limits{Conns: 2})
		for range 2 {
			c := tlsDial(t, addr)
			send(t, c, "GET /a HTTP/1.1\r\n\r\n")
			readAnswer(t, bufio.NewReader(c))
		}
		over, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer over.Close()
		if err := tls.Client(over, &tls.Config{InsecureSkipVerify: true}).Handshake(); err == nil {
			t.Error("a third connection at a cap of 2 completed its handshake, want it closed at once")
		}
	})
}

// A controller that gives no answer has the connection dropped unanswered, and what it lent is given back.
func TestUnanswered(t *testing.T) {
	done := make(chan struct{})
	c := &scripted{answer: controller.Answer{Unanswered: true, Done: func() { close(done) }}}
	conn := tlsDial(t, started(t, c))
	getOn(t, conn, "/redfish/v1")
	closedUnanswered(t, conn, "a request to a controller that is down")
	if got := c.requests(); len(got) != 1 {
		t.Errorf("the controller was asked %d times, want once", len(got))
	}
	<-done
}

// handedOver records each request a controller gets, with the write the view parsed for it.
type handedOver struct {
	controllertest.Idle
	mu   sync.Mutex
	reqs []controller.Request
}

func (h *handedOver) Do(_ context.Context, r *controller.Request) controller.Answer {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reqs = append(h.reqs, *r)
	return controller.Answer{Status: 400, Body: []byte("refused")}
}

func (h *handedOver) requests() []controller.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]controller.Request(nil), h.reqs...)
}

// viewWrite is body as the shared parse reads it: what the view must hand over, or nil where it refuses.
func viewWrite(body string) *controller.Write {
	sets, ok := rfbody.Sets([]byte(body))
	if !ok {
		return nil
	}
	return &controller.Write{Props: sets}
}

// sameWrite says whether a and b are both nil, or set the same values in the same order.
func sameWrite(a, b *controller.Write) bool {
	if a == nil || b == nil {
		return a == b
	}
	if len(a.Props) != len(b.Props) {
		return false
	}
	for i := range a.Props {
		if a.Props[i].Pointer != b.Props[i].Pointer || string(a.Props[i].Value) != string(b.Props[i].Value) {
			return false
		}
	}
	return true
}

func TestWriteHandOff(t *testing.T) {
	ctl := &handedOver{}
	c := tlsDial(t, started(t, ctl))
	br := bufio.NewReader(c)
	cases := []struct {
		method, body string
		write        bool
	}{
		{"PATCH", `{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`, true},
		{"POST", `{"ResetType":"On"}`, true},
		{"PUT", `{"A":true}`, true},
		{"DELETE", ``, true},
		{"PATCH", `{"ResetType":"On","ResetType":"Off"}`, true},
		{"POST", "\x00\x01binary", true},
		{"GET", ``, false},
		{"GET", `{"A":1}`, false},
		{"OPTIONS", `{"A":1}`, false},
	}
	for _, x := range cases {
		req := x.method + " /redfish/v1/Systems/1 HTTP/1.1\r\nHost: x\r\nContent-Length: " + strconv.Itoa(len(x.body)) +
			"\r\n\r\n" + x.body
		send(t, c, req)
		readAnswer(t, br)
	}
	got := ctl.requests()
	if len(got) != len(cases) {
		t.Fatalf("the controller got %d requests, want %d", len(got), len(cases))
	}
	for i, x := range cases {
		var want *controller.Write
		if x.write {
			want = viewWrite(x.body)
		}
		if r := got[i]; !sameWrite(r.Write, want) || string(r.Body) != x.body || r.Unread {
			t.Errorf("%s %q reached the controller as write %+v body %q unread %v, want write %+v and the body as sent",
				x.method, x.body, r.Write, r.Body, r.Unread, want)
		}
	}
	if got[0].Write == nil || got[4].Write != nil || got[5].Write != nil {
		t.Errorf("the parsed writes %+v, %+v, %+v: want the first set, the two refused bodies nil", got[0].Write,
			got[4].Write, got[5].Write)
	}
}

func TestOverCapHandOff(t *testing.T) {
	ctl := &handedOver{}
	addr := started(t, ctl)
	c := tlsDial(t, addr)
	br := bufio.NewReader(c)
	if _, err := io.WriteString(c, "POST /redfish/v1/UpdateService/upload HTTP/1.1\r\nContent-Length: "+
		strconv.Itoa(maxBody+1)+"\r\n\r\nGET /redfish/v1 HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	head, body := readAnswer(t, br)
	if len(head) == 0 || head[0] != "HTTP/1.1 400 Bad Request" || body != "refused" {
		t.Errorf("an over-cap upload was answered %q %q, want the controller's answer", head, body)
	}
	closedUnanswered(t, br, "a request sent as the unread body")
	got := ctl.requests()
	if len(got) != 1 || !got[0].Unread || got[0].Body != nil || got[0].Write != nil || got[0].Method != "POST" ||
		got[0].Path != "/redfish/v1/UpdateService/upload" {
		t.Fatalf("the controller got %+v, want one POST flagged unread, with no body and no write", got)
	}
}

func TestOverCapFaulted(t *testing.T) {
	const upload = "/redfish/v1/UpdateService/upload"
	overCap := func(t *testing.T, r *rig) (head []string) {
		t.Helper()
		c, br := r.ask(t, "POST", upload, "Host", "x", "Content-Length", strconv.Itoa(maxBody+1))
		head, _ = readAnswer(t, br)
		closedUnanswered(t, br, "the connection after an over-cap request")
		_ = c.Close()
		return head
	}
	t.Run("a fault on the method and path answers the over-cap request in the controller's place", func(t *testing.T) {
		r := rigged(t, "seed", defaults)
		r.add(t, Fault{Kind: Status, Method: "POST", Path: upload, Rule: fault.Rule{Probability: 1}, Code: 503, Body: ErrorBody})
		if head := overCap(t, r); statusLine(head) != "HTTP/1.1 503 Service Unavailable" {
			t.Errorf("the faulted over-cap upload answered %q, want the fault's 503", head)
		}
		if got, want := r.c.seen(), []step{{"taken", upload, "status", 503}}; !reflect.DeepEqual(got, want) {
			t.Errorf("the controller saw %+v, want only the fault taken", got)
		}
	})
	t.Run("a fault on another method leaves the over-cap request to the controller", func(t *testing.T) {
		r := rigged(t, "seed", defaults)
		r.add(t, Fault{Kind: Status, Method: "PUT", Path: upload, Rule: fault.Rule{Probability: 1}, Code: 503, Body: ErrorBody})
		if head := overCap(t, r); statusLine(head) != "HTTP/1.1 200 OK" {
			t.Errorf("the over-cap upload answered %q, want the controller's 200", head)
		}
		if got, want := r.c.seen(), []step{{"do", upload, "", 0}}; !reflect.DeepEqual(got, want) {
			t.Errorf("the controller saw %+v, want the request asked", got)
		}
	})
}

// boom answers as scripted does, but panics on the path it names.
type boom struct {
	*scripted
	path string
}

func (b *boom) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if r.Path == b.path {
		panic("a bug in the answer")
	}
	return b.scripted.Do(ctx, r)
}

// cancels answers as scripted does, but first ends the listener's context on the path it names.
type cancels struct {
	*scripted
	path string
	end  context.CancelFunc
}

func (c *cancels) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if r.Path == c.path {
		c.end()
	}
	return c.scripted.Do(ctx, r)
}

// slowClose is a listener whose Close waits for the test, so a closing listener holds its connections open.
type slowClose struct {
	*recorded
	release chan struct{}
}

func (s *slowClose) Close() error {
	<-s.release
	return s.recorded.Close()
}

// panicsOnSecond is a listener whose second Accept panics.
type panicsOnSecond struct {
	*recorded
	calls atomic.Int32
}

func (p *panicsOnSecond) Accept() (net.Conn, error) {
	if p.calls.Add(1) == 2 {
		panic("a bug in the accept loop")
	}
	return p.recorded.Accept()
}

// journal is the order events happen in, as their names; noted carries each as it is noted.
type journal struct {
	mu     sync.Mutex
	events []string
	noted  chan string
}

func (j *journal) note(e string) {
	j.mu.Lock()
	j.events = append(j.events, e)
	j.mu.Unlock()
	j.noted <- e
}

func (j *journal) read() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.events)
}

// journaled is a listener whose connections note their closing in a journal.
type journaled struct {
	*recorded
	j *journal
}

func (l *journaled) Accept() (net.Conn, error) {
	c, err := l.recorded.Accept()
	if err != nil {
		return nil, err
	}
	return &journaledConn{Conn: c, j: l.j}, nil
}

type journaledConn struct {
	net.Conn
	j    *journal
	once sync.Once
}

func (c *journaledConn) Close() error {
	c.once.Do(func() { c.j.note("closed") })
	return c.Conn.Close()
}

// armedAccept is a listener whose Accept panics once armed is closed.
type armedAccept struct {
	*recorded
	armed chan struct{}
	conns chan net.Conn
}

func (a *armedAccept) Accept() (net.Conn, error) {
	select {
	case <-a.armed:
		panic("a bug in the accept loop")
	case c := <-a.conns:
		return c, nil
	}
}

// holds answers as scripted does, but first holds on the path it names until released, and then until lingered is
// closed or a fifth of the failsafe has passed: long enough that what does not wait for it has gone on first.
type holds struct {
	*scripted
	path                        string
	entered, released, lingered chan struct{}
	returned                    atomic.Bool
}

func (h *holds) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if r.Path == h.path {
		close(h.entered)
		<-h.released
		select {
		case <-h.lingered:
		case <-time.After(failsafe / 5):
		}
		defer h.returned.Store(true)
	}
	return h.scripted.Do(ctx, r)
}

func getOn(t *testing.T, w io.Writer, path string) {
	t.Helper()
	send(t, w, "GET "+path+" HTTP/1.1\r\nHost: bmc\r\n\r\n")
}

func TestServePanics(t *testing.T) {
	cert, err := Certificate(epoch)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a panic while answering closes that connection unanswered, is reported once, and others are served",
		func(t *testing.T) {
			j := &journal{noted: make(chan string, 8)}
			ln := &journaled{recorded: listening(t), j: j}
			c := &boom{scripted: &scripted{answer: controller.Answer{Status: 200, Body: []byte("{}")}}, path: "/boom"}
			crashed := make(chan struct{}, 4)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- serve(ctx, ln, cert, c, nil, nil, clock.NewDriven(epoch), defaults, func() {
					j.note("crashed")
					crashed <- struct{}{}
				})
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Serve = %v after its context ended, want nil", err)
				}
			}()
			addr := ln.Addr().String()
			before := tlsDial(t, addr)
			getOn(t, before, "/fine")
			readAnswer(t, bufio.NewReader(before))

			hit := tlsDial(t, addr)
			getOn(t, hit, "/boom")
			closedUnanswered(t, hit, "the connection whose answer panicked")
			<-crashed
			for range 2 {
				<-j.noted
			}
			if got := j.read(); !slices.Equal(got, []string{"crashed", "closed"}) {
				t.Errorf("events %q, want the panic reported, then its connection closed", got)
			}

			for _, conn := range []net.Conn{before, tlsDial(t, addr)} {
				getOn(t, conn, "/fine")
				if head, _ := readAnswer(t, bufio.NewReader(conn)); head[0] != "HTTP/1.1 200 OK" {
					t.Errorf("after the panic a request was answered %q, want 200", head[0])
				}
			}
			if len(crashed) != 0 || ln.wasClosed() {
				t.Errorf("%d more panics reported, listener closed %v; want one panic and the listener open", len(crashed),
					ln.wasClosed())
			}
		})
	t.Run("a panic in the accept loop still closes every connection and the listener", func(t *testing.T) {
		ln := &panicsOnSecond{recorded: listening(t)}
		ctl := &scripted{answer: controller.Answer{Status: 200}}
		raw, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		recovered := make(chan any, 1)
		go func() {
			defer func() { recovered <- recover() }()
			_ = serve(context.Background(), ln, cert, ctl, nil, nil, clock.NewDriven(epoch), defaults, func() {})
		}()
		select {
		case v := <-recovered:
			if v == nil {
				t.Fatal("serve returned without the accept loop's panic")
			}
		case <-time.After(failsafe):
			t.Fatal("serve neither returned nor panicked")
		}
		if err := raw.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		closedUnanswered(t, raw, "a connection open when the accept loop panicked")
		if !ln.wasClosed() {
			t.Error("the listener is open after the accept loop panicked")
		}
	})
	t.Run("a panic in the accept loop waits for every connection's answer to end", func(t *testing.T) {
		ln := &armedAccept{recorded: listening(t), armed: make(chan struct{}), conns: make(chan net.Conn, 1)}
		go func() {
			if c, err := ln.recorded.Accept(); err == nil {
				ln.conns <- c
			}
		}()
		h := &holds{scripted: &scripted{answer: controller.Answer{Status: 200}}, path: "/hold",
			entered: make(chan struct{}), released: make(chan struct{}), lingered: make(chan struct{})}
		recovered := make(chan any, 1)
		go func() {
			defer func() {
				v := recover()
				close(h.lingered)
				recovered <- v
			}()
			_ = serve(context.Background(), ln, cert, h, nil, nil, clock.NewDriven(epoch), defaults, func() {})
		}()
		conn := tlsDial(t, ln.Addr().String())
		getOn(t, conn, "/hold")
		<-h.entered
		close(ln.armed)
		<-ln.closed
		close(h.released)
		if v := <-recovered; v == nil || !h.returned.Load() {
			t.Errorf("the accept loop's panic (%v) left serve before the answer in hand had ended", v)
		}
	})
	t.Run("a request read once the listener's context has ended is not answered", func(t *testing.T) {
		ln := &slowClose{recorded: listening(t), release: make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		c := &cancels{scripted: &scripted{answer: controller.Answer{Status: 200, Body: []byte("{}")}}, path: "/last",
			end: cancel}
		done := make(chan error, 1)
		go func() { done <- serve(ctx, ln, cert, c, nil, nil, clock.NewDriven(epoch), defaults, func() {}) }()
		conn := tlsDial(t, ln.Addr().String())
		getOn(t, conn, "/last")
		getOn(t, conn, "/after")
		br := bufio.NewReader(conn)
		if head, _ := readAnswer(t, br); head[0] != "HTTP/1.1 200 OK" {
			t.Errorf("the request that ended the context was answered %q, want 200", head[0])
		}
		closedUnanswered(t, br, "the request read after the context ended")
		close(ln.release)
		if err := <-done; err != nil {
			t.Errorf("Serve = %v after its context ended, want nil", err)
		}
		if got := c.requests(); len(got) != 1 {
			t.Errorf("the controller was asked %d requests, want only the one before the end", len(got))
		}
	})
}

// The view frames what its controller renders and adds nothing of its own: tested against a scripted controller,
// with no machine, binding or capture behind it.
func TestScriptedController(t *testing.T) {
	t.Run("T-MODEL-062", func(t *testing.T) {
		// The view and its tests name no layer below the controller; the scripted controller stands in for it.
		out, err := exec.Command("go", "list", "-f", "{{join .Imports \" \"}} {{join .TestImports \" \"}}",
			"github.com/sineferro/tyto/view/https").Output()
		if err != nil {
			t.Fatal(err)
		}
		const module = "github.com/sineferro/tyto/"
		imports := strings.Fields(string(out))
		if !slices.Contains(imports, module+"controller/controllertest") {
			t.Error("the view's tests do not use the scripted controller")
		}
		for _, d := range imports {
			for _, layer := range []string{"machine", "ingest", "node", "operator", "platform"} {
				if rest, ok := strings.CutPrefix(d, module+layer); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
					t.Errorf("the view or its tests import %s", d)
				}
			}
		}

		const envelope = `{"Members":[`
		parts := [][]byte{[]byte(`{"Reading":37.75}`), []byte(`,{"error":{"code":"Base.1.12.GeneralError"}}`),
			[]byte(`]}`)}
		var done atomic.Int32
		released := make(chan struct{})
		answers := map[string]controller.Answer{
			"/bound": {Status: 200, Header: []wire.Header{{Name: "ETag", Value: `"0A1B2C3D"`},
				{Name: "Content-Type", Value: "application/json"}, {Name: "Date", Value: "Mon, 01 Dec 2025 09:00:00 GMT"}},
				Body: []byte(`{"Reading":37.75,"State":"Absent","On":true}`)},
			"/expanded": {Status: 200, Header: []wire.Header{{Name: "Content-Type", Value: "application/json"}},
				Body: []byte(envelope), Parts: parts, Done: func() {
					if done.Add(1) == 1 {
						close(released)
					}
				}},
			"/shut": {Status: 503, Header: []wire.Header{{Name: "Cache-Control", Value: "private"}},
				Body: []byte(`{"error":{"code":"Base.1.12.GeneralError"}}`)},
		}
		ctl := controllertest.New(func(_ context.Context, s controllertest.Seen) controller.Answer {
			return answers[s.Path]
		})
		addr := started(t, ctl)
		for _, path := range []string{"/bound", "/expanded", "/shut"} {
			c := tlsDial(t, addr)
			if _, err := c.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")); err != nil {
				t.Fatal(err)
			}
			head, body := readAnswer(t, bufio.NewReader(c))
			a := answers[path]
			want := string(a.Body)
			for _, p := range a.Parts {
				want += string(p)
			}
			if body != want || !strings.HasPrefix(head[0], "HTTP/1.1 "+strconv.Itoa(a.Status)+" ") {
				t.Errorf("%s: %q %q, want %d %q", path, head[0], body, a.Status, want)
			}
			for _, h := range a.Header {
				if !slices.Contains(head, h.Name+": "+h.Value) {
					t.Errorf("%s: head %q lacks %s", path, head, h.Name)
				}
			}
		}
		<-released
		if done.Load() != 1 {
			t.Errorf("the built answer released %d times, want once", done.Load())
		}
		if got := len(ctl.Seen()); got != 3 {
			t.Errorf("the controller was asked %d times, want once a request", got)
		}
	})
}

// An answer in a content coding is sent coded in it, parts and all, at a fixed level with no time in a gzip header, so
// the same answer is the same bytes, its head naming the coding and framing the coded length.
func TestCodedAnswers(t *testing.T) {
	const plain = `{"Id":"RootService","Name":"Root Service"}`
	for _, c := range []struct {
		coding string
		decode func(io.Reader) (io.Reader, error)
	}{
		{"gzip", func(r io.Reader) (io.Reader, error) {
			z, err := gzip.NewReader(r)
			if err == nil && (!z.ModTime.IsZero() || z.Name != "" || z.Comment != "" || z.Extra != nil) {
				err = errors.New("a gzip header that names a time, a name, a comment or more")
			}
			return z, err
		}},
		{"deflate", func(r io.Reader) (io.Reader, error) { return zlib.NewReader(r) }},
	} {
		// The head names a coding of its own, as a roost's line edited by hand might: the coding sent replaces it.
		addr := started(t, &scripted{answer: controller.Answer{Status: 200, Coding: c.coding,
			Header: []wire.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Encoding", Value: "br"},
				{Name: "Content-Length", Value: "1"}},
			Body: []byte(plain[:9]), Parts: [][]byte{[]byte(plain[9:])}}})
		var sent []string
		for range 2 {
			conn := tlsDial(t, addr)
			br := bufio.NewReader(conn)
			send(t, conn, "HEAD /redfish/v1 HTTP/1.1\r\nHost: x\r\n\r\nGET /redfish/v1 HTTP/1.1\r\nHost: x\r\n\r\n")
			bare := headOnly(t, br)
			head, body := readAnswer(t, br)
			want := []string{"HTTP/1.1 200 OK", "Content-Type: application/json", "Content-Length: " + strconv.Itoa(len(body)),
				"Content-Encoding: " + c.coding}
			if !reflect.DeepEqual(head, want) {
				t.Errorf("%s: head %q, want %q", c.coding, head, want)
			}
			if !reflect.DeepEqual(bare, want) {
				t.Errorf("%s: the HEAD answer's head %q, want the GET's, %q", c.coding, bare, want)
			}
			r, err := c.decode(strings.NewReader(body))
			var got []byte
			if err == nil {
				got, err = io.ReadAll(r)
			}
			if err != nil || string(got) != plain {
				t.Errorf("%s: the body decodes to %q (%v), want %q", c.coding, got, err, plain)
			}
			sent = append(sent, body)
		}
		if sent[0] != sent[1] {
			t.Errorf("%s: the same answer was coded to other bytes the second time", c.coding)
		}
	}
}

// FuzzCoded holds an answer in gzip or deflate to a body, parts and all, that decodes whole to what it was, coded alike
// every time, its head the answer's with the coding named last.
func FuzzCoded(f *testing.F) {
	for _, s := range []struct {
		deflate    bool
		body, part string
	}{{false, `{"Id":"x"}`, ""}, {true, `{"Id":`, `"x"}`}, {false, "", ""}, {true, "", "\x00\xff"}} {
		f.Add(s.deflate, []byte(s.body), []byte(s.part))
	}
	f.Fuzz(func(t *testing.T, deflate bool, body, part []byte) {
		a := controller.Answer{Status: 200, Body: body, Parts: [][]byte{part}, Coding: "gzip",
			Header: []wire.Header{{Name: "A", Value: "1"}, {Name: "content-encoding", Value: "x"}}}
		decode := func(r io.Reader) (io.ReadCloser, error) { return gzip.NewReader(r) }
		if deflate {
			a.Coding, decode = "deflate", zlib.NewReader
		}
		got, again := coded(a), coded(a)
		r, err := decode(bytes.NewReader(got.Body))
		var plain []byte
		if err == nil {
			plain, err = io.ReadAll(r)
		}
		want := []wire.Header{{Name: "A", Value: "1"}, {Name: "Content-Encoding", Value: a.Coding}}
		if err != nil || !bytes.Equal(plain, append(slices.Clone(body), part...)) || len(got.Parts) != 0 ||
			!bytes.Equal(got.Body, again.Body) || !reflect.DeepEqual(got.Header, want) || len(a.Header) != 2 {
			t.Errorf("coded(%s) = %d bytes, head %v (%v); want the body decoding whole, coded alike, head %v", a.Coding,
				len(got.Body), got.Header, err, want)
		}
	})
}
