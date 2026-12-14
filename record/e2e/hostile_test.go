// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/testkit"
)

// hostileBMC is an upstream that does what a test says. Each connection is handed to serve once a request
// head is read from it; with no serve it takes the connection and never speaks TLS. Writes the proxy makes
// to it can be stalled.
type hostileBMC struct {
	ln    net.Listener
	heads chan int      // a request head was read: its number on its connection
	ends  chan struct{} // a connection ended
	heard chan struct{} // a connection that never speaks TLS got its first bytes

	stall   atomic.Bool   // the proxy's writes block until released or closed
	stalled chan struct{} // a write blocked
	release chan struct{} // closed, it lets stalled writes go on
}

func newHostile(t *testing.T, cert tls.Certificate, serve func(c net.Conn, br *bufio.Reader, n int)) *hostileBMC {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	testkit.Must(t, err)
	h := &hostileBMC{ln: ln, heads: make(chan int, 64), ends: make(chan struct{}, 64), heard: make(chan struct{}, 64),
		stalled: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { ln.Close() })
	conf := &tls.Config{Certificates: []tls.Certificate{cert}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go h.conn(c, conf, serve)
		}
	}()
	return h
}

func (h *hostileBMC) conn(c net.Conn, conf *tls.Config, serve func(net.Conn, *bufio.Reader, int)) {
	defer func() { h.ends <- struct{}{} }()
	if serve == nil {
		if _, err := c.Read(make([]byte, 1)); err == nil {
			h.heard <- struct{}{}
		}
		_, _ = io.Copy(io.Discard, c)
		return
	}
	tc := tls.Server(c, conf)
	br := bufio.NewReader(tc)
	for n := 0; ; n++ {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\r\n" {
				break
			}
		}
		h.heads <- n
		serve(tc, br, n)
	}
}

// dial is the proxy's Dial: every connection's writes can be stalled.
func (h *hostileBMC) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &gated{Conn: c, h: h, closed: make(chan struct{})}, nil
}

type gated struct {
	net.Conn
	h      *hostileBMC
	once   sync.Once
	closed chan struct{}
}

func (g *gated) Write(p []byte) (int, error) {
	if g.h.stall.Load() {
		select {
		case g.h.stalled <- struct{}{}:
		default:
		}
		select {
		case <-g.closed:
			return 0, net.ErrClosed
		case <-g.h.release:
		}
	}
	return g.Conn.Write(p)
}

func (g *gated) Close() error {
	g.once.Do(func() { close(g.closed) })
	return g.Conn.Close()
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(failsafe):
		t.Fatalf("waited %v for %s", failsafe, what)
	}
	var zero T
	return zero
}

// hostileRig is a run in front of h.
func hostileRig(t *testing.T, h *hostileBMC) *rig {
	t.Helper()
	r := setup(t, script())
	r.proxy = r.newProxy("https://" + h.ln.Addr().String())
	r.proxy.Dial = h.dial
	r.start()
	return r
}

// hostileRun is a run in front of a hostile upstream that serves as serve does.
func hostileRun(t *testing.T, serve func(c net.Conn, br *bufio.Reader, n int)) (*hostileBMC, *rig) {
	t.Helper()
	h := newHostile(t, selfSigned(t), serve)
	return h, hostileRig(t, h)
}

// closedOn checks the far end of c ends the connection: a read that fails, not one that times out.
func closedOn(t *testing.T, c net.Conn, what string) {
	t.Helper()
	testkit.Must(t, c.SetReadDeadline(time.Now().Add(failsafe)))
	n, err := c.Read(make([]byte, 64))
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("%s: the client read %d bytes (%v), want its connection ended", what, n, err)
	}
}

const okAnswer = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

// stalledPost sends the head of a POST of five body bytes, which the upstream answers okAnswer once the proxy's
// write of the body is stalled; it returns once the stall is set. A kept upstream answers what follows okAnswer too.
func stalledPost(t *testing.T) (*hostileBMC, *rig, net.Conn) {
	t.Helper()
	var h *hostileBMC
	stalling := make(chan struct{}, 1)
	h = newHostile(t, selfSigned(t), func(c net.Conn, br *bufio.Reader, n int) {
		if n == 0 {
			h.stall.Store(true)
			stalling <- struct{}{}
			<-h.stalled
			_, _ = io.WriteString(c, okAnswer)
			_, _ = io.CopyN(io.Discard, br, 5)
			return
		}
		_, _ = io.WriteString(c, okAnswer)
	})
	r := hostileRig(t, h)
	c := r.sent("POST /x HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 5\r\n\r\n")
	await(t, stalling, "the upstream to stall")
	return h, r, c
}

