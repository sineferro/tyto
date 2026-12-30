// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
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
	maxDelayed = 256
)

// forwards are the node's sockets for the firmware of its emulated controller: its Redfish connections and its IPMI
// datagrams go to the firmware as they come, untouched, once what a fault holds back or drops is settled. Where the firmware
// answers nothing, the controller's surface is crashed, so a client is refused as at any surface that is down.
type forwards struct {
	conns   *forward.Table
	flows   *forward.Flows // nil for a node with no IPMI socket
	delayed delayedPackets
}

// carry is a connection that came, taken to the firmware once the faults of its connection are done with.
func (e *Controller) carry(ctx context.Context, c net.Conn) {
	faults := e.node.Faults()
	f, id, ok := fault.Match(faults, func(f https.Fault) bool { return f.Method == "" && f.Path == "" })
	switch {
	case ok && f.Kind == https.Reset:
		forward.Abort(c)
		return
	case ok && f.Kind == https.Hang:
		e.hold(ctx, c, faults, id)
		return
	case ok && f.Kind == https.Latency && clock.Wait(ctx, faults.Clock(), f.Delay) != nil:
		forward.Abort(c)
		return
	}
	forward.Splice(ctx, e.node.Clock, c, func(ctx context.Context) (net.Conn, error) { return e.c.Dial(ctx, 443) }, halfOpen)
}

// hold keeps c open for the fault id, reading what the client sends and dropping it, until the client goes, the firmware's
// loss or reset resets it or the node stops.
func (e *Controller) hold(ctx context.Context, c net.Conn, faults *fault.Table, id int) {
	faults.Holds(id, 1)
	defer relayAt("relay-released")
	defer faults.Holds(id, -1)
	defer context.AfterFunc(ctx, func() { forward.Abort(c) })()
	relayAt("relay-held")
	_, _ = io.Copy(io.Discard, c)
	_ = c.Close()
}

// Packet is a datagram that came to the node's IPMI socket, and the way back to who sent it.
type Packet struct {
	From  netip.AddrPort
	Body  []byte
	Reply func([]byte)
}

// Serve takes to the firmware what conns and packets accept, each of which gives take all that comes to a socket of the node's,
// one after another, until its context ends or the socket is lost; packets is nil for a node with no IPMI socket. It ends with
// ctx, or once either socket is lost.
func (e *Controller) Serve(ctx context.Context, conns func(ctx context.Context, take func(net.Conn)) error,
	packets func(ctx context.Context, take func(Packet)) error) error {
	var (
		wg      sync.WaitGroup
		pktsErr error
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if packets != nil {
		wg.Go(func() {
			defer e.fw.delayed.stop()
			if pktsErr = packets(ctx, e.packet); pktsErr != nil {
				cancel()
			}
		})
	}
	var carried sync.WaitGroup
	err := conns(ctx, func(c net.Conn) {
		done, ok := e.fw.conns.Add(c)
		if !ok {
			forward.Abort(c)
			return
		}
		carried.Go(func() {
			defer done()
			e.carry(ctx, c)
		})
	})
	carried.Wait()
	cancel()
	wg.Wait()
	return errors.Join(err, pktsErr)
}

// Splice joins c, a stream of another controller, to the firmware's TCP service at port, untouched, until either side ends,
// the firmware takes nothing for stall or c nothing for as long as a client may. It answers nothing while the firmware does not.
func (e *Controller) Splice(ctx context.Context, c net.Conn, port int, stall time.Duration) {
	forward.Pipe(ctx, e.clk, c, func(ctx context.Context) (net.Conn, error) {
		if e.sf.Status().State != surf.Up {
			return nil, errDown
		}
		far, err := e.c.Dial(ctx, port)
		if err == nil {
			spliced(port)
		}
		return far, err
	}, stall, halfOpen)
}

// packet sends the datagram in to the firmware, as the faults of its datagram say: held back, or sent with its answer lost.
func (e *Controller) packet(in Packet) {
	faults := e.node.Faults()
	f, id, ok := fault.Match(faults, func(f ipmi.Fault) bool { return f.NetFn == nil && f.Command == nil })
	reply := in.Reply
	send := func() { e.fw.flows.Forward(in.From, in.Body, reply) }
	switch {
	case ok && f.Kind == ipmi.FaultDrop:
		reply = nil
		send()
	case ok && f.Kind == ipmi.FaultLatency:
		if !e.fw.delayed.after(faults.Clock(), f.Delay, func() { relayAt("relay-sent"); send() }) {
			faults.Unapply(id)
		}
	default:
		send()
	}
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
