// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// gate keeps a surface's socket open across its node's lives: one goroutine accepts on it, and hands each connection,
// or error, to the life serving. A connection made while the node restarts waits for its next life.
//
// It also keeps the socket as the surface it serves says. While the surface is stuck it takes no connection from the
// socket, so that the kernel completes the handshakes of the clients that come, and no more, and nothing reads them. While
// the surface is crashed or restarting it closes the listener and keeps the port with a socket that does not listen, so
// that clients are refused and no other listener takes the port; it listens again when the surface is up. A surface
// restarted while the listener stayed open loses its backlog the same way. Where it cannot keep the port, it takes each
// connection and resets it.
//
// The IPMI socket's connections are its datagrams, each one by itself. They are taken while the surface is stuck too, and
// dropped by the life, as nothing is to answer them once it is up.
type gate struct {
	addr    net.Addr // the port the socket is bound to, which it keeps
	conns   chan accepted
	shut    chan struct{}
	poked   chan struct{}
	wg      sync.WaitGroup
	surface func() *surf.Surface                 // the surface of the life serving, nil for none
	hold    func(ln net.Listener) (*held, error) // keeps the port that ln leaves as it closes
	again   func(addr net.Addr) (net.Listener, error)
	failed  func() // is called when the port cannot be listened on again
	unheld  func() // is called when the port cannot be kept while the surface refuses
	index   int    // the node's, for the test's hook
	hook    string // goes before each unit the hook is told of
	drains  bool   // it takes connections while the surface is stuck

	mu    sync.Mutex
	of    *surf.Surface // the surface seen is of
	seen  surf.Status   // the state the socket was last made to suit
	moved chan struct{} // closed, and replaced, each time seen changes
	done  chan struct{} // closed once the gate has ended
}

type accepted struct {
	c   net.Conn
	err error
	// The surface it was taken from the socket for, nil for one given back, and the restarts that had counted.
	of       *surf.Surface
	restarts int
}

func newGate(ln net.Listener, index int, surface func() *surf.Surface, failed, unheld func()) *gate {
	return (&gate{surface: surface, failed: failed, unheld: unheld, index: index,
		hold:  func(ln net.Listener) (*held, error) { return holdPort(ln.Addr()) },
		again: func(addr net.Addr) (net.Listener, error) { return listenShared("tcp", addr.String()) }}).open(ln)
}

// packetGate is the gate of a node's IPMI socket.
func packetGate(ln net.Listener, index int, surface func() *surf.Surface, failed, unheld func()) *gate {
	return (&gate{surface: surface, failed: failed, unheld: unheld, index: index, hook: "ipmi-", drains: true,
		hold: func(ln net.Listener) (*held, error) {
			p, ok := ln.(packets)
			if !ok {
				return nil, errHold
			}
			return holdPackets(p.UDPConn)
		},
		again: func(addr net.Addr) (net.Listener, error) {
			pc, err := listenPackets(addr.String())
			if err != nil {
				return nil, err
			}
			return packets{pc}, nil
		}}).open(ln)
}

func (g *gate) open(ln net.Listener) *gate {
	g.addr, g.conns, g.shut, g.poked = ln.Addr(), make(chan accepted), make(chan struct{}), make(chan struct{}, 1)
	g.moved, g.done = make(chan struct{}), make(chan struct{})
	g.wg.Go(func() { g.run(ln) })
	return g
}

// at tells the test's hook of the gate being at unit.
func (g *gate) at(unit string) { crashPoint(g.index, g.hook+unit) }

func (g *gate) close() {
	close(g.shut)
	g.wg.Wait()
}

// settle waits until the socket suits the state s is in, which the gate sees to by itself: whoever changed the state
// leaves no time between its change and the socket's, where it waits, as the node clock's step does. It returns at once
// where the gate serves another surface, whose socket s does not decide, and once the gate has ended.
func (g *gate) settle(s *surf.Surface) {
	for {
		// What the gate saw is read before the surface's state. Read after it, a state the gate saw in between would make
		// this wait for a move the gate had already made.
		g.mu.Lock()
		of, seen, moved := g.of, g.seen, g.moved
		g.mu.Unlock()
		g.at("comparing")
		want := s.Status()
		if g.surface() != s || of == s && same(seen, want) {
			return
		}
		g.at("settling")
		select {
		case <-moved:
		case <-g.done:
			return
		}
	}
}

// same says whether a and b are one state of a surface.
func same(a, b surf.Status) bool {
	return a.State == b.State && a.Restarts == b.Restarts
}

// saw notes that the socket suits the state now of s.
func (g *gate) saw(s *surf.Surface, now surf.Status) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.of, g.seen = s, now
	close(g.moved)
	g.moved = make(chan struct{})
}

// poke has the gate look at its surface again: the life serving has changed.
func (g *gate) poke() { nudge(g.poked) }