// wantOK reads one answer to method off br and checks it is okAnswer.
func wantOK(t *testing.T, br *bufio.Reader, method string) {
	t.Helper()
	if got := frameOne(t, br, method); string(got) != okAnswer {
		t.Fatalf("the answer %q, want %q", got, okAnswer)
	}
}

func keptGet(target, host string) string {
	return "GET " + target + " HTTP/1.1\r\nHost: " + host + "\r\n\r\n"
}

func TestClientDeparture(t *testing.T) {
	t.Run("an upstream that takes the connection and never speaks TLS is closed when the client leaves", func(t *testing.T) {
		h, r := hostileRun(t, nil)
		c := r.sent(keptGet("/x", r.run.Addr()))
		await(t, h.heard, "the proxy's handshake")
		c.Close()
		await(t, h.ends, "the upstream connection to close")
		tr, e := r.stop()
		wantStatus(t, tr, "GET", "/x", trace.Status{Failure: trace.Timeout})
		if e.code != 3 {
			t.Errorf("the run ended %d (%v), want 3: no upstream connection succeeded", e.code, e.err)
		}
	})
	t.Run("a dial that hangs is given up when the client leaves", func(t *testing.T) {
		dialing, cancelled := make(chan struct{}, 1), make(chan struct{}, 1)
		r := setup(t, script())
		r.proxy.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialing <- struct{}{}
			<-ctx.Done()
			cancelled <- struct{}{}
			return nil, ctx.Err()
		}
		r.start()
		c := r.sent(keptGet("/x", r.run.Addr()))
		await(t, dialing, "the proxy's dial")
		c.Close()
		await(t, cancelled, "the dial to be given up")
		tr, _ := r.stop()
		wantStatus(t, tr, "GET", "/x", trace.Status{Failure: trace.Timeout})
	})
	t.Run("a client that leaves while the body's last write is stalled after the answer has the upstream closed",
		func(t *testing.T) {
			h, r, c := stalledPost(t)
			send(t, c, "hello")
			testkit.Must(t, c.SetReadDeadline(time.Now().Add(failsafe)))
			wantOK(t, bufio.NewReader(c), "POST")
			c.Close()
			await(t, h.ends, "the upstream connection to close")
			tr, _ := r.stop()
			wantStatus(t, tr, "POST", "/x", trace.Status{Code: 200})
		})
	t.Run("an answer that comes while the body's last write is stalled keeps the connection once the write ends",
		func(t *testing.T) {
			h, r, c := stalledPost(t)
			send(t, c, "hello")
			bounded(t, c)
			br := bufio.NewReader(c)
			wantOK(t, br, "POST")
			h.stall.Store(false)
			close(h.release)
			send(t, c, keptGet("/y", r.run.Addr()))
			wantOK(t, br, "GET")
			r.finish()
		})
	// The client's departure is no longer seen once its read-ahead is full, so waiting on the write then could last
	// until the stop.
	t.Run("an answer that comes while the body's last write is stalled ends the connection once the client fills its "+
		"read-ahead", func(t *testing.T) {
		h, r, c := stalledPost(t)
		bounded(t, c)
		// Written from a goroutine of its own, so a proxy that stops reading cannot hold the test's reads.
		go func() { _, _ = io.WriteString(c, "hello"+strings.Repeat(keptGet("/y", r.run.Addr()), 4000)) }()
		wantOK(t, bufio.NewReader(c), "POST")
		closedOn(t, c, "a full read-ahead while the last write is stalled")
		await(t, h.ends, "the upstream connection to close")
		tr, _ := r.stop()
		if l := lineFor(t, tr, "POST", "/x"); l.Status != (trace.Status{Code: 200}) || len(tr.Lines) != 1 {
			t.Errorf("recorded with status %+v among %d lines, want the answer's 200 alone", l.Status, len(tr.Lines))
		}
	})
	t.Run("a client that leaves with a byte of its next request sent has the upstream closed", func(t *testing.T) {
		for _, extra := range []string{"", "G"} {
			h, r := hostileRun(t, func(net.Conn, *bufio.Reader, int) {})
			c := r.sent(keptGet("/x", r.run.Addr()) + extra)
			await(t, h.heads, "the request at the upstream")
			c.Close()
			await(t, h.ends, "the upstream connection to close")
			tr, _ := r.stop()
			wantStatus(t, tr, "GET", "/x", trace.Status{Failure: trace.Timeout})
		}
	})
	t.Run("a client that leaves mid-upload while the upstream takes nothing has the upstream closed, the body cut",
		func(t *testing.T) {
			h, r := hostileRun(t, func(net.Conn, *bufio.Reader, int) {})
			c := r.dial()
			head := "POST /x HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 100000\r\n\r\n"
			send(t, c, head)
			await(t, h.heads, "the request at the upstream")
			// Stalled before any of the body is sent, so its first write upstream is held, however late the
			// upstream's own goroutine runs.
			h.stall.Store(true)
			send(t, c, strings.Repeat("b", 50000))
			await(t, h.stalled, "the proxy's write to stall")
			c.Close()
			await(t, h.ends, "the upstream connection to close")
			tr, _ := r.stop()
			l := lineFor(t, tr, "POST", "/x")
			if l.Status != (trace.Status{Failure: trace.Timeout}) {
				t.Errorf("recorded with status %+v, want timeout", l.Status)
			}
			if b := l.ReqBody; b == nil || b.Len != 100000 || !b.Truncated || b.Stored >= b.Len || l.ReqBytes > 50000 ||
				l.ReqBytes == 0 {
				t.Errorf("the cut body recorded as %+v, %d bytes read; want its length 100000, truncated", b, l.ReqBytes)
			}
		})
	t.Run("a client that fills the proxy's buffers while the upstream takes nothing is held back, and loses nothing",
		func(t *testing.T) {
			const size = 32 << 20
			var h *hostileBMC
			h = newHostile(t, selfSigned(t), func(c net.Conn, br *bufio.Reader, _ int) {
				h.stall.Store(true)
				s := sha256.New()
				if _, err := io.CopyN(s, br, size); err != nil {
					return
				}
				sum := hex.EncodeToString(s.Sum(nil))
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 64\r\n\r\n"+sum)
			})
			r := hostileRig(t, h)
			c := r.dial()
			bounded(t, c)
			body := bytes.Repeat([]byte("0123456789abcdef"), size/16)
			wrote := make(chan error, 1)
			go func() {
				_, err := io.WriteString(c, "POST /up HTTP/1.1\r\nHost: "+r.run.Addr()+"\r\nContent-Length: "+
					strconv.Itoa(size)+"\r\n\r\n"+string(body))
				wrote <- err
			}()
			await(t, h.stalled, "the proxy's write to stall")
			select {
			case <-wrote:
				t.Error("the client wrote the whole body while the upstream took none of it")
			default:
			}
			close(h.release)
			testkit.Must(t, await(t, wrote, "the client's write"))
			got := frameOne(t, bufio.NewReader(c), "POST")
			if want := sum(body); !bytes.HasSuffix(got, []byte(want)) {
				t.Errorf("the upstream got a body of hash %q, want %s", got, want)
			}
			tr := r.finish()
			if b := lineFor(t, tr, "POST", "/up").ReqBody; b == nil || b.Len != size || b.SHA256 != sum(body) {
				t.Errorf("the body recorded as %+v", b)
			}
		})
	t.Run("a client that ends a kept connection has the upstream closed", func(t *testing.T) {
		h, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) { _, _ = io.WriteString(c, okAnswer) })
		c := r.sent(keptGet("/x", r.run.Addr()))
		wantOK(t, bufio.NewReader(c), "GET")
		c.Close()
		await(t, h.ends, "the upstream connection to close")
		r.finish()
	})
}

