// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// setup is a login that has begun. It is over at the first RAKP Message 3 that follows an accepted RAKP Message 1, and is
// kept after that, for a console that asks again.
type setup struct {
	from     netip.AddrPort
	created  time.Time
	console  uint32
	system   uint32 // which becomes the session's id
	suite    ipmi.Suite
	reach    ipmi.Privilege // the highest level the suite and the channel allow
	over     bool
	accepted bool // RAKP Message 1 was, and hand is what it said
	fake     bool // it is of a user that is to pass for one with a wrong password
	hand     rmcp.Handshake
	login    func(right bool) bool // of the user that RAKP Message 1 was answered for
	open     exchange
	rakp1    exchange
	rakp3    exchange
}

// exchange is the last message of a kind that a setup took, and the answer it was given.
type exchange struct{ request, answer []byte }

// again is the answer once more where the datagram is the one it was given to, and nil where it is another.
func (x *exchange) again(datagram []byte) []byte {
	if !bytes.Equal(x.request, datagram) {
		return nil
	}
	return slices.Clone(x.answer)
}

// keep remembers the answer to a request, and gives the answer.
func (x *exchange) keep(request, answer []byte) []byte {
	x.request, x.answer = slices.Clone(request), slices.Clone(answer)
	return answer
}

// setupOf is the setup of the id that began at the address.
func (e *Engine) setupOf(id uint32, from netip.AddrPort) *setup {
	for _, s := range e.setups {
		if s.system == id && s.from == from {
			return s
		}
	}
	return nil
}

// kept says whether a setup is still there, which is to be asked each time the lock was let go.
func (e *Engine) kept(s *setup) bool { return slices.Contains(e.setups, s) }

// newID is an id that no session and no setup has.
func (e *Engine) newID() uint32 {
	for {
		id := e.rand.uint32()
		if id != 0 && e.sessionOf(id) == nil && !slices.ContainsFunc(e.setups, func(s *setup) bool { return s.system == id }) {
			return id
		}
	}
}

// begin keeps a setup, in the place of the oldest that is over, or else of the oldest, where there are too many.
func (e *Engine) begin(s *setup) {
	if len(e.setups) >= maxSetups {
		i := max(0, slices.IndexFunc(e.setups, func(s *setup) bool { return s.over }))
		e.setups = slices.Delete(e.setups, i, i+1)
	}
	e.setups = append(e.setups, s)
}

// offers are the suites offered, each with the highest level of a login with it, whatever the channel allows. It lets go of the
// lock to ask for the levels that a Set gave.
func (c *call) offers() []offered {
	s := &c.e.cfg
	out := slices.Clone(s.suites)
	for i := range out {
		out[i].limit = s.held(out[i])
	}
	if !s.suiteLimits || s.table == nil {
		return out
	}
	var all ipmitable.LANParameters
	c.outside(func() { all = s.table(nil).LANParameters() })
	if set, ok := all[ipmi.LANSuiteLevels]; ok {
		for i := range out {
			out[i].limit = ipmi.Privilege(set.Data[1+i/2] >> (i % 2 * 4) & 0x0f)
		}
	}
	return out
}

// choose is the first suite offered that the request proposes, at the level it asks for, which the channel may keep it below.
// Where it asks for none, it is the first of those that reach the highest level.
func (c *call) choose(offers []offered, m rmcp.OpenRequest) (offered, ipmi.Privilege, bool) {
	var best offered
	var top ipmi.Privilege
	for _, o := range offers {
		if !proposes(m, o.Suite) || o.limit < m.Privilege {
			continue
		}
		if m.Privilege != 0 {
			return o, min(m.Privilege, c.access.Limit), true
		}
		if reach := min(o.limit, c.access.Limit); reach > top {
			best, top = o, reach
		}
	}
	return best, top, top != 0
}

// proposes says whether the request names each algorithm of the suite, or leaves it to the system. Suite 0 is a suite to ask
// for, never one to fall into.
func proposes(m rmcp.OpenRequest, s ipmi.Suite) bool {
	if s.ID == 0 && (len(m.Authentication) == 0 || len(m.Integrity) == 0 || len(m.Confidentiality) == 0) {
		return false
	}
	return (len(m.Authentication) == 0 || slices.Contains(m.Authentication, s.Authentication)) &&
		(len(m.Integrity) == 0 || slices.Contains(m.Integrity, s.Integrity)) &&
		(len(m.Confidentiality) == 0 || slices.Contains(m.Confidentiality, s.Confidentiality))
}

