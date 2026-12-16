// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/view/ipmi"
	surf "github.com/sineferro/tyto/view/life"
)

// ipmiSurface is the word the platform and the operator use for the life of the BMC's IPMI over LAN.
const ipmiSurface = "ipmi"

// ipmiLife is the IPMI over LAN that one life of a node serves: an engine of its own, and the surface that engine's sessions
// live and end with.
type ipmiLife struct {
	engine  *ipmi.Engine
	surface *surf.Surface
	stated  bool             // the set gives the surface a life, so the operator sets and reads it
	ladder  *platform.Ladder // the BMC's, nil for none
	// came is the arrival of the datagram being answered, which the goroutine that calls the engine alone uses.
	came uint64
	// serving ends as the life stops being served, and has a write over IPMI that waits for its turn give up. It is the
	// goroutine's of came too.
	serving context.Context
}

// ipmiOf is the IPMI that l serves of mo, its family's profile p, or nil for a level that serves none. Its engine draws from
// seed, which is the life's own.
func (n *Node) ipmiOf(l *life, mo *model, p profile.IPMI, seed []byte, clk clock.Clock) (*ipmiLife, error) {
	set := mo.ipmi()
	if set == nil {
		return nil, nil
	}
	v := &ipmiLife{ladder: mo.ladder(answerer.BMC)}
	var surface platform.Surface
	if sl := mo.pl.Sets[string(answerer.BMC)].Capabilities.SurfaceLife; sl != nil && sl.IPMI != nil {
		surface, v.stated = *sl.IPMI, true
	}
	v.surface = surf.New(clk, surface, nil, nil)
	cfg := ipmiConfig(p, *set)
	cfg.Seed, cfg.Handlers = seedOf(seed, "ipmi"), ipmiHandlers()
	cfg.Table = func(may func() error) ipmi.Table { return l.ctl.IPMITable(v.serving, may) }
	cfg.Ran = func(r ipmi.Ran) {
		l.ctl.IPMIAnswered(controller.IPMIRequest{At: r.At, Channel: r.Channel, Session: r.Session, Privilege: uint8(r.Level),
			NetFn: r.Command.NetFn, Command: r.Command.Number, Code: r.Code, Length: r.Length}, v.came)
	}
	// The sessions are a process's: they end with each restart of the surface, and as the controller ends them.
	cfg.Ended = func() uint64 {
		_, ended := l.ctl.IPMILAN()
		return ended + uint64(v.surface.Status().Restarts) //nolint:gosec // a count is never negative
	}
	var err error
	if v.engine, err = ipmi.New(cfg, n.ipmiAccounts(p), clk); err != nil {
		return nil, modelRefused(stepIPMI, err)
	}
	return v, nil
}

// servesIPMI says whether the node's tree serves IPMI over LAN at any of its levels, so that the node has a socket for it.
func servesIPMI(r *admission.Resolved) bool {
	return r.Platform() != nil && r.Platform().ServesIPMI(string(answerer.BMC))
}

// ipmiSurfaceNow is the surface the IPMI socket suits: that of the life the node serves now or, at a level that serves no
// IPMI, one that stays crashed, so that the socket's port is kept and refuses.
func (n *Node) ipmiSurfaceNow() *surf.Surface {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.life.ipmi == nil {
		return n.unserved
	}
	return n.life.ipmi.surface
}

// packets is a UDP socket as a gate takes one: what it accepts is the next datagram.
type packets struct{ *net.UDPConn }

func (p packets) Addr() net.Addr { return p.LocalAddr() }

func (p packets) Accept() (net.Conn, error) {
	// One byte over the longest that is read, so that a longer one is not taken for what is left of it.
	b := make([]byte, ipmi.MaxDatagram+1)
	control := make([]byte, 128) // more than the kernel is asked to say of one
	k, said, _, from, err := p.ReadMsgUDPAddrPort(b, control)
	if err != nil {
		return nil, err
	}
	return &datagram{from: from, b: b[:k], pc: p.UDPConn, control: fromAsked(control[:said])}, nil
}

// datagram is one that came, as the connection a gate hands on: reading it gives what came and then the end, and writing to it
// sends the answer. It has all come, and an answer goes at once, so that no deadline can pass.
type datagram struct {
	from    netip.AddrPort
	b       []byte // what is left to read
	pc      *net.UDPConn
	control []byte // has an answer leave from the address this was sent to
}

func (d *datagram) Read(b []byte) (int, error) {
	if len(d.b) == 0 {
		return 0, io.EOF
	}
	k := copy(b, d.b)
	d.b = d.b[k:]
	return k, nil
}

func (d *datagram) Write(b []byte) (int, error) {
	k, _, err := d.pc.WriteMsgUDPAddrPort(b, d.control, d.from)
	return k, err
}

func (d *datagram) Close() error                     { return nil }
func (d *datagram) LocalAddr() net.Addr              { return d.pc.LocalAddr() }
func (d *datagram) RemoteAddr() net.Addr             { return net.UDPAddrFromAddrPort(d.from) }
func (d *datagram) SetDeadline(time.Time) error      { return nil }
func (d *datagram) SetReadDeadline(time.Time) error  { return nil }
func (d *datagram) SetWriteDeadline(time.Time) error { return nil }

// readPause is how long the socket rests after a read that failed, on wall time.
const readPause = 5 * time.Millisecond

// answerIPMI answers the datagrams that come while l is served, one at a time, until ctx ends or the socket is lost. A panic
// in it is l's crash.
func (n *Node) answerIPMI(ctx context.Context, g *gate, l *life) (err error) {
	defer func() {
		if recover() != nil {
			n.crash(l, ipmiSurface)
			err = nil
		}
	}()
	d := g.door(n.index).(*door)
	defer context.AfterFunc(ctx, func() { d.Close() })()
	l.ipmi.serving = ctx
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
		in := c.(*datagram)
		leave, ok := l.door.enter(nil)
		if !ok || ctx.Err() != nil {
			if ok {
				leave()
			}
			d.Return(in)
			return nil
		}
		l.answer(n.index, in)
		leave()
	}
}

// answer has the engine of l answer the datagram in. Nothing answers while the surface is stuck or the controller answers
// nothing.
func (l *life) answer(index int, in *datagram) {
	v := l.ipmi
	v.came = l.ctl.Arrival()
	crashPoint(index, "ipmi")
	if on, _ := l.ctl.IPMILAN(); !on || v.surface.Status().State != surf.Up || l.hung() {
		crashPoint(index, "ipmi-dropped")
		return
	}
	if out := v.engine.Handle(in.from, in.b); out != nil {
		_, _ = in.Write(out) // an answer that is lost is asked for again
	}
}

// hung says whether the controller's load has left all of it stuck, and not its Redfish service alone.
func (l *life) hung() bool {
	if l.ipmi.ladder == nil || l.ipmi.ladder.Scope != platform.ScopeController {
		return false
	}
	st := l.surface.Status()
	return st.State == surf.Stuck && st.Cause.By == surf.ByLoad
}

// IPMIAddr is where the IPMI listener is bound, nil for a node whose platform serves no IPMI over LAN.
func (n *Node) IPMIAddr() net.Addr {
	if n.ipmi == nil {
		return nil
	}
	return n.ipmi.Addr()
}