func TestUpstreamEnds(t *testing.T) {
	t.Run("an upstream that closes a kept connection while the client idles has the client's closed too", func(t *testing.T) {
		h, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) {
			_, _ = io.WriteString(c, okAnswer)
			c.Close()
		})
		c := r.sent(keptGet("/a", r.run.Addr()))
		br := bufio.NewReader(c)
		wantOK(t, br, "GET")
		closedOn(t, c, "the upstream closed")
		tr := r.finish()
		if len(tr.Lines) != 1 || len(h.heads) != 1 {
			t.Errorf("%d lines, %d requests at the upstream; want the one", len(tr.Lines), len(h.heads))
		}
	})
	t.Run("stray bytes from the upstream while the client idles close both connections", func(t *testing.T) {
		h, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) {
			_, _ = io.WriteString(c, okAnswer+"HTTP/1.1 200 OK\r\n")
		})
		c := r.sent(keptGet("/a", r.run.Addr()))
		wantOK(t, bufio.NewReader(c), "GET")
		closedOn(t, c, "stray bytes")
		await(t, h.ends, "the upstream connection to close")
		r.finish()
	})
	t.Run("an answer that says Connection: close ends the client's connection, the next request never sent", func(t *testing.T) {
		h, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n\r\nok")
		})
		c := r.sent(keptGet("/a", r.run.Addr()) + keptGet("/b", r.run.Addr()))
		br := bufio.NewReader(c)
		frameOne(t, br, "GET")
		closedOn(t, c, "Connection: close")
		await(t, h.ends, "the upstream connection to close")
		if n := len(h.heads); n != 1 {
			t.Errorf("the upstream read %d request heads, want the first alone", n)
		}
		r.finish()
	})
	t.Run("an upstream that closes mid-upload without answering resets the client, the rest never sent", func(t *testing.T) {
		h, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) { c.Close() })
		c := r.dial()
		bounded(t, c)
		head := "POST /up HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 4000000\r\n\r\n"
		// The upstream may close, and the client be reset, before any of these writes is done.
		_, werr := io.WriteString(c, head+strings.Repeat("a", 4000000)+keptGet("/second", r.run.Addr()))
		_, rerr := io.ReadAll(c)
		if !isReset(werr) && !isReset(rerr) {
			t.Errorf("the client's write ended %v, its read %v; want a reset", werr, rerr)
		}
		tr := r.finish()
		if len(tr.Lines) != 1 || len(h.heads) != 1 {
			t.Errorf("%d lines, %d request heads at the upstream; want the upload's alone", len(tr.Lines), len(h.heads))
		}
		l := lineFor(t, tr, "POST", "/up")
		if b := l.ReqBody; l.Status != (trace.Status{Failure: trace.Reset}) || b == nil || b.Len != 4000000 {
			t.Errorf("the upload recorded with status %+v, body %+v; want reset and the body cut", l.Status, b)
		}
	})
	t.Run("an early answer to an upload ends the client's connection, the rest never sent", func(t *testing.T) {
		rest := make(chan []byte, 1)
		_, r := hostileRun(t, func(c net.Conn, br *bufio.Reader, _ int) {
			// Answered once the client's first write has come through, so that write is never cut.
			if _, err := io.CopyN(io.Discard, br, 40000); err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 401 Unauthorized\r\nContent-Length: 4\r\n\r\nnope")
			b, _ := io.ReadAll(br)
			rest <- b
		})
		c := r.dial()
		head := "POST /up HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 100000\r\n\r\n"
		send(t, c, head+strings.Repeat("a", 40000))
		bounded(t, c)
		br := bufio.NewReader(c)
		if got := frameOne(t, br, "POST"); !strings.HasPrefix(string(got), "HTTP/1.1 401") {
			t.Fatalf("the early answer %q", got)
		}
		_, _ = io.WriteString(c, strings.Repeat("a", 60000)+keptGet("/second", r.run.Addr()))
		if _, err := io.ReadAll(br); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("the client's connection was kept after the early answer")
		}
		if b := await(t, rest, "the upstream connection to close"); bytes.Contains(b, []byte("/second")) {
			t.Error("the request after the early answer reached the upstream")
		}
		tr := r.finish()
		if len(tr.Lines) != 1 {
			t.Errorf("%d lines, want the upload's alone", len(tr.Lines))
		}
		l := lineFor(t, tr, "POST", "/up")
		if b := l.ReqBody; l.Status != (trace.Status{Code: 401}) || b == nil || b.Len != 100000 || !b.Truncated {
			t.Errorf("the upload recorded with status %+v, body %+v; want 401 and the body cut", l.Status, b)
		}
	})
}

