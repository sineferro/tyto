// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"math"
	"net/netip"
	"slices"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// SOL is what serial over LAN is served of: the serial console of a computer, which is the machine's. A session that activates
// it has what the host writes from then on, and types to the host.
type SOL struct {
	// Console is the console as the surface shows it now. It is asked for each time, and it and what it gives are called as a
	// Handler is.
	Console func() Console
	// Port is the UDP port that the surface is served at.
	Port func() uint16
	// Send sends a datagram that answers none. It is called as a Handler is, from Handle and Stream alone, and keeps no part of
	// the datagram. One that Handle sends goes out before what Handle returns.
	Send func(to netip.AddrPort, datagram []byte)
	// BitRate is the console's, by its number in IPMI, 6 to 10. The default, 0, tells of none.
	BitRate uint8
}

// Console is the serial console of a computer.
type Console interface {
	// Output is what the host wrote after its first after bytes, as far as it is kept, in memory that the engine may keep,
	// where that starts, and a channel closed once there is more, nil where there never is.
	Output(after uint64) (b []byte, from uint64, more <-chan struct{})
	// Type types b to the host whole or not at all, and says whether the host took it, and whether it runs.
	Type(b []byte) (took, running bool)
	// Running says whether the host runs as the surface shows it, and gives a channel closed once that may have changed, nil
	// where it never does.
	Running() (on bool, changed <-chan struct{})
}

// payload is serial over LAN as a session activated it. It lasts while that session is open and the engine holds it. Only Handle
// and Stream touch what it has.
type payload struct {
	s    *session
	next uint64 // the place in the host's output of the first byte that is in no packet yet
	// since is when the first byte that waits was seen, zero while none waits, and overrun whether some were lost before it.
	since   time.Time
	overrun bool

	number uint8 // of the last packet with output
	// out is that packet until it is acknowledged, nil for none. It is sent again as it was: a console takes what it has of the
	// same number for what it took already.
	out     *rmcp.SOL
	retries int       // how often it was sent again, but for once at the console's word
	due     time.Time // when it is next, or else is given up
	held    bool      // the console asked for it to wait

	heard  uint8    // the number of the console's last packet, 0 before any
	answer rmcp.SOL // to that
	off    bool     // the console was last told that the host is off
}

// active is the payload that is active, nil for none. It goes with its session, however that ended.
func (e *Engine) active() *payload {
	if e.sol != nil && !slices.Contains(e.sessions, e.sol.s) {
		e.sol = nil
	}
	return e.sol
}

// send sends a packet of the payload of s, with the lock let go.
func (c *call) send(s *session, m rmcp.SOL) {
	b := c.e.sealed(s, m)
	c.outside(func() { c.e.cfg.sol.Send(s.from, b) })
}

// sealed is the datagram of a packet of s. Neither step can fail, as its fields are in their bounds and it has no more than
// MaxSOLData characters.
func (e *Engine) sealed(s *session, m rmcp.SOL) []byte {
	return e.seal(s, rmcp.PayloadSOL, bytesOf(m.MarshalBinary()))
}

// deactivate ends the payload that is active. Its console is told where that is so configured, unless it is its own command that
// ends it: a console that waits for an answer may take whatever comes first for it.
func (c *call) deactivate() {
	p := c.e.active()
	c.e.sol = nil
	if c.e.cfg.notices && p.s != c.by {
		c.send(p.s, rmcp.SOL{Status: rmcp.SOLNACK | rmcp.SOLDeactivating})
	}
}

// serial takes a packet of the payload of s, and answers it unless it is one that no answer is for.
func (c *call) serial(s *session, b []byte) []byte {
	e := c.e
	m, err := rmcp.ParseSOL(b)
	p := e.active()
	switch {
	case err != nil:
		return c.drop(&e.dropped.Malformed)
	case p == nil || p.s != s:
		return c.drop(&e.dropped.Unserved)
	}
	p.acknowledged(m, c.now)
	again := m.Sequence != 0 && m.Sequence == p.heard
	if again && p.answer.Status&rmcp.SOLNACK == 0 {
		return e.sealed(s, p.answer)
	}
	// Fifteen numbers go round, of which the half behind the last one heard are of packets that were late.
	const numbers = 15
	if m.Sequence != 0 && p.heard != 0 && (m.Sequence+numbers-p.heard)%numbers > numbers/2 {
		return c.drop(&e.dropped.Sequence)
	}
	if m.Status&rmcp.SOLFlushOutbound != 0 && !again {
		p.out, p.since, p.overrun = nil, time.Time{}, false
		c.outside(func() { _, p.next, _ = e.cfg.sol.Console().Output(math.MaxUint64) })
	}
	if m.Sequence == 0 {
		return nil
	}
	p.heard, p.answer = m.Sequence, rmcp.SOL{Acked: m.Sequence}
	c.outside(func() { p.answer.Accepted, p.answer.Status = e.typed(m.Data) })
	return e.sealed(s, p.answer)
}

// typed types data to the host, and gives how many of its characters were taken and the status that says so: all or none, since a
// console may drop the rest of a packet that was taken in part. A host that is off loses them, which is told where that is so
// configured. It is called without the lock.
func (e *Engine) typed(data []byte) (n, status uint8) {
	console := e.cfg.sol.Console()
	took, running := false, true
	if len(data) <= math.MaxUint8 {
		took, running = console.Type(data)
	}
	if e.cfg.notices {
		if on, _ := console.Running(); !on {
			status = rmcp.SOLUnavailable
		}
	}
	if took || len(data) == 0 || !running && !e.cfg.notices {
		return uint8(len(data)), status //nolint:gosec // it fits a byte, or nothing took it
	}
	return 0, status | rmcp.SOLNACK
}