// answerOpen answers an Open Session Request, which begins a setup.
func (c *call) answerOpen(payload []byte) []byte {
	e := c.e
	m, err := rmcp.ParseOpenRequest(payload)
	if err != nil {
		return c.drop(&e.dropped.Malformed)
	}
	offers := c.offers()
	for _, s := range e.setups {
		if !s.over && s.from == c.from {
			if answer := s.open.again(c.datagram); answer != nil {
				return answer
			}
		}
	}
	refuse := func(st rmcp.Status) []byte {
		return message(rmcp.PayloadOpenResponse, rmcp.OpenResponse{Tag: m.Tag, Status: st, ConsoleID: m.ConsoleID})
	}
	suite, level, found := c.choose(offers, m)
	switch {
	case m.ConsoleID == 0:
		return refuse(rmcp.StatusInvalidSessionID) // no packet of a session can be addressed to it
	case m.Privilege > ipmi.PrivilegeOEM:
		return refuse(e.cfg.status.Level)
	case !found:
		return refuse(e.cfg.status.NoSuite)
	case len(e.sessions) >= e.cfg.maxSessions:
		return refuse(e.cfg.status.NoResources)
	}
	s := &setup{from: c.from, created: c.now, console: m.ConsoleID, system: e.newID(), suite: suite.Suite,
		reach: min(suite.limit, c.access.Limit)}
	e.begin(s)
	return s.open.keep(c.datagram, message(rmcp.PayloadOpenResponse, rmcp.OpenResponse{Tag: m.Tag, Privilege: level,
		ConsoleID: s.console, SystemID: s.system, Authentication: suite.Authentication, Integrity: suite.Integrity,
		Confidentiality: suite.Confidentiality}))
}

// account is the user that a name is looked up as at a level, or the status that refuses it. It lets go of the lock to ask.
func (c *call) account(name string, role rmcp.Role) (User, rmcp.Status) {
	var u User
	var access Access
	c.outside(func() { u, access = c.e.accounts.User(name) })
	st := &c.e.cfg.status
	switch {
	case access == AccessDisabled:
		return u, st.Disabled
	case access != AccessGranted || u.Key.IsZero() || u.Login == nil || u.Standing == nil:
		return u, st.UnknownUser
	case !role.NameOnly() && u.Limit != role.Privilege():
		return u, st.UnknownUser
	case u.Limit == 0:
		return u, st.Privilege
	}
	return u, rmcp.StatusOK
}

// tell tells a user's login of how it went, and says whether the user is let in. It tells nothing under a suite without
// authentication, which asks for no password, so that none was shown to be right or wrong. It lets go of the lock.
func (c *call) tell(s *setup, login func(right bool) bool, right bool) bool {
	if s.suite.Authentication != ipmi.AuthenticationNone {
		c.outside(func() { right = login(right) })
	}
	return right
}

// refuseRAKP1 is the RAKP Message 2 that refuses a RAKP Message 1. The console is zero where there is no setup to know it by.
func refuseRAKP1(m rmcp.RAKP1, st rmcp.Status, console uint32) []byte {
	return message(rmcp.PayloadRAKP2, rmcp.RAKP2{Tag: m.Tag, Status: st, ConsoleID: console})
}

// answerRAKP1 answers RAKP Message 1, which says who is logging in. A message that is not the one the setup last took
// replaces it.
func (c *call) answerRAKP1(payload []byte) []byte {
	e := c.e
	m, err := rmcp.ParseRAKP1(payload)
	badName := errors.Is(err, rmcp.ErrNameLength)
	if err != nil && !badName {
		return c.drop(&e.dropped.Malformed)
	}
	gone := refuseRAKP1(m, rmcp.StatusInvalidSessionID, 0)
	s := e.setupOf(m.SystemID, c.from)
	if s == nil {
		return gone
	}
	if answer := s.rakp1.again(c.datagram); answer != nil {
		return answer
	}
	if s.over {
		return gone
	}
	s.accepted = false
	refuse := func(st rmcp.Status) []byte { return s.rakp1.keep(c.datagram, refuseRAKP1(m, st, s.console)) }
	if badName {
		return refuse(e.cfg.status.NameLength)
	}
	if p := m.Role.Privilege(); p == 0 || p > ipmi.PrivilegeOEM {
		return refuse(e.cfg.status.Privilege)
	}
	user, st := c.account(m.User, m.Role)
	if !e.kept(s) {
		return gone
	}
	if s.fake = st != rmcp.StatusOK && e.cfg.hide; s.fake {
		user.Key = e.rand.key()
	} else if st != rmcp.StatusOK {
		return refuse(st)
	}
	s.hand = rmcp.Handshake{Suite: s.suite, ConsoleID: s.console, SystemID: s.system, ConsoleRandom: m.ConsoleRandom,
		SystemRandom: e.rand.block(), SystemGUID: e.cfg.guid, Role: m.Role, User: m.User}
	code, _ := s.hand.RAKP2Code(user.Key) // which refuses only a suite or a name that were checked
	s.accepted, s.login = true, user.Login
	return s.rakp1.keep(c.datagram, message(rmcp.PayloadRAKP2, rmcp.RAKP2{Tag: m.Tag, ConsoleID: s.console,
		SystemRandom: s.hand.SystemRandom, SystemGUID: s.hand.SystemGUID, Code: code}))
}