// refusing stands, among the addresses dials reaches, for one that refuses the connection. A port freed for the
// purpose could be taken again by any listener before the dial.
const refusing = ""

// dials reaches each address in turn, one connection each.
func dials(addrs ...string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	var n atomic.Int64
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		i := int(n.Add(1)) - 1
		if i >= len(addrs) {
			i = len(addrs) - 1
		}
		if addrs[i] == refusing {
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addrs[i])
	}
}

func TestRunEnd(t *testing.T) {
	t.Run("Stop closes a connection that waits for its next request", func(t *testing.T) {
		r := newRig(t, script(), nil)
		c := r.sent(keptGet("/redfish/v1/", r.run.Addr()))
		frameOne(t, bufio.NewReader(c), "GET")
		r.cancel()
		if e, ok := r.wait(); !ok || e.code != 0 {
			t.Fatalf("with a client idle the run ended %v (%d, %v), want 0", ok, e.code, e.err)
		}
		closedOn(t, c, "Stop")
	})
	t.Run("a run that reaches its upstream once, a dial before refused, exits 0", func(t *testing.T) {
		once := setup(t, script())
		once.proxy.Dial = dials(refusing, once.bmc.Addr())
		once.start()
		if _, err := once.exchange(get("/redfish/v1/", once.run.Addr())); !isReset(err) {
			t.Errorf("the first request: %v, want a reset", err)
		}
		okExchange(t, once, get("/redfish/v1/", once.run.Addr()))
		once.finish()
	})
	t.Run("a handshake that fails after the certificate is shown pins nothing", func(t *testing.T) {
		r := setup(t, script())
		mine, theirs := selfSigned(t), selfSigned(t)
		forged := tls.Certificate{Certificate: theirs.Certificate, PrivateKey: mine.PrivateKey}
		impostor := newHostile(t, forged, func(net.Conn, *bufio.Reader, int) {})
		r.proxy.Dial = dials(impostor.ln.Addr().String(), r.bmc.Addr())
		r.start()
		if _, err := r.exchange(get("/redfish/v1/Systems", r.run.Addr())); !isReset(err) {
			t.Errorf("a request to the impostor: %v, want a reset", err)
		}
		okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
		tr := r.finish()
		wantStatus(t, tr, "GET", "/redfish/v1/Systems", trace.Status{Failure: trace.TLS})
	})
}

