// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// accepted listens on p and hands over the first connection accepted.
func accepted(t *testing.T, p *stubbmc.Pipes) (net.Listener, <-chan net.Conn) {
	t.Helper()
	ln, err := p.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conns := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			conns <- c
		}
	}()
	return ln, conns
}

func TestPipes(t *testing.T) {
	t.Run("a dial reaches a listener at its address, and is refused where none listens", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var p stubbmc.Pipes
			ln, conns := accepted(t, &p)
			if _, err := p.Listen(ln.Addr().String()); !errors.Is(err, syscall.EADDRINUSE) {
				t.Errorf("a second listener at %s: %v, want the address in use", ln.Addr(), err)
			}
			c, err := p.Dial(t.Context(), "tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			server := <-conns
			defer server.Close()
			go func() { _, _ = io.WriteString(c, "ping") }()
			if got := readN(t, server, 4); got != "ping" {
				t.Errorf("the listener's end read %q, want ping", got)
			}
			if _, err := p.Dial(t.Context(), "tcp", "127.0.0.1:65000"); !errors.Is(err, syscall.ECONNREFUSED) {
				t.Errorf("a dial where nothing listens: %v, want refused", err)
			}
			ln.Close()
			if _, err := p.Dial(t.Context(), "tcp", ln.Addr().String()); !errors.Is(err, syscall.ECONNREFUSED) {
				t.Errorf("a dial after the listener closed: %v, want refused", err)
			}
			if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
				t.Errorf("Accept after Close: %v, want net.ErrClosed", err)
			}
		})
	})

	t.Run("an end closed after SetLinger(0) resets the other; one closed plainly ends its stream", func(t *testing.T) {
		for _, linger := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				var p stubbmc.Pipes
				ln, conns := accepted(t, &p)
				c, err := p.Dial(t.Context(), "tcp", ln.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				server := <-conns
				if linger {
					if err := server.(interface{ SetLinger(int) error }).SetLinger(0); err != nil {
						t.Fatal(err)
					}
				}
				server.Close()
				_, rerr := c.Read(make([]byte, 1))
				_, werr := c.Write([]byte("x"))
				if reset := errors.Is(rerr, syscall.ECONNRESET) && errors.Is(werr, syscall.ECONNRESET); reset != linger {
					t.Errorf("linger 0 %v: read %v, write %v; want a reset on both only after linger 0", linger, rerr, werr)
				}
				if !linger && rerr != io.EOF {
					t.Errorf("after a plain close: read %v, want EOF", rerr)
				}
			})
		}
	})

	t.Run("a stub started on pipes keeps its address through a refusal window", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var p stubbmc.Pipes
			s := stubbmc.New(&stubbmc.Script{Refuse: []stubbmc.Window{{From: time.Second, For: time.Second}}}, clock.Real())
			if err := s.StartOn(&p); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			began := time.Now()
			for _, c := range []struct {
				at      time.Duration
				refused bool
			}{{0, false}, {time.Second, true}, {2 * time.Second, false}} {
				time.Sleep(time.Until(began.Add(c.at)))
				synctest.Wait()
				conn, err := p.Dial(t.Context(), "tcp", s.Addr())
				if refused := errors.Is(err, syscall.ECONNREFUSED); refused != c.refused || !refused && err != nil {
					t.Fatalf("at %v: dial error %v, want refused = %v", c.at, err, c.refused)
				}
				if err == nil {
					tc := tls.Client(conn, insecure)
					if err := tc.Handshake(); err != nil {
						t.Fatalf("at %v: handshake %v", c.at, err)
					}
					tc.Close()
				}
			}
		})
	})
}
