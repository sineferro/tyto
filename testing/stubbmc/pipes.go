// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
)

// Pipes is an in-memory network of net.Pipe connections, for a test in a synctest bubble: a wait on
// a socket is not durably blocking, so it would keep the bubble's clock from moving. It is safe for concurrent use. A dial where
// nothing listens is refused, and a connection the far end resets fails with ECONNRESET, as on TCP.
// Unlike TCP, a close is a reset only after SetLinger(0): closing with bytes unread, which on TCP
// resets, ends the stream cleanly here. Nothing is buffered, so a write waits for the far end to read.
// Its zero value is ready to use.
type Pipes struct {
	mu        sync.Mutex
	listeners map[string]*pipeListener
	ports     int
}

// Listen listens at addr, a host:port; port 0 takes the next one free. It fails with EADDRINUSE for a port in use, and
// closing the listener frees the port.
func (p *Pipes) Listen(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listeners == nil {
		p.listeners = map[string]*pipeListener{}
	}
	if port == "0" {
		for p.listeners[addr] != nil || port == "0" {
			p.ports++
			port = strconv.Itoa(p.ports)
			addr = net.JoinHostPort(host, port)
		}
	} else if p.listeners[addr] != nil {
		return nil, &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}
	}
	l := &pipeListener{p: p, addr: pipeAddr(addr), conns: make(chan net.Conn), done: make(chan struct{})}
	p.listeners[addr] = l
	return l, nil
}

// Dial connects to the listener at addr, once it accepts. It fails with ECONNREFUSED where nothing listens or the
// listener closes first, and with the context's error when ctx ends first. network is used only to word the error.
func (p *Pipes) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	p.mu.Lock()
	l := p.listeners[addr]
	p.mu.Unlock()
	refused := &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	if l == nil {
		return nil, refused
	}
	ours, theirs := net.Pipe()
	link := new(pipeLink)
	client, server := &pipeConn{Conn: ours, link: link, side: 0}, &pipeConn{Conn: theirs, link: link, side: 1}
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, refused
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type pipeListener struct {
	p     *Pipes
	addr  pipeAddr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		l.p.mu.Lock()
		delete(l.p.listeners, string(l.addr))
		l.p.mu.Unlock()
	})
	return nil
}

func (l *pipeListener) Addr() net.Addr { return l.addr }

type pipeAddr string

func (pipeAddr) Network() string  { return "tcp" }
func (a pipeAddr) String() string { return string(a) }

// pipeLink is what both ends of one connection know of each other: which of them reset it.
type pipeLink struct{ reset [2]atomic.Bool }

type pipeConn struct {
	net.Conn
	link   *pipeLink
	side   int
	linger atomic.Bool // SetLinger(0): a close is a reset
	closed atomic.Bool
}

// SetLinger(0) makes the next Close a reset, as it does on a TCP connection.
func (c *pipeConn) SetLinger(sec int) error {
	c.linger.Store(sec == 0)
	return nil
}

func (c *pipeConn) Close() error {
	if c.closed.CompareAndSwap(false, true) && c.linger.Load() {
		c.link.reset[c.side].Store(true)
	}
	return c.Conn.Close()
}

func (c *pipeConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	return n, c.failed("read", err)
}

func (c *pipeConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	return n, c.failed("write", err)
}

// failed is err as TCP would give it: a reset by the far end, once it has gone, is ECONNRESET.
func (c *pipeConn) failed(op string, err error) error {
	if err == nil || c.closed.Load() || !c.link.reset[1-c.side].Load() {
		return err
	}
	if err == io.EOF || err == io.ErrClosedPipe {
		return &net.OpError{Op: op, Net: "tcp", Err: os.NewSyscallError(op, syscall.ECONNRESET)}
	}
	return err
}