func TestUnstoredBodies(t *testing.T) {
	t.Run("a body whose sidecar cannot be made is recorded with that reason, and the run exits 10", func(t *testing.T) {
		r := newRig(t, script(answer("GET", "/redfish/v1/Body", 200, `{"a":1}`)), nil)
		testkit.Must(t, os.WriteFile(r.out+"/bodies", nil, 0o600))
		okExchange(t, r, get("/redfish/v1/Body", r.run.Addr()))
		tr, e := r.stop()
		want := &trace.Body{Len: 7, SHA256: sum([]byte(`{"a":1}`)), Reason: trace.ReasonError}
		if b := lineFor(t, tr, "GET", "/redfish/v1/Body").RespBody; !reflect.DeepEqual(b, want) {
			t.Errorf("respBody %+v, want %+v", b, want)
		}
		wantExit(t, e, 10)
	})
}

func TestEmptyAnswers(t *testing.T) {
	t.Run("a 204, a 304 and an answer to HEAD record a body of length 0 and no sidecar; an empty 401 keeps its own",
		func(t *testing.T) {
			typed := wire.Header{Name: "Content-Type", Value: "application/json"}
			r := newRig(t, script(answer("POST", "/redfish/v1/Reset", 204, "", typed), answer("GET", "/redfish/v1/Same", 304, ""),
				answer("GET", "/redfish/v1/Denied", 401, "")), nil)
			for _, raw := range []string{request("POST", "/redfish/v1/Reset", r.run.Addr(), "{}"),
				get("/redfish/v1/Same", r.run.Addr()), request("HEAD", "/redfish/v1/Systems", r.run.Addr(), ""),
				get("/redfish/v1/Denied", r.run.Addr())} {
				okExchange(t, r, raw)
			}
			tr := r.finish()
			for _, q := range []struct{ method, path string }{{"POST", "/redfish/v1/Reset"}, {"GET", "/redfish/v1/Same"},
				{"HEAD", "/redfish/v1/Systems"}} {
				l := lineFor(t, tr, q.method, q.path)
				want := &trace.Body{Len: 0, SHA256: sum(nil)}
				for _, f := range l.RespHeaderList {
					if strings.EqualFold(string(f.Name), "Content-Type") {
						want.Type = f.Value
					}
				}
				if !reflect.DeepEqual(l.RespBody, want) {
					t.Errorf("%s %s: respBody %+v, want %+v", q.method, q.path, l.RespBody, want)
				}
				if _, err := os.Stat(fmt.Sprintf("%s/bodies/%d.resp", r.out, l.Seq)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s %s: a sidecar was made (%v)", q.method, q.path, err)
				}
			}
			checkBody(t, r.out, "response", lineFor(t, tr, "GET", "/redfish/v1/Denied").RespBody, "")
		})
}

