// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient_test

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// loopback is two UDP sockets, near connected to far. The port of far is closed to near until opens is called, yet no one
// else can take it, since far is bound to it and connected elsewhere.
func loopback(t *testing.T) (near, far *net.UDPConn, opens func()) {
	t.Helper()
	far, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { far.Close() })
	if near, err = net.DialUDP("udp4", nil, far.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatal(err)
	}
	return near, far, func() {
		t.Helper()
		raw, err := far.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var failed error
		to := &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: near.LocalAddr().(*net.UDPAddr).Port}
		if err := raw.Control(func(fd uintptr) { failed = syscall.Connect(int(fd), to) }); err != nil || failed != nil {
			t.Fatal(err, failed)
		}
	}
}

// watched tells of each Read of a connection as it begins.
type watched struct {
	net.Conn
	reads   chan struct{}
	reading atomic.Bool
}

func (w *watched) Read(b []byte) (int, error) {
	w.reading.Store(true)
	w.reads <- struct{}{}
	n, err := w.Conn.Read(b)
	if err != nil {
		time.Sleep(time.Millisecond) // room for a Close that does not wait to return first
	}
	w.reading.Store(false)
	return n, err
}

// A closed port is no silence, and the client outlives it, fenced or not.
func TestClosedPort(t *testing.T) {
	near, _, _ := loopback(t)
	c := ipmiclient.New(near, clock.Real(), nil)
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c.Incoming = func([]byte) { t.Error("Incoming is given a refusal") }
	for range 2 {
		wantErr(t, "a closed port", second(c.Ping(ctx)), syscall.ECONNREFUSED)
		c.Fence = !c.Fence
	}
}

// What a datagram sent earlier was refused with says nothing of a port that has opened since, and what came by then stays.
func TestOldRefusal(t *testing.T) {
	near, far, opens := loopback(t)
	w := &watched{Conn: near, reads: make(chan struct{}, 64)}
	c, _, _, ctx := connectedBy(t, w, far, rightLogin, "seed")
	<-w.reads
	if err := c.Send([]byte("?")); err != nil {
		t.Fatal(err)
	}
	<-w.reads // the refusal is handed over once the next Read begins
	opens()
	for _, b := range []string{"one", "two"} {
		if _, err := far.Write([]byte(b)); err != nil {
			t.Fatal(err)
		}
		<-w.reads
	}
	var came []string
	c.Incoming = func(b []byte) { came = append(came, string(b[:min(3, len(b))])) }
	c.Outgoing = func([]byte) [][]byte { return nil }
	wantErr(t, "the first datagram kept", second(c.Ping(ctx)), ipmi.ErrMalformed)
	wantErr(t, "the second", second(c.Ping(ctx)), ipmi.ErrMalformed)
	if !slices.Equal(came, []string{"one", "two"}) {
		t.Errorf("%q came, want what was queued, in order", came)
	}
	c.Outgoing = nil
	if _, err := c.Ping(ctx); err != nil {
		t.Errorf("a ping to the port that has opened: %v", err)
	}
}

// instant is a connection on which answer runs inside each Write, in place of a server.
type instant struct {
	*watched
	answer func([]byte)
}

func (i instant) Write(b []byte) (int, error) { i.answer(b); return len(b), nil }

// What has come is taken ahead of a wait that is over, down to the last of it.
func TestWaitOver(t *testing.T) {
	for range 100 { // a choice between the two would be right now and then
		near, far := net.Pipe()
		w := &watched{Conn: near, reads: make(chan struct{}, 64)}
		clk := clock.NewDriven(time.Unix(0, 0))
		c := ipmiclient.New(instant{w, func(b []byte) {
			d, err := rmcp.Decode(b, 99)
			if err != nil {
				t.Error(err)
				return
			}
			<-w.reads
			for _, tag := range []uint8{1, 0} { // another's answer, then the right one
				pong, err := rmcp.Encode(rmcp.Pong{Tag: d.(rmcp.Ping).Tag + tag})
				if err != nil {
					t.Error(err)
				}
				if _, err := far.Write(pong); err != nil {
					t.Error(err)
				}
				<-w.reads
			}
			clk.Advance(10 * time.Second)
		}}, clk, nil)
		came := 0
		c.Incoming = func([]byte) { came++ }
		if _, err := c.Ping(t.Context()); err != nil || came != 2 {
			t.Fatalf("a ping that was answered before its wait was over: %v, after %d datagrams", err, came)
		}
		c.Close()
		far.Close()
	}
}

