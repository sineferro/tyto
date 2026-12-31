// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/sineferro/libhootl/clock"
	proto "github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/view/fault"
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
	// What follows is the goroutine's alone that calls the engine.
	in   *datagram // what is being answered
	came uint64    // its arrival
	// restarts are those of the surface as it was last asked whether it answers, and process what ended gave then.
	restarts int
	process  uint64
	fault    int // the id of the fault that its request met
	delays   delays
	// rebooted has a word once the controller was reset, of which a surface that is up tells nothing.
	rebooted chan struct{}
	// serving ends as the life stops being served, and has a write over IPMI that waits for its turn give up.
	serving context.Context
	console console
	peer    *datagram // where serial over LAN streams to
	lost    uint64    // the characters of it that the engine had lost
}

// ipmiOf is the IPMI that l serves of mo, as made has it, or nil for a level that serves none. Its engine draws from seed, which
// is the life's own, and it goes stale with what freeze gives.
func (n *Node) ipmiOf(l *life, mo *model, made *blueprint.Composition, seed []byte, clk clock.Clock,
	freeze func() *controller.Frozen) (*ipmiLife, error) {
	set := mo.ipmi()
	if set == nil {
		return nil, nil
	}
	v := &ipmiLife{ladder: mo.ladder(answerer.BMC), delays: delays{clk: clk}, rebooted: make(chan struct{}, 1),
		console: console{mo.m, consoleOf(mo.pl, string(answerer.BMC), set)}}
	var surface platform.Surface
	if sl := mo.pl.Sets[string(answerer.BMC)].Capabilities.SurfaceLife; sl != nil && sl.IPMI != nil {
		surface, v.stated = *sl.IPMI, true
	}
	revision := made.Revision
	v.surface = surf.New(clk, surface, func() any {
		return staleIPMI{freeze(), v.console.frozen()}
	}, nil)
	cfg := made.IPMI
	v.serves(&cfg, set, n.IPMIAddr)
	cfg.Seed, cfg.Handlers = framing.Seed(seed, "ipmi"), ipmiHandlers()
	cfg.Table = func(may func() error) ipmi.Table {
		t := ipmiTable{IPMITable: l.ctl.IPMITable(v.serving, may), revision: revision}
		if kept, stale := v.surface.Copy(); stale {
			t.IPMITable, t.stale = t.Stale(kept.(staleIPMI).Frozen), true
		}
		return t
	}
	cfg.Came = func(c proto.Command, inSession bool) (f ipmi.Fault, served bool) {
		if !answering(v.surface.Request(v.restarts).State) {
			return f, false
		}
		f, v.fault, _ = fault.Match(n.faults, func(f ipmi.Fault) bool { return f.Matches(c, inSession) })
		return f, true
	}
	cfg.Later = func(d time.Duration, answer func(bool) []byte) {
		if !v.delays.add(d, v.process, v.in, answer) {
			n.faults.Unapply(v.fault)
		}
	}
	cfg.Opened = func(sessions int) bool { return answering(v.surface.Connected(sessions)) }
	cfg.Ran = func(r ipmi.Ran) {
		e := controller.IPMILogEntry{At: r.At, IPMIRequest: controller.IPMIRequest{Channel: r.Channel, Session: r.Session,
			Privilege: uint8(r.Level), NetFn: r.Command.NetFn, Command: r.Command.Number, Length: r.Length,
			Fault: string(r.Fault)}}
		if !r.Lost {
			e.Code = &r.Code
		}
		l.ctl.IPMI().LogRequest(e, v.came)
	}
	// The sessions are a process's: they end with each restart of the surface, and as the controller ends them.
	cfg.Ended = func() uint64 {
		_, ended := l.ctl.IPMILAN()
		return processOf(ended, v.surface.Status())
	}
	var err error
	if v.engine, err = ipmi.New(cfg, ipmiAccounts{n}, clk); err != nil {
		return nil, blueprint.RefuseIPMI(err)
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
	if v := n.lifeNow().ipmi; v != nil {
		return v.surface
	}
	return n.unserved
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
	defer caught(func() { n.crash(l, ipmiSurface); err = nil })
	d := g.door(n.index).(*door)
	defer context.AfterFunc(ctx, func() { d.Close() })()
	l.ipmi.serving = ctx
	defer l.ipmi.delays.stop()
	for {
		changed := l.ipmi.surface.Changed() // taken first, or a change as the delays are looked at is missed
		if !l.answerDelayed(n.index, ctx) {
			return nil
		}
		next, on, served := n.stream(ctx, l)
		if !served {
			return nil
		}
		on[3], on[4] = changed, l.ipmi.rebooted
		due := l.ipmi.delays.due(next)
		if !next.IsZero() {
			crashPoint(n.index, "ipmi-streaming")
		}
		c, err := d.next(due, on)
		switch {
		case errors.Is(err, errDue):
			continue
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
		if !l.answerDelayed(n.index, ctx) { // what is due goes first, and what a process held that ended leaves its room
			d.Return(in)
			return nil
		}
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

// answer has the engine of l answer the datagram in.
func (l *life) answer(index int, in *datagram) {
	v := l.ipmi
	v.in, v.came = in, l.ctl.Arrival()
	crashPoint(index, "ipmi")
	if !l.answersIPMI() {
		crashPoint(index, "ipmi-dropped")
		return
	}
	out := v.engine.Handle(in.from, in.b)
	v.remember()
	if out != nil {
		_, _ = in.Write(out) // an answer that is lost is asked for again
	}
}

// answerDelayed has the engine of l answer what a latency held back until now, and drop what it held back of a process that
// has ended. It says whether l is served still.
func (l *life) answerDelayed(index int, ctx context.Context) bool {
	v := l.ipmi
	for {
		l.answersIPMI()
		w, ok := v.delays.next(v.process)
		if !ok {
			return true
		}
		leave, ok := l.door.enter(nil)
		if !ok {
			return false
		}
		if ctx.Err() != nil {
			leave()
			return false
		}
		v.in, v.came = w.in, l.ctl.Arrival()
		out := w.answer(l.answersIPMI())
		v.remember()
		if out != nil {
			_, _ = w.in.Write(out)
		} else {
			crashPoint(index, "ipmi-dropped")
		}
		leave()
	}
}

// answersIPMI says whether l answers IPMI now, which nothing does while the surface is stuck or the controller answers nothing.
func (l *life) answersIPMI() bool {
	on, ended := l.ctl.IPMILAN()
	st := l.ipmi.surface.Status()
	l.ipmi.restarts, l.ipmi.process = st.Restarts, processOf(ended, st)
	return on && answering(st.State) && !l.hung()
}

// processOf counts the processes of IPMI that have ended, of a controller that ended so many and of a surface.
func processOf(ended uint64, st surf.Status) uint64 {
	return ended + uint64(st.Restarts) //nolint:gosec // a count is never negative
}

// answering says whether a surface in the state answers, as the machine is or as it was.
func answering(s surf.State) bool { return s == surf.Up || s == surf.Stale }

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