// nudge leaves a word in ch, which holds one, unless one that was not yet taken is there: that says the same.
func nudge(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// acceptor is one listener's accepting goroutine. refusing is set before stop is closed for a surface that refuses, so
// that what it holds then is reset; any other close is the node's, and closes it plainly.
type acceptor struct {
	g        *gate
	ln       net.Listener
	out      chan accepted
	stop     chan struct{}
	refusing atomic.Bool
}

func (a *acceptor) run() {
	drop := func(c net.Conn) {
		if c == nil {
			return
		}
		if a.refusing.Load() {
			https.Abort(c)
			return
		}
		c.Close()
	}
	for {
		c, err := a.ln.Accept()
		a.g.at("accepted")
		if err == nil && !a.g.drains {
			acceptedAt(c.LocalAddr())
		}
		select {
		case <-a.stop:
			drop(c)
			return
		default:
		}
		select {
		case a.out <- accepted{c: c, err: err}:
		case <-a.stop:
			drop(c)
			return
		}
		if errors.Is(err, net.ErrClosed) {
			return
		}
	}
}

func (g *gate) run(ln net.Listener) {
	var (
		cur     *acceptor // nil while the port is held, or once it cannot be listened on again
		holding *held
		pend    accepted
		has     bool
		dead    bool
		unheld  bool          // the port could not be kept for the refusal under way
		of      *surf.Surface // the surface last seen, and the restarts it had counted
		count   int
	)
	listening := func(l net.Listener) {
		a := &acceptor{g: g, ln: l, out: make(chan accepted), stop: make(chan struct{})}
		cur = a
		g.wg.Go(a.run)
	}
	listening(ln)
	defer func() {
		close(g.done)
		if cur != nil {
			close(cur.stop)
			cur.ln.Close()
		}
		if holding != nil {
			holding.Close()
		}
		if has && pend.c != nil {
			pend.c.Close()
		}
	}()
	for {
		var changed <-chan struct{}
		now := surf.Status{State: surf.Up}
		s := g.surface()
		if s != nil {
			changed = s.Changed()
			now = s.Status()
		}
		g.at("suiting")
		// A surface restarted while its listener stayed open, its stuck state ending within one step of the clock, lost
		// the clients it had not yet read: its listener goes, with them, and comes back, as a crashed surface's does.
		restarted := s == of && now.Restarts != count
		of, count = s, now.Restarts
		down := now.State == surf.Crashed || now.State == surf.Restarting
		refuse := down || restarted
		if refuse && has && pend.c != nil {
			https.Abort(pend.c)
			has = false
		}
		if refuse && cur != nil && !unheld {
			if h, err := g.hold(cur.ln); err == nil {
				cur.refusing.Store(true)
				close(cur.stop)
				cur.ln.Close()
				cur, holding = nil, h
			} else if down {
				unheld = true
				g.unheld()
			}
		}
		if !down {
			unheld = false
		}
		if cur == nil && !dead && !down {
			l, err := g.again(g.addr)
			if err != nil {
				g.failed()
				dead, pend, has = true, accepted{err: ErrListen}, true
			} else {
				holding.Close()
				holding = nil
				listening(l)
			}
		}
		g.saw(s, now)
		var recv <-chan accepted
		var send chan<- accepted
		switch {
		case has: // the life holds one that meets a stuck surface itself
			send = g.conns
		case cur != nil && (g.drains || now.State != surf.Stuck):
			recv = cur.out
		}
		select {
		case a := <-recv:
			g.at("taken")
			pend, has = a, true
			pend.of, pend.restarts = of, count
		case send <- pend:
			has = false
			if errors.Is(pend.err, net.ErrClosed) || dead {
				return
			}
		case <-changed:
		case <-g.poked:
		case <-g.shut:
			return
		}
	}
}

// door is one life's listener on a gate: closing it ends that life's accepts, not the socket.
func (g *gate) door(index int) net.Listener {
	return &door{g: g, index: index, shut: make(chan struct{})}
}

type door struct {
	g     *gate
	index int
	shut  chan struct{}
	once  sync.Once
	took  accepted // the last that Accept gave
}

// errDue is what next gives where a word comes first.
var errDue = errors.New("node: due before a connection came")

func (d *door) Accept() (net.Conn, error) { return d.next(nil, wakes{}) }

// next is Accept until a word comes on due or one of on, of which each may be nil.
func (d *door) next(due <-chan time.Time, on wakes) (net.Conn, error) {
	crashPoint(d.index, d.g.hook+"accept")
	select {
	case a := <-d.g.conns:
		crashPoint(d.index, d.g.hook+"handed")
		d.took = a
		return a.c, a.err
	case <-due:
		return nil, errDue
	case <-on[0]:
		return nil, errDue
	case <-on[1]:
		return nil, errDue
	case <-on[2]:
		return nil, errDue
	case <-on[3]:
		return nil, errDue
	case <-on[4]:
		return nil, errDue
	case <-d.shut:
		return nil, net.ErrClosed
	}
}

func (d *door) Took() (https.Surface, int) { return d.took.of, d.took.restarts }

// Return hands a connection the life took but never served back to the gate, for the next life to answer.
func (d *door) Return(c net.Conn) {
	go func() {
		select {
		case d.g.conns <- accepted{c: c}:
		case <-d.g.shut:
			c.Close()
		}
	}()
}

func (d *door) Close() error {
	d.once.Do(func() { close(d.shut) })
	return nil
}

func (d *door) Addr() net.Addr { return d.g.addr }

// each gives take each thing that comes to g, on the node of index, until ctx ends or the socket is lost.
func (g *gate) each(ctx context.Context, index int, take func(net.Conn)) error {
	d := g.door(index).(*door)
	defer context.AfterFunc(ctx, func() { d.Close() })()
	for {
		c, err := d.Accept()
		switch {
		case errors.Is(err, net.ErrClosed):
			return nil
		case errors.Is(err, ErrListen):
			return err
		case err != nil:
			if !pause(ctx, livesClock(), readPause) {
				return nil
			}
			continue
		}
		if ctx.Err() != nil {
			d.Return(c)
			return nil
		}
		take(c)
	}
}
