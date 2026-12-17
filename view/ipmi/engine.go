// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
)

// Engine is one surface's sessions, and what answers its datagrams. Handle is one listener's to call, one datagram at a
// time, and Stream is its to call too: a listener that takes the place of another waits for the other's last call before its
// own first. Counts and End may be called at any time and from any goroutine, a Handler and Accounts included.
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
	sol      *payload // nil for none; active says whether it is one still
	lost     uint64   // characters of serial over LAN
	ended    uint64   // what Config.Ended was as the sessions were last ended by it
	// reserved is the reservation of the repository that holds, 0 for none, and reservations the last one given.
	reserved, reservations uint16
	logReserved            logReservation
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

// MaxDatagram is the longest datagram that is read: a longer one is dropped.
const MaxDatagram = 1024

// maxSetups is the most logins kept.
const maxSetups = 64

// call is what Handle is doing for one datagram. Its methods run with the engine's lock held unless they say otherwise.
type call struct {
	e        *Engine
	from     netip.AddrPort
	datagram []byte
	now      time.Time // as the lock was last taken
	access   ipmi.ChannelAccess
	needs    ipmi.Privilege // the level of the command under way
	lun      uint8          // the logical unit that it is for
	silent   bool           // which is not answered, as its session ended before it was carried out
	by       *session       // whose command it is, nil for none
}

// Handle is the datagram to send back to from in answer to the one that came from there, or nil for none. It keeps no part of
// datagram, nor of what it returns. A request whose session ends while it runs is answered all the same, but for a write that
// Table refuses as its session has ended.
func (e *Engine) Handle(from netip.AddrPort, datagram []byte) []byte {
	access := e.channel()
	e.lock()
	defer e.mu.Unlock()
	c := &call{e: e, from: from, datagram: datagram, now: e.expire(), access: access}
	c.review()
	return c.route()
}

// channel is how the channel may be used now. The lock is not held.
func (e *Engine) channel() ipmi.ChannelAccess {
	if e.cfg.table == nil {
		return ipmi.ChannelAccess{Mode: ipmi.ModeAlwaysAvailable | e.cfg.login&modeOfLogin, Limit: e.cfg.limit}
	}
	active, _ := e.cfg.table(nil).Channel()
	return active
}

// review ends each session whose user has no standing any more, and lowers the limit of one whose user or whose channel has
// less. A channel that takes no messages ends serial over LAN. It lets go of the lock to ask.
func (c *call) review() {
	e := c.e
	if len(e.sessions) == 0 {
		return
	}
	open := slices.Clone(e.sessions)
	now := make([]ipmi.Privilege, len(open))
	c.outside(func() {
		for i, s := range open {
			now[i] = s.standing()
		}
	})
	for i, s := range open {
		s.limit = min(s.limit, now[i], c.access.Limit)
		s.level = min(s.level, s.limit)
	}
	e.sessions = slices.DeleteFunc(e.sessions, func(s *session) bool { return s.limit == 0 })
	if c.access.Disabled() {
		c.deactivate()
	}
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

// lock takes the engine's lock, with every session that Config.Ended has ended gone. A login under way as it rises opens a
// session that the next call ends.
func (e *Engine) lock() {
	ended := e.processes()
	e.mu.Lock()
	e.over(ended)
}

// processes is what Config.Ended gives now. The lock is not held.
func (e *Engine) processes() uint64 {
	if f := e.cfg.ended; f != nil {
		return f()
	}
	return 0
}

// over ends the sessions of the processes that had ended as processes gave ended.
func (e *Engine) over(ended uint64) {
	if ended > e.ended { // not the older of two that were asked for at once
		e.sessions, e.setups, e.reserved, e.logReserved, e.ended = nil, nil, 0, logReservation{}, ended
	}
}

// End closes every session and forgets every setup. A login that Handle has under way opens no session. What was counted
// as dropped stays counted.
func (e *Engine) End() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessions, e.setups, e.reserved, e.logReserved = nil, nil, 0, logReservation{}
}

// Counts is what the engine holds now and what it has dropped.
func (e *Engine) Counts() Counts {
	e.lock()
	defer e.mu.Unlock()
	e.expire()
	unfinished := 0
	for _, s := range e.setups {
		if !s.over {
			unfinished++
		}
	}
	return Counts{Sessions: len(e.sessions), Setups: unfinished, Dropped: e.dropped, Lost: e.lost}
}

// Counts are an engine's numbers.
type Counts struct {
	Sessions int
	Setups   int // those that are not over
	Dropped  Dropped
	// Lost is the characters that a host wrote while serial over LAN was active and that no console acknowledged.
	Lost uint64
}

// Dropped counts the datagrams that were not answered, by the first rule each broke. An ASF ping that asks for no answer
// breaks none, and nor does a RAKP Message 3 that reports an error or a packet of serial over LAN without a number.
type Dropped struct {
	Malformed uint64 // not a datagram of at most 1024 bytes, or one that breaks its format
	Unserved  uint64 // an RMCP class, an IPMI 1.5 session, a payload type or a responder that is not served, or
	// serial over LAN that the session has not activated
	Session   uint64 // of no open session
	Integrity uint64 // not protected as its session, or with a code its keys do not give
	Sequence  uint64 // a sequence number outside the window, or seen before, or one of serial over LAN that is late
}
