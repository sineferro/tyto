// SPDX-License-Identifier: BSD-3-Clause

package forward

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
)

// Flows carries datagrams between clients and the firmware. Each client address has a flow of its own, a socket to the
// firmware, so that what the firmware answers goes back to the client that asked and to no other. A flow ends once it has
// carried nothing for the idle time, and where the table is full the one that has been quiet longest gives way.
type Flows struct {
	clk  clock.Clock
	to   func() *net.UDPAddr
	max  int
	idle time.Duration
	size int // the longest datagram carried

	mu    sync.Mutex
	flows map[netip.AddrPort]*flow
	sweep clock.Timer // armed while a flow is held
	shut  bool
	wg    sync.WaitGroup
}

type flow struct {
	conn    *net.UDPConn
	waiting []func([]byte) // the way back of each datagram sent and not yet answered, oldest first; nil for one lost
	back    func([]byte)   // the way back of the last datagram that had one, for what the firmware sends unasked
	heard   time.Time      // when the firmware last answered, or a datagram came to a flow that waited for none
	last    time.Time
}

const (
	// maxWaiting bounds what a flow remembers of the datagrams the firmware has not answered.
	maxWaiting = 64
	// unanswered is how long a flow waits on with no answer before it takes what waits as never to be answered: a firmware
	// that answers at all does so in well under it, and a client asks again only after about as long. Each answer goes to
	// the oldest that waits, so one never answered would otherwise give every later answer to the datagram before its own.
	unanswered = time.Second
)

// NewFlows is a table of at most max flows to the firmware at the address to gives as each opens, each ending after idle on
// clk, carrying datagrams of at most size bytes.
func NewFlows(clk clock.Clock, to func() *net.UDPAddr, max int, idle time.Duration, size int) *Flows {
	return &Flows{clk: clk, to: to, max: max, idle: idle, size: size, flows: map[netip.AddrPort]*flow{}}
}

// Forward sends b to the firmware on from's flow, which it opens where there is none. Each answer the firmware gives on the
// flow is given to the reply of the oldest datagram not yet answered, so that it leaves as that datagram says; a nil reply
// is a datagram whose answer is lost. What has waited with no answer on the flow for a second is taken as never answered.
// What the firmware sends while none waits, as the console of serial over LAN, is given to the flow's last reply that was
// not nil.
// It says whether b was carried; a datagram longer than the table's size, or one that came after Close, is not.
func (f *Flows) Forward(from netip.AddrPort, b []byte, reply func([]byte)) bool {
	if len(b) > f.size {
		return false
	}
	f.mu.Lock()
	if f.shut {
		f.mu.Unlock()
		return false
	}
	fl, ok := f.flows[from]
	if !ok {
		var err error
		if fl, err = f.open(from); err != nil {
			f.mu.Unlock()
			return false
		}
	}
	now := f.clk.Now()
	fl.last = now
	if len(fl.waiting) > 0 && now.Sub(fl.heard) >= unanswered {
		fl.waiting = nil
	}
	if len(fl.waiting) == 0 {
		fl.heard = now
	}
	if len(fl.waiting) == maxWaiting {
		fl.waiting = fl.waiting[1:]
	}
	fl.waiting = append(fl.waiting, reply)
	if reply != nil {
		fl.back = reply
	}
	conn := fl.conn
	f.mu.Unlock()
	_, err := conn.Write(b)
	return err == nil
}

// open makes the flow of from. It requires f.mu held.
func (f *Flows) open(from netip.AddrPort) (*flow, error) {
	conn, err := net.DialUDP("udp", nil, f.to())
	if err != nil {
		return nil, err
	}
	if len(f.flows) >= f.max {
		f.evict()
	}
	fl := &flow{conn: conn}
	f.flows[from] = fl
	f.wg.Add(1)
	go f.read(from, fl)
	if f.sweep == nil {
		f.sweep = f.clk.AfterFunc(f.idle, f.expire)
	}
	return fl, nil
}

// evict closes the flow quiet longest. It requires f.mu held.
func (f *Flows) evict() {
	var oldest netip.AddrPort
	var at time.Time
	for k, fl := range f.flows {
		if at.IsZero() || fl.last.Before(at) {
			oldest, at = k, fl.last
		}
	}
	f.end(oldest)
}

// end closes the flow of from. It requires f.mu held.
func (f *Flows) end(from netip.AddrPort) {
	if fl, ok := f.flows[from]; ok {
		delete(f.flows, from)
		_ = fl.conn.Close()
	}
}

// read gives what the firmware sends on fl to the client, until the flow ends.
func (f *Flows) read(from netip.AddrPort, fl *flow) {
	defer f.wg.Done()
	buf := make([]byte, f.size+1)
	for {
		n, err := fl.conn.Read(buf)
		if err != nil {
			f.mu.Lock()
			if f.flows[from] == fl {
				f.end(from)
			}
			f.mu.Unlock()
			return
		}
		f.mu.Lock()
		reply := fl.back
		if len(fl.waiting) > 0 {
			reply, fl.waiting = fl.waiting[0], fl.waiting[1:]
		}
		fl.heard = f.clk.Now()
		if f.flows[from] == fl {
			fl.last = fl.heard
		}
		f.mu.Unlock()
		if reply != nil && n <= f.size {
			reply(buf[:n])
		}
	}
}

// expire ends each flow quiet for the idle time, and arms itself again while any is held.
func (f *Flows) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweep = nil
	if f.shut {
		return
	}
	now := f.clk.Now()
	for k, fl := range f.flows {
		if now.Sub(fl.last) >= f.idle {
			f.end(k)
		}
	}
	if len(f.flows) > 0 {
		f.sweep = f.clk.AfterFunc(f.idle, f.expire)
	}
}

// Len is how many flows are held.
func (f *Flows) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.flows)
}

// Drop ends every flow, as the firmware's death ends what it held. A datagram that comes after opens a flow again.
func (f *Flows) Drop() {
	f.mu.Lock()
	for k := range f.flows {
		f.end(k)
	}
	f.mu.Unlock()
}

// Close ends every flow, carries no more and waits for the goroutines of the flows.
func (f *Flows) Close() {
	f.mu.Lock()
	f.shut = true
	for k := range f.flows {
		f.end(k)
	}
	if f.sweep != nil {
		f.sweep.Stop()
		f.sweep = nil
	}
	f.mu.Unlock()
	f.wg.Wait()
}
