// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
	"github.com/sineferro/tyto/view/ipmi"
	surf "github.com/sineferro/tyto/view/life"
)

// The bounds of what the node holds for its emulated controller: connections, and the flows and delayed datagrams of IPMI.
const (
	maxRelayed = https.DefaultConns
	halfOpen   = time.Minute // how long a connection may stay open one way, once the other has ended
	maxFlows   = 256
	flowIdle   = time.Minute
)

// forwards are the node's sockets for the firmware of its emulated controller: its Redfish connections and its IPMI
// datagrams go to the firmware as they come, untouched, once what a fault holds back or drops is settled. Where the firmware
// answers nothing, the sockets are the gates' with a surface that is crashed, so a client is refused as at any surface that is
// down.
type forwards struct {
	conns   *forward.Table
	flows   *forward.Flows // nil for a node with no IPMI socket
	delayed delayedPackets
}

// carry is a connection that came, taken to the firmware once the faults of its connection are done with.
func (e *emulatedBMC) carry(ctx context.Context, c net.Conn) {
	n := e.n
	f, id, ok := fault.Match(n.faults, func(f https.Fault) bool { return f.Method == "" && f.Path == "" })
	switch {
	case ok && f.Kind == https.Reset:
		forward.Abort(c)
		return
	case ok && f.Kind == https.Hang:
		e.hold(ctx, c, id)
		return
	case ok && f.Kind == https.Latency && !surf.Wait(ctx, n.faults.Clock(), f.Delay):
		forward.Abort(c)
		return
	}
	forward.Splice(ctx, n.clk, c, func(ctx context.Context) (net.Conn, error) { return e.c.Dial(ctx, 443) }, halfOpen)
}

// hold keeps c open for the fault id, reading what the client sends and dropping it, until the client goes, the firmware's
// loss or reset resets it or the node stops.
func (e *emulatedBMC) hold(ctx context.Context, c net.Conn, id int) {
	e.n.faults.Holds(id, 1)
	defer crashPoint(e.n.index, "relay-released")
	defer e.n.faults.Holds(id, -1)
	defer context.AfterFunc(ctx, func() { forward.Abort(c) })()
	crashPoint(e.n.index, "relay-held")
	_, _ = io.Copy(io.Discard, c)
	_ = c.Close()
}

// serveTCP takes the connections of g to the firmware until ctx ends.
func (e *emulatedBMC) serveTCP(ctx context.Context, g *gate) error {
	d := g.door(e.n.index).(*door)
	defer context.AfterFunc(ctx, func() { d.Close() })()
	var wg sync.WaitGroup
	defer wg.Wait()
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
		done, ok := e.fw.conns.Add(c)
		if !ok {
			forward.Abort(c)
			continue
		}
		wg.Go(func() {
			defer done()
			e.carry(ctx, c)
		})
	}
}

// servePackets takes the datagrams of g to the firmware until ctx ends.
func (e *emulatedBMC) servePackets(ctx context.Context, g *gate) error {
	d := g.door(e.n.index).(*door)
	defer context.AfterFunc(ctx, func() { d.Close() })()
	defer e.fw.delayed.stop()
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
		e.packet(c.(*datagram))
	}
}

// packet sends the datagram in to the firmware, as the faults of its datagram say: held back, or sent with its answer lost.
func (e *emulatedBMC) packet(in *datagram) {
	n := e.n
	f, id, ok := fault.Match(n.faults, func(f ipmi.Fault) bool { return f.NetFn == nil && f.Command == nil })
	reply := func(b []byte) { _, _ = in.Write(b) }
	send := func() { e.fw.flows.Forward(in.from, in.b, reply) }
	switch {
	case ok && f.Kind == ipmi.FaultDrop:
		reply = nil
		send()
	case ok && f.Kind == ipmi.FaultLatency:
		if !e.fw.delayed.after(n.faults.Clock(), f.Delay, func() { crashPoint(n.index, "relay-sent"); send() }) {
			n.faults.Unapply(id)
		}
	default:
		send()
	}
}

// The sockets of a node that emulates its BMC follow its firmware.
func (e *emulatedBMC) surfaces() (redfish, ipmi func() *surf.Surface) {
	now := func() *surf.Surface { return e.sf }
	return now, now
}

// serve takes what comes on the gates to the firmware: the life serves nothing on these sockets.
func (e *emulatedBMC) serve(ctx context.Context, _ *life, gates []*gate, _ https.Limits) error {
	var (
		wg      sync.WaitGroup
		pktsErr error
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if len(gates) > 1 {
		wg.Go(func() {
			if pktsErr = e.servePackets(ctx, gates[1]); pktsErr != nil {
				cancel()
			}
		})
	}
	err := e.serveTCP(ctx, gates[0])
	cancel()
	wg.Wait()
	return errors.Join(err, pktsErr)
}

// delayedPackets are the datagrams that a latency holds back, at most maxDelayed: a timer each, so that none takes a goroutine
// of its own.
type delayedPackets struct {
	mu     sync.Mutex
	timers map[uint64]clock.Timer
	next   uint64
	sends  *sync.WaitGroup // of the timers in timers: each stop waits on its own, so that what is held after it is not waited for
}

// after runs send once d has passed on clk, and says whether there was room for it. One held back no time is sent at
// once: a clock runs a function due already inside AfterFunc, where it would wait on the lock held around it.
func (h *delayedPackets) after(clk clock.Clock, d time.Duration, send func()) bool {
	if d <= 0 {
		send()
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.timers) >= maxDelayed {
		return false
	}
	if h.timers == nil {
		h.timers = map[uint64]clock.Timer{}
	}
	if h.sends == nil {
		h.sends = &sync.WaitGroup{}
	}
	h.next++
	k, sends := h.next, h.sends
	sends.Add(1)
	h.timers[k] = clk.AfterFunc(d, func() {
		defer sends.Done()
		h.mu.Lock()
		_, held := h.timers[k]
		delete(h.timers, k)
		h.mu.Unlock()
		if held {
			send()
		}
	})
	return true
}

// stop drops the datagrams still held back, and waits for the one being sent. Their faults keep their counts, as those of
// requests that a simulated controller's end drops do.
func (h *delayedPackets) stop() {
	h.mu.Lock()
	sends := h.sends
	for k, t := range h.timers {
		delete(h.timers, k)
		if t.Stop() {
			sends.Done()
		}
	}
	h.sends = nil
	h.mu.Unlock()
	if sends != nil {
		sends.Wait()
	}
}