func TestEarlyAnswerDeparture(t *testing.T) {
	// early runs an upload the upstream answers 401 once 40000 of its 100000 bytes are in, sending 4 of the
	// answer's 10 body bytes, then the other 6 when more is closed; upClosed reports the upstream connection's end.
	early := func(t *testing.T, more <-chan struct{}) (r *rig, c net.Conn, upClosed <-chan struct{}) {
		t.Helper()
		closed := make(chan struct{})
		h := newHostile(t, selfSigned(t), func(c net.Conn, br *bufio.Reader, _ int) {
			defer close(closed)
			if _, err := io.CopyN(io.Discard, br, 40000); err != nil {
				return
			}
			if _, err := io.WriteString(c, "HTTP/1.1 401 Unauthorized\r\nContent-Length: 10\r\n\r\nnope"); err != nil {
				return
			}
			if more != nil {
				<-more
				_, _ = io.WriteString(c, "-nope")
				_, _ = io.WriteString(c, "!")
			}
			_, _ = io.Copy(io.Discard, br)
		})
		r = hostileRig(t, h)
		c = r.dial()
		head := "POST /up HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 100000\r\n\r\n"
		send(t, c, head+strings.Repeat("a", 40000))
		return r, c, closed
	}
	// upTo reads from br until the answer so far ends with want.
	upTo := func(t *testing.T, br *bufio.Reader, want string) {
		t.Helper()
		var got []byte
		for !bytes.HasSuffix(got, []byte(want)) {
			b, err := br.ReadByte()
			if err != nil {
				t.Fatalf("the answer after %q: %v", got, err)
			}
			got = append(got, b)
		}
	}
	t.Run("a client that writes a little and leaves while an early answer is part sent has its upstream closed",
		func(t *testing.T) {
			r, c, upClosed := early(t, nil)
			bounded(t, c)
			upTo(t, bufio.NewReader(c), "nope")
			send(t, c, strings.Repeat("b", 1000))
			c.Close()
			await(t, upClosed, "the upstream closed once the client left")
			r.finish()
		})
	t.Run("a client that stays gets the early answer whole, its upstream kept until the answer is done", func(t *testing.T) {
		more := make(chan struct{})
		r, c, upClosed := early(t, more)
		bounded(t, c)
		br := bufio.NewReader(c)
		upTo(t, br, "nope")
		send(t, c, strings.Repeat("b", 1000))
		close(more)
		upTo(t, br, "-nope!")
		closedOn(t, c, "the early answer done")
		await(t, upClosed, "the upstream closed once the answer was done")
		r.finish()
	})
}

func TestInterimBeforeBody(t *testing.T) {
	t.Run("a 102 Processing before the body is whole lets the rest through: the body recorded whole, then the 201",
		func(t *testing.T) {
			const sent, size = 40000, 100000
			_, r := hostileRun(t, func(c net.Conn, br *bufio.Reader, _ int) {
				if _, err := io.CopyN(io.Discard, br, sent); err != nil {
					return
				}
				if _, err := io.WriteString(c, "HTTP/1.1 102 Processing\r\n\r\n"); err != nil {
					return
				}
				if _, err := io.CopyN(io.Discard, br, size-sent); err != nil {
					return
				}
				_, _ = io.WriteString(c, "HTTP/1.1 201 Created\r\nContent-Length: 2\r\n\r\nok")
			})
			c := r.dial()
			bounded(t, c)
			head := "POST /up HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Length: 100000\r\nConnection: close\r\n\r\n"
			send(t, c, head+strings.Repeat("a", sent))
			interim := make([]byte, len("HTTP/1.1 102 Processing\r\n\r\n"))
			if _, err := io.ReadFull(c, interim); err != nil {
				t.Fatalf("the 102: %v", err)
			}
			got, err := talk(t, c, strings.Repeat("a", size-sent))
			if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 201 ")) {
				t.Fatalf("the answer after the 102: %q (%v)", got, err)
			}
			tr := r.finish()
			l := lineFor(t, tr, "POST", "/up")
			if b := l.ReqBody; l.Status != (trace.Status{Code: 201}) || b == nil || b.Stored != size || b.Truncated {
				t.Errorf("status %+v, body %+v; want 201 and the body whole", l.Status, b)
			}
		})
}
