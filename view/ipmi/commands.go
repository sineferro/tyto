// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"encoding/binary"
	"slices"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// The completion codes that IPMI fixes, as against those that a configuration may state.
const (
	levelOverLimit   = 0x81
	invalidSessionID = 0x87
	invalidHandle    = 0x88
	payloadUnserved  = 0x80
)

// The commands of the engine's own, all of the application function.
const (
	netFnApp        = ipmi.NetFnApp
	cmdCapabilities = ipmi.CommandAuthenticationCapabilities
	cmdSetLevel     = ipmi.CommandSetPrivilege
	cmdCloseSession = ipmi.CommandCloseSession
	cmdSessionInfo  = 0x3d
	cmdCipherSuites = ipmi.CommandCipherSuites
)

// ownCommands are the commands the engine serves itself. The first two are what a console asks before it has a session.
var ownCommands = map[ipmi.Command]entry{
	{NetFn: netFnApp, Number: cmdCapabilities}: {0, (*call).capabilities},
	{NetFn: netFnApp, Number: cmdCipherSuites}: {0, (*call).cipherSuites},
	{NetFn: netFnApp, Number: cmdSetLevel}:     {ipmi.PrivilegeUser, (*call).setLevel},
	{NetFn: netFnApp, Number: cmdCloseSession}: {ipmi.PrivilegeCallback, (*call).closeSession},
	{NetFn: netFnApp, Number: cmdSessionInfo}:  {ipmi.PrivilegeUser, (*call).sessionInfo},
}

// thisChannel says whether a channel number, as a request writes it, is the channel served: its own number, or the one a
// request is on.
func (e *Engine) thisChannel(n byte) bool { return n&0x0f == 0x0e || n&0x0f == e.cfg.channel }

// modeOfLogin are the bits of the login status that are the channel's mode, in which they have the same places.
const modeOfLogin = ipmitable.ModeNoMessageAuth | ipmitable.ModeNoUserAuth

// capabilities is Get Channel Authentication Capabilities. A request that asks for the IPMI 2.0 data gets it.
func (c *call) capabilities(_ *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 2 {
		return e.cfg.codes.Length, nil
	}
	level := ipmi.Privilege(data[1] & 0x0f)
	if !e.thisChannel(data[0]) || level < ipmi.PrivilegeCallback || level > ipmi.PrivilegeOEM {
		return e.cfg.codes.Field, nil
	}
	types, extended := e.cfg.types, byte(0)
	if data[0]&0x80 != 0 {
		types, extended = types|0x80, 2
	}
	return 0, []byte{e.cfg.channel, types, e.cfg.login&^modeOfLogin | c.access.Mode&modeOfLogin, extended, 0, 0, 0, 0}
}

// cipherSuites is Get Channel Cipher Suites: the records of the suites offered, or the algorithms that they use, 16 bytes to
// an answer.
func (c *call) cipherSuites(_ *session, data []byte) (uint8, []byte) {
	cfg := &c.e.cfg
	switch {
	case len(data) != 3:
		return cfg.codes.Length, nil
	case !c.e.thisChannel(data[0]):
		return cfg.codes.Field, nil
	case data[1]&0x3f > rmcp.PayloadSOL:
		return payloadUnserved, nil
	}
	list := cfg.algorithms
	if data[2]&0x80 != 0 {
		list = cfg.records
	}
	const per = 16
	from := min(int(data[2]&0x3f)*per, len(list))
	return 0, append([]byte{cfg.channel}, list[from:min(from+per, len(list))]...)
}

// setLevel is Set Session Privilege Level. Level zero asks for the level the session has.
func (c *call) setLevel(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 1 {
		return e.cfg.codes.Length, nil
	}
	switch level := ipmi.Privilege(data[0]); {
	case level == 0:
	case level < ipmi.PrivilegeUser || level > ipmi.PrivilegeOEM:
		return e.cfg.codes.Field, nil
	case level > s.limit:
		return levelOverLimit, nil
	default:
		s.level = level
	}
	return 0, []byte{byte(s.level)}
}

// closeSession is Close Session, of a session by its id or by its handle. Any session may close itself, and one below
// administrator may close no other.
func (c *call) closeSession(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 4 && len(data) != 5 {
		return e.cfg.codes.Length, nil
	}
	id, handle := binary.LittleEndian.Uint32(data), uint8(0)
	if len(data) == 5 {
		if id != 0 {
			return e.cfg.codes.Field, nil
		}
		handle = data[4]
	}
	if self := id == s.id || id == 0 && len(data) == 5 && handle == s.handle; !self && s.level < ipmi.PrivilegeAdministrator {
		return e.cfg.codes.Privilege, nil
	}
	target, missing := e.sessionOf(id), byte(invalidSessionID)
	if len(data) == 5 {
		target, missing = e.handleOf(handle), invalidHandle
	}
	if target == nil {
		return missing, nil
	}
	if p := e.active(); p != nil && p.s == target {
		c.deactivate()
	}
	e.sessions = slices.DeleteFunc(e.sessions, func(t *session) bool { return t == target })
	return 0, nil
}

// sessionInfo is Get Session Info, of the session that asks, of the nth, or of one by its handle or its id. A place that is
// free answers with no more than the counts.
func (c *call) sessionInfo(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) == 0 {
		return e.cfg.codes.Length, nil
	}
	var target *session
	switch by := data[0]; {
	case by == 0xff && len(data) == 5:
		if id := binary.LittleEndian.Uint32(data[1:]); id == 0 {
			return invalidSessionID, nil
		} else if target = e.sessionOf(id); target == nil {
			return e.cfg.codes.Field, nil
		}
	case by == 0xfe && len(data) == 2:
		if data[1] == 0 || int(data[1]) > e.cfg.maxSessions {
			return invalidHandle, nil
		} else if target = e.handleOf(data[1]); target == nil {
			return e.cfg.codes.Field, nil
		}
	case by >= 0xfe || len(data) != 1:
		return e.cfg.codes.Length, nil
	case by == 0:
		target = s
	case int(by) <= len(e.sessions):
		target = e.sessions[by-1]
	case int(by) <= e.cfg.maxSessions:
		return 0, e.places(0)
	default:
		return e.cfg.codes.Field, nil
	}
	return 0, e.info(target)
}

// info is what Get Session Info tells of a session: its handle, the places and the sessions there are, its user and level,
// the protocol and channel, and the address, hardware address and port of its console.
func (e *Engine) info(s *session) []byte {
	b := append(e.places(s.handle), s.userID, byte(s.level), 0x10|e.cfg.channel)
	if ip := s.from.Addr().Unmap(); ip.Is4() {
		b = append(b, ip.AsSlice()...)
	} else {
		b = append(b, 0, 0, 0, 0)
	}
	b = append(b, make([]byte, 6)...)
	return binary.LittleEndian.AppendUint16(b, s.from.Port())
}

// places is what Get Session Info starts with: a handle, the places there are and the sessions open, of which there are at
// most 63.
func (e *Engine) places(handle uint8) []byte {
	return []byte{handle, byte(e.cfg.maxSessions), byte(len(e.sessions))} //nolint:gosec // both fit
}