// A context that has ended ends a call even where a datagram is there to take, and leaves the datagram.
func TestEndedContext(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	w := &watched{Conn: near, reads: make(chan struct{}, 64)}
	c := ipmiclient.New(w, clock.NewDriven(time.Unix(0, 0)), nil)
	defer c.Close()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	<-w.reads
	for range 20 { // a choice between the two would be right now and then
		if _, err := far.Write([]byte("?")); err != nil {
			t.Fatal(err)
		}
		<-w.reads
		wantErr(t, "a call whose context has ended", second(c.Receive(ended)), context.Canceled)
		if b, err := c.Receive(t.Context()); err != nil || string(b) != "?" {
			t.Fatalf("the datagram after it: %q, %v", b, err)
		}
	}
}

// late is a connection whose Write ends the context of the call, and whose deadline then takes its time to be set.
type late struct {
	net.Conn
	cancel    func()
	deadlines chan time.Time
}

func (l *late) Write(b []byte) (int, error) { l.cancel(); return len(b), nil }

func (l *late) SetWriteDeadline(d time.Time) error {
	if !d.IsZero() {
		time.Sleep(time.Millisecond)
	}
	l.deadlines <- d
	return nil
}

func TestDeadlineCleared(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	ctx, cancel := context.WithCancel(t.Context())
	l := &late{Conn: near, cancel: cancel, deadlines: make(chan time.Time, 2)}
	c := ipmiclient.New(l, clock.Real(), nil)
	defer c.Close()
	wantErr(t, "a call whose context ends as it sends", second(c.Ping(ctx)), context.Canceled)
	if <-l.deadlines; !(<-l.deadlines).IsZero() {
		t.Error("the connection is left with a deadline in the past")
	}
}

// The context bounds a call that cannot send, and the client can send once it is over.
func TestBlockedSend(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	c := ipmiclient.New(near, clock.Real(), nil)
	defer c.Close()
	ctx, cancel := context.WithCancel(t.Context())
	c.Outgoing = func(b []byte) [][]byte { cancel(); return [][]byte{b} }
	wantErr(t, "a call that is blocked as it sends", second(c.Ping(ctx)), context.Canceled)
	read := make(chan error, 1)
	go func() { read <- second(far.Read(make([]byte, 99))) }()
	if err := c.Send([]byte("?")); err != nil {
		t.Errorf("a datagram sent after it: %v", err)
	}
	if err := <-read; err != nil {
		t.Error(err)
	}
}

// Several answers to several datagrams do not keep a server from reading the next.
func TestAnsweredTwiceOver(t *testing.T) {
	c, s, p, _, ctx := loggedIn(t)
	c.Outgoing = func(b []byte) [][]byte { return [][]byte{b, []byte("?"), ping(t), ping(t)} }
	p.alters(func(answer []byte) [][]byte { return [][]byte{answer, answer} })
	if _, err := s.Command(ctx, app, getDevice); err != nil {
		t.Error(err)
	}
}