// acknowledged takes what m says of the packet that is out. One that it does not take whole goes out again at once.
func (p *payload) acknowledged(m rmcp.SOL, now time.Time) {
	if p.out == nil || m.Acked != p.out.Sequence || int(m.Accepted) > len(p.out.Data) {
		return
	}
	switch {
	case m.Status&rmcp.SOLNACK != 0:
		p.held = true
	case int(m.Accepted) == len(p.out.Data):
		p.out = nil
	default:
		p.held, p.retries, p.due = false, -1, now
	}
}

// Stream sends what is due of the payload that is active, and gives when there is next something to send, zero for never, and
// the channels of which any says that there may be before. It is to be called again then, and after each call of Handle, by
// the one who calls that. It arms no timer.
func (e *Engine) Stream() (next time.Time, wakes [2]<-chan struct{}) {
	if e.cfg.sol == nil {
		return next, wakes
	}
	access := e.channel()
	e.lock()
	defer e.mu.Unlock()
	c := &call{e: e, now: e.expire(), access: access}
	c.review()
	p := e.active()
	if p == nil {
		return next, wakes
	}
	var (
		how     ipmitable.SOLSettings
		running = true
		waits   []byte
		from    uint64
		ended   uint64
	)
	c.outside(func() {
		how = e.cfg.table(nil).SOL()
		console := e.cfg.sol.Console()
		if e.cfg.notices {
			running, wakes[1] = console.Running()
		}
		waits, from, wakes[0] = console.Output(p.next)
		ended = e.processes() // last, as what was read may have waited for what ended the session, which then gets nothing
	})
	if e.over(ended); e.active() != p {
		return time.Time{}, [2]<-chan struct{}{}
	}
	if from > p.next {
		e.lost += from - p.next
		p.next, p.overrun = from, true
	}
	if p.off == running {
		p.off = !running
		m := rmcp.SOL{Status: rmcp.SOLNACK}
		if p.off {
			m.Status |= rmcp.SOLUnavailable
		}
		c.send(p.s, m)
	}
	for e.active() == p {
		m := p.step(e, how, &waits, c.now)
		if m == nil {
			return p.wake(how, waits, wakes)
		}
		c.send(p.s, *m)
	}
	return time.Time{}, [2]<-chan struct{}{}
}

// step is the next packet to send now, nil for none. It takes what it sends of waits, the output that is in no packet yet.
func (p *payload) step(e *Engine, how ipmitable.SOLSettings, waits *[]byte, now time.Time) *rmcp.SOL {
	if len(*waits) > 0 && p.since.IsZero() {
		p.since = now
	}
	if p.out != nil {
		if p.held || now.Before(p.due) {
			return nil
		}
		if p.retries < int(how.Retries) {
			p.retries++
			p.due = now.Add(p.pause(how))
			return p.out
		}
		e.lost += uint64(len(p.out.Data))
		p.out = nil
	}
	if len(*waits) == 0 || len(*waits) < min(int(how.Threshold), rmcp.MaxSOLData) && now.Before(p.accumulated(how)) {
		return nil
	}
	n := min(len(*waits), rmcp.MaxSOLData)
	p.number = p.number%15 + 1
	p.out = &rmcp.SOL{Sequence: p.number, Data: (*waits)[:n:n]}
	if p.overrun {
		p.out.Status = rmcp.SOLOverrun
	}
	p.next += uint64(n)
	p.overrun, p.retries, p.held, p.since = false, 0, false, time.Time{}
	p.due = now.Add(p.pause(how))
	*waits = (*waits)[n:]
	return p.out
}

// pause is how long the packet that is out waits for its acknowledgement. Retries without an interval go back to back, and the
// last of them waits a unit, or no console could answer it.
func (p *payload) pause(how ipmitable.SOLSettings) time.Duration {
	n := time.Duration(how.RetryInterval)
	if n == 0 && p.retries >= int(how.Retries) {
		n = 1
	}
	return n * ipmi.SOLRetryUnit
}

// accumulated is when the output that waits has waited for long enough.
func (p *payload) accumulated(how ipmitable.SOLSettings) time.Time {
	return p.since.Add(time.Duration(how.Accumulate) * ipmi.SOLAccumulateUnit)
}

// wake is what Stream gives once nothing is due. More output says nothing while a packet's worth waits for its turn.
func (p *payload) wake(how ipmitable.SOLSettings, waits []byte, wakes [2]<-chan struct{}) (time.Time, [2]<-chan struct{}) {
	if len(waits) >= rmcp.MaxSOLData {
		wakes[0] = nil
	}
	switch {
	case p.out != nil && p.held, p.out == nil && len(waits) == 0:
		return time.Time{}, wakes
	case p.out != nil:
		return p.due, wakes
	}
	return p.accumulated(how), wakes
}

// Streaming is where the console of the payload that is active last spoke from, not valid where none is.
func (e *Engine) Streaming() netip.AddrPort {
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := e.active(); p != nil {
		return p.s.from
	}
	return netip.AddrPort{}
}
