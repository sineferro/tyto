// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
)

// Engine is one surface's sessions, and what answers its datagrams. Handle is one listener's to call, one datagram at a
// time: a listener that takes the place of another waits for the other's last call before its own first. Counts and End may be
// called at any time and from any goroutine, a Handler and Accounts included.
type Engine struct {
	cfg      settings
	accounts Accounts
	clk      clock.Clock

	// mu guards what follows. Handle holds it except while it calls a Handler or Accounts.
	mu       sync.Mutex
	rand     *stream
	sessions []*session // in the order they opened
	setups   []*setup   // in the order they began
	dropped  Dropped
}

// New is an engine with no sessions. It copies what it keeps of cfg, and wraps ErrConfig where cfg cannot be served, or where
// there are no accounts or no clock.
func New(cfg Config, accounts Accounts, clk clock.Clock) (*Engine, error) {
	if accounts == nil {
		return nil, refused("no accounts")
	}
	if clk == nil {
		return nil, refused("no clock")
	}
	s, err := newSettings(cfg)
	if err != nil {
		return nil, err
	}
	return &Engine{cfg: s, accounts: accounts, clk: clk, rand: newStream(cfg.Seed)}, nil
}

// maxDatagram is the longest datagram that is read, and maxSetups the most logins kept.
const (
	maxDatagram = 1024
	maxSetups   = 64
)

// call is what Handle is doing for one datagram. Its methods run with the engine's lock held unless they say otherwise.
type call struct {
	e        *Engine
	from     netip.AddrPort
	datagram []byte
	now      time.Time // as the lock was last taken
}

// Handle is the datagram to send back to from in answer to the one that came from there, or nil for none. It keeps no part of
// datagram, nor of what it returns. A request whose session ends while it runs is answered all the same.
func (e *Engine) Handle(from netip.AddrPort, datagram []byte) []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := &call{e: e, from: from, datagram: datagram, now: e.expire()}
	return c.route()
}

// outside runs f with the lock let go, which is how a Handler and Accounts are called: they may call End and Counts. When it
// takes the lock back it forgets what ran out of time meanwhile, whether Counts did so first or not. A session or a setup
// that the caller had found may be gone.
func (c *call) outside(f func()) {
	c.e.mu.Unlock()
	defer func() {
		c.e.mu.Lock()
		c.now = c.e.expire()
	}()
	f()
}

// drop counts a datagram that is not answered.
func (c *call) drop(counter *uint64) []byte {
	*counter++
	return nil
}

// expire forgets what has been idle for the timeout, and gives the time. Nothing else does, since the engine arms no timer.
func (e *Engine) expire() time.Time {
	now := e.clk.Now()
	e.sessions = slices.DeleteFunc(e.sessions, func(s *session) bool { return now.Sub(s.last) >= e.cfg.timeout })
	e.setups = slices.DeleteFunc(e.setups, func(s *setup) bool { return now.Sub(s.created) >= e.cfg.timeout })
	return now
}

// End closes every session and forgets every setup. A login that Handle has under way opens no session. What was counted
// as dropped stays counted.
func (e *Engine) End() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessions, e.setups = nil, nil
}

// Counts is what the engine holds now and what it has dropped.
func (e *Engine) Counts() Counts {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire()
	unfinished := 0
	for _, s := range e.setups {
		if !s.over {
			unfinished++
		}
	}
	return Counts{Sessions: len(e.sessions), Setups: unfinished, Dropped: e.dropped}
}

// Counts are an engine's numbers.
type Counts struct {
	Sessions int
	Setups   int // those that are not over
	Dropped  Dropped
}

// Dropped counts the datagrams that were not answered, by the first rule each broke. An ASF ping that asks for no answer
// breaks none, and nor does a RAKP Message 3 that reports an error.
type Dropped struct {
	Malformed uint64 // not a datagram of at most 1024 bytes, or one that breaks its format
	Unserved  uint64 // an RMCP class, an IPMI 1.5 session, a payload type or a responder that is not served
	Session   uint64 // of no open session
	Integrity uint64 // not protected as its session, or with a code its keys do not give
	Sequence  uint64 // a sequence number outside the window, or seen before
}