func ping(t *testing.T) []byte {
	t.Helper()
	b, err := rmcp.Encode(rmcp.Ping{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Close returns once the connection is no longer read.
func TestCloseEndsReader(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	w := &watched{Conn: near, reads: make(chan struct{}, 64)}
	c := ipmiclient.New(w, clock.Real(), nil)
	<-w.reads
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	if w.reading.Load() || len(w.reads) != 0 {
		t.Error("the connection is still read")
	}
}

// Close ends the reader also when it holds a datagram that there is no more room for.
func TestCloseFull(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	c := ipmiclient.New(near, clock.Real(), nil)
	for range 65 {
		if _, err := far.Write([]byte("?")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(time.Millisecond) // the reader may get as far as the hand-over, and the test holds if it does not
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

// A fence ends the wait of a call by the server's order of answering, on a clock that no one moves.
func TestFence(t *testing.T) {
	for _, over := range []string{"pipe", "UDP"} {
		t.Run(over, func(t *testing.T) {
			var near, far net.Conn
			if near, far = net.Pipe(); over == "UDP" {
				n, f, opens := loopback(t)
				opens()
				near, far = n, f
			}
			c, p, clk, ctx := connectedBy(t, near, far, rightLogin, "seed")
			c.Fence = true
			s, err := c.Login(ctx, rightLogin)
			if err != nil {
				t.Fatal(err)
			}
			p.took(6)
			run := func() error { return second(s.Command(ctx, app, getDevice)) }
			// requests alters the answers to all but the pings.
			requests := func(f func([]byte) [][]byte) {
				p.alters(func(answer []byte) [][]byte {
					if _, ok := decodedPong(answer); ok {
						return [][]byte{answer}
					}
					return f(answer)
				})
			}
			again := func(answer []byte) []byte { // the same response in a packet of its own
				p.sent++
				return p.seal(p.sent, p.must(p.last.MarshalBinary()))
			}
			other := func([]byte) []byte { return p.must(rmcp.Encode(rmcp.Packet{Payload: []byte{1}})) }
			for _, tc := range []struct {
				name string
				gets func([]byte) [][]byte
				want error
			}{
				{"answered", func(a []byte) [][]byte { return [][]byte{a} }, nil},
				{"dropped", func([]byte) [][]byte { return nil }, ipmiclient.ErrSilent},
				{"answered twice", func(a []byte) [][]byte { return [][]byte{a, again(a)} }, ipmiclient.ErrAnswer},
				{"repeated", func(a []byte) [][]byte { return [][]byte{a, a} }, rmcp.ErrSequence},
				{"another's", func(a []byte) [][]byte { return [][]byte{other(a)} }, ipmiclient.ErrAnswer},
				{"between another's", func(a []byte) [][]byte { return [][]byte{other(a), a, other(a)} }, nil},
				{"malformed first", func(a []byte) [][]byte { return [][]byte{{1}, a} }, ipmi.ErrMalformed},
			} {
				requests(tc.gets)
				wantErr(t, tc.name, run(), tc.want)
				requests(func(a []byte) [][]byte { return nil })
				wantErr(t, "silence after "+tc.name, run(), ipmiclient.ErrSilent)
			}
			p.alters(nil)
			p.took(2 * 2 * 7)
			wantErr(t, "a refusal", second(s.Command(ctx, 0x2e, 1)), ipmiclient.CompletionError(0xc1))
			if _, err := c.Ping(ctx); err != nil {
				t.Errorf("a ping: %v", err)
			}
			if clk.Waiters() != 0 {
				t.Error("a timer is left armed")
			}

			all := p.took(4)
			pings := map[uint8]bool{}
			for _, b := range all[1:] {
				if d, ok := decoded(t, b).(rmcp.Ping); ok {
					pings[d.Tag] = true
				}
			}
			if len(pings) != 3 {
				t.Errorf("%d tags among three pings", len(pings))
			}
			c.Outgoing = func(b []byte) [][]byte {
				if _, ok := decoded(t, b).(rmcp.Ping); ok {
					t.Error("Outgoing is given the fence")
				}
				return nil
			}
			wantErr(t, "a datagram that Outgoing drops", run(), ipmiclient.ErrSilent)
			p.took(1)
		})
	}
}

func decodedPong(b []byte) (rmcp.Pong, bool) {
	d, _ := rmcp.Decode(b, 1024)
	pong, ok := d.(rmcp.Pong)
	return pong, ok
}

// Without its pong a fence leaves the wait to the clock, which tells what came before.
func TestFenceUnanswered(t *testing.T) {
	c, s, p, clk, ctx := loggedIn(t)
	c.Fence = true
	run := func() error { return second(s.Command(ctx, app, getDevice)) }
	p.alters(func([]byte) [][]byte { return nil })
	wantErr(t, "nothing", unanswered(t, clk, c.Wait, run), ipmiclient.ErrSilent)
	for len(p.answered) != 0 {
		<-p.answered
	}
	p.alters(func(answer []byte) [][]byte {
		if pong, ok := decodedPong(answer); ok { // the answer is handed over once another datagram has been read
			return [][]byte{p.must(rmcp.Encode(rmcp.Pong{Tag: pong.Tag + 1}))}
		}
		return [][]byte{answer}
	})
	done := make(chan error, 1)
	go func() { done <- run() }()
	<-p.answered
	<-p.answered
	clk.Advance(c.Wait)
	if err := <-done; err != nil {
		t.Errorf("an answer without a pong: %v", err)
	}
}

// A prompt call has its answer from a server that goes down with it, and a pong that comes late is nothing to a later call.
func TestPrompt(t *testing.T) {
	c, s, p, clk, ctx := loggedIn(t)
	c.Fence, c.Prompt = true, true
	run := func() error { return second(s.Command(ctx, app, getDevice)) }
	var late []byte
	p.alters(func(answer []byte) [][]byte {
		if _, ok := decodedPong(answer); ok {
			late = answer
			return nil
		}
		return [][]byte{answer}
	})
	if err := run(); err != nil {
		t.Errorf("an answer without a pong: %v", err)
	}
	for range 3 + 2 { // the login's, the command and its fence, past which late is the test's
		<-p.answered
	}
	p.alters(func(answer []byte) [][]byte {
		if _, ok := decodedPong(answer); ok {
			return [][]byte{late, answer}
		}
		return nil
	})
	wantErr(t, "silence before a late pong", run(), ipmiclient.ErrSilent)
	if clk.Waiters() != 0 {
		t.Error("a timer is left armed")
	}
}