// rakp4 is the RAKP Message 4 that answers m. The console is zero where there is no setup to know it by.
func rakp4(m rmcp.RAKP3, st rmcp.Status, console uint32, code []byte) []byte {
	return message(rmcp.PayloadRAKP4, rmcp.RAKP4{Tag: m.Tag, Status: st, ConsoleID: console, Code: code})
}

// goneRAKP4 answers a RAKP Message 3 of a setup that is not there, or is over.
func goneRAKP4(m rmcp.RAKP3) []byte { return rakp4(m, rmcp.StatusInvalidSessionID, 0, nil) }

// answerRAKP3 answers RAKP Message 3, by which the console proves that it holds the password. One that reports an error is not
// answered: it ends the setup.
func (c *call) answerRAKP3(payload []byte) []byte {
	e := c.e
	m, err := rmcp.ParseRAKP3(payload)
	if err != nil {
		return c.drop(&e.dropped.Malformed)
	}
	s := e.setupOf(m.SystemID, c.from)
	if m.Status != rmcp.StatusOK {
		c.consoleRefuses(s)
		return nil
	}
	if s == nil {
		return goneRAKP4(m)
	}
	if answer := s.rakp3.again(c.datagram); answer != nil {
		return answer
	}
	if s.over {
		return goneRAKP4(m)
	}
	if !s.accepted {
		return rakp4(m, e.cfg.status.Integrity, s.console, nil)
	}
	return c.judge(s, m)
}

// consoleRefuses ends a setup whose console found the system's code wrong. It is a wrong password where the user was known.
func (c *call) consoleRefuses(s *setup) {
	if s == nil || s.over {
		return
	}
	s.over = true
	if s.accepted && !s.fake {
		c.tell(s, s.login, false)
	}
}

// judge decides a RAKP Message 3 by the account as it is now. A login whose setup goes while the Accounts are asked, by End or
// by the timeout, opens no session.
func (c *call) judge(s *setup, m rmcp.RAKP3) []byte {
	e := c.e
	refuse := func(st rmcp.Status) []byte {
		s.over = true
		return s.rakp3.keep(c.datagram, rakp4(m, st, s.console, nil))
	}
	if s.fake {
		return refuse(e.cfg.status.Integrity)
	}
	user, st := c.account(s.hand.User, s.hand.Role)
	switch {
	case !e.kept(s):
		return goneRAKP4(m)
	case st != rmcp.StatusOK && e.cfg.hide:
		return refuse(e.cfg.status.Integrity)
	case st != rmcp.StatusOK:
		return refuse(st)
	}
	right := s.hand.VerifyRAKP3(m.Code, user.Key) == nil
	in := c.tell(s, user.Login, right)
	switch {
	case !e.kept(s):
		return goneRAKP4(m)
	case !right:
		return refuse(e.cfg.status.Integrity)
	case !in && e.cfg.hide:
		return refuse(e.cfg.status.Integrity)
	case !in:
		return refuse(e.cfg.status.Disabled)
	case len(e.sessions) >= e.cfg.maxSessions:
		return refuse(e.cfg.status.NoResources)
	}
	return c.establish(s, m, user)
}

// establish opens the session of a login that holds, at the level of a user or lower where its limit is.
func (c *call) establish(s *setup, m rmcp.RAKP3, u User) []byte {
	e := c.e
	keys, _ := s.hand.Cipher(u.Key, rmcp.Key{}) // which refuses only a suite or a name that were checked
	code, _ := s.hand.RAKP4Code(u.Key, rmcp.Key{})
	limit := min(s.hand.Role.Privilege(), u.Limit, s.reach)
	e.sessions = append(e.sessions, &session{id: s.system, console: s.console, handle: e.freeHandle(), user: s.hand.User,
		userID: u.ID, level: min(limit, ipmi.PrivilegeUser), limit: limit, from: c.from, last: c.now, cipher: keys,
		standing: u.Standing})
	s.over = true
	answer := s.rakp3.keep(c.datagram, rakp4(m, rmcp.StatusOK, s.console, code))
	if opened := e.cfg.opened; opened != nil {
		answered, open := true, len(e.sessions)
		c.outside(func() { answered = opened(open) })
		if !answered {
			return nil
		}
	}
	return answer
}
