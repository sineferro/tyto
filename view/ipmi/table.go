// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"errors"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/tyto/controller/ipmitable"
)

// Table is what the commands read and write: the users, the channel's settings, the device, the chassis, its boot options, the
// sensors, the FRU inventory devices, the LAN configuration, the event log, serial over LAN and the OEM commands. Its errors are
// those of ipmitable, which say what is wrong with such a request. Where a write changes nothing it succeeds, but for a
// password that the user has already.
type Table interface {
	Chassis
	Boot
	Sensors
	Inventory
	LAN
	Log
	Serial
	OEM
	Users() ipmitable.UserTable
	// SetName names a user, or takes the user away where the name is empty.
	SetName(id uint8, name string) error
	// SetPassword sets the password of a user, and TestPassword says whether it has it; wide is the size of 20 bytes.
	SetPassword(id uint8, password string, wide bool) error
	TestPassword(id uint8, password string, wide bool) error
	Enable(id uint8, on bool) error
	// SetAccess sets the highest level of a user, zero for no access, and its access bits where they are not nil.
	SetAccess(id uint8, bits *uint8, limit ipmi.Privilege) error
	// Channel is how the channel may be used: now, and once the system is reset.
	Channel() (active, kept ipmitable.ChannelAccess)
	// SetChannel changes both at once; change says whether it wrote the one that is kept, if only to what it was. It gives
	// the one in force as Channel has it with the change made, whatever comes after.
	SetChannel(change func(active, kept *ipmitable.ChannelAccess) bool) (active ipmitable.ChannelAccess, err error)
}

// The completion codes that IPMI fixes for the user and channel commands.
const (
	wrongPassword     = 0x80
	wrongPasswordSize = 0x81
	modeUnserved      = 0x83
)

const (
	// noAccess is how the user commands write the level of a user that has none.
	noAccess = 0x0f
	nameSize = 16 // the bytes of a user name
	// shortPassword and longPassword are the sizes that a password is given in.
	shortPassword, longPassword = 16, 20
	failed                      = 0xff // the completion code of what has no other
)

// The operations of Set User Password.
const (
	disableUser = iota
	enableUser
	setPassword
	testPassword
)

// tableCommands are the commands that Config.Table serves; each of its other parts has a table of commands of its own.
var tableCommands = map[ipmi.Command]entry{
	{NetFn: netFnApp, Number: 0x40}: {ipmi.PrivilegeAdministrator, (*call).setChannelAccess},
	{NetFn: netFnApp, Number: 0x41}: {ipmi.PrivilegeUser, (*call).channelAccess},
	{NetFn: netFnApp, Number: 0x42}: {ipmi.PrivilegeUser, (*call).channelInfo},
	{NetFn: netFnApp, Number: 0x43}: {ipmi.PrivilegeAdministrator, (*call).setUserAccess},
	{NetFn: netFnApp, Number: 0x44}: {ipmi.PrivilegeOperator, (*call).userAccess},
	{NetFn: netFnApp, Number: 0x45}: {ipmi.PrivilegeAdministrator, (*call).setUserName},
	{NetFn: netFnApp, Number: 0x46}: {ipmi.PrivilegeOperator, (*call).userName},
	{NetFn: netFnApp, Number: 0x47}: {ipmi.PrivilegeAdministrator, (*call).setUserPassword},
}

// onlyThisChannel says whether a channel number that a request writes with nothing beside it is the channel served.
func (e *Engine) onlyThisChannel(n byte) bool { return n&0xf0 == 0 && e.thisChannel(n) }

// ask has f ask the table for a session with the lock let go, and gives the code of what it says. Where the session has ended
// meanwhile there is no answer to give.
func (c *call) ask(s *session, f func(t Table) error) uint8 {
	var err error
	may := c.may(s)
	c.outside(func() { err = f(c.e.cfg.table(may)) })
	if errors.Is(err, ipmitable.ErrEnded) {
		c.silent = true
		return failed
	}
	codes := &c.e.cfg.codes
	for _, r := range []struct {
		err  error
		code uint8
	}{{nil, 0}, {ipmitable.ErrLevel, codes.Privilege}, {ipmitable.ErrBusy, codes.Busy}, {ipmitable.ErrState, codes.State},
		{ipmitable.ErrRange, codes.Range}, {ipmitable.ErrNoUser, codes.Absent}, {ipmitable.ErrLength, codes.Length},
		{ipmitable.ErrField, codes.Field},
		{ipmitable.ErrSamePassword, codes.SamePassword}, {ipmitable.ErrPassword, wrongPassword},
		{ipmitable.ErrPasswordSize, wrongPasswordSize}, {ipmitable.ErrInProgress, settingAlready},
		{ipmitable.ErrFull, codes.Full}} {
		if errors.Is(err, r.err) {
			return r.code
		}
	}
	return failed
}

// may gives what judges, whenever it is asked, whether the command under way may still change anything: its session has not
// ended and may still have the level that the command needs.
func (c *call) may(s *session) func() error {
	e, needs, ended := c.e, c.needs, c.e.ended
	return func() error {
		limit := s.standing()
		switch {
		case limit == 0, e.cfg.ended != nil && e.cfg.ended() > ended:
			return ipmitable.ErrEnded
		case min(limit, e.channel().Limit) < needs:
			return ipmitable.ErrLevel
		}
		return nil
	}
}

// channelInfo is Get Channel Info, of a LAN channel with sessions.
func (c *call) channelInfo(_ *session, data []byte) (uint8, []byte) {
	e := c.e
	switch {
	case len(data) != 1:
		return e.cfg.codes.Length, nil
	case !e.onlyThisChannel(data[0]):
		return e.cfg.codes.Field, nil
	}
	const lan, ipmb, multiSession = 4, 1, 0x80
	// The vendor is the IPMI forum's number, for a protocol that it defined itself.
	open := multiSession | byte(len(e.sessions)) //nolint:gosec // at most 63
	return 0, []byte{e.cfg.channel, lan, ipmb, open, 0xf2, 0x1b, 0, 0, 0}
}

// The choices of which setting of a channel a request is of.
const (
	settingKept   = 1
	settingActive = 2
)

// channelAccess is Get Channel Access.
func (c *call) channelAccess(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 2 {
		return e.cfg.codes.Length, nil
	}
	which := data[1] >> 6
	if !e.onlyThisChannel(data[0]) || data[1]&0x3f != 0 || which != settingKept && which != settingActive {
		return e.cfg.codes.Field, nil
	}
	var a ipmitable.ChannelAccess
	code := c.ask(s, func(t Table) error {
		active, kept := t.Channel()
		if a = active; which == settingKept {
			a = kept
		}
		return nil
	})
	if code != 0 {
		return code, nil
	}
	return 0, []byte{a.Mode, byte(a.Limit)}
}

// setChannelAccess is Set Channel Access. Of the access modes a LAN channel has two here: disabled, and always available.
func (c *call) setChannelAccess(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 3 {
		return e.cfg.codes.Length, nil
	}
	mode, ofMode := data[1]&0x3f, data[1]>>6
	limit, ofLimit := ipmi.Privilege(data[2]&0x0f), data[2]>>6
	const reserved = 3
	if !e.onlyThisChannel(data[0]) || data[2]&0x30 != 0 || ofMode == reserved || ofLimit == reserved ||
		ofLimit != 0 && (limit < ipmi.PrivilegeCallback || limit > ipmi.PrivilegeOEM) {
		return e.cfg.codes.Field, nil
	}
	if m := mode & ipmitable.ModeMask; ofMode != 0 && m != ipmitable.ModeDisabled && m != ipmitable.ModeAlwaysAvailable {
		return modeUnserved, nil
	}
	var now ipmitable.ChannelAccess
	code := c.ask(s, func(t Table) (err error) {
		if active, kept := t.Channel(); mode&ipmitable.ModeNoUserAuth != 0 &&
			(ofMode == settingActive && active.Mode&ipmitable.ModeNoUserAuth == 0 ||
				ofMode == settingKept && kept.Mode&ipmitable.ModeNoUserAuth == 0) {
			return ipmitable.ErrField // authentication that is always there can be turned off by no one
		}
		now, err = t.SetChannel(func(active, kept *ipmitable.ChannelAccess) bool {
			settings := map[byte]*ipmitable.ChannelAccess{settingActive: active, settingKept: kept}
			if a := settings[ofMode]; a != nil {
				a.Mode = mode
			}
			if a := settings[ofLimit]; a != nil {
				a.Limit = limit
			}
			return ofMode == settingKept || ofLimit == settingKept
		})
		return err
	})
	if code == 0 && (ofMode == settingActive || ofLimit == settingActive) {
		c.access = now
		c.review() // now, as a reset may put them back before the next datagram
	}
	return code, nil
}

// userOf gives the user of an id, the zero entry for one that has none, and the table; or the code that refuses the id.
func (c *call) userOf(s *session, id uint8) (ipmitable.UserEntry, ipmitable.UserTable, uint8) {
	var users ipmitable.UserTable
	var u ipmitable.UserEntry
	code := c.ask(s, func(t Table) error {
		if users = t.Users(); id == 0 || id > users.Max {
			return ipmitable.ErrRange
		}
		for _, e := range users.Users {
			if e.ID == id {
				u = e
			}
		}
		return nil
	})
	return u, users, code
}

// userAccess is Get User Access.
func (c *call) userAccess(s *session, data []byte) (uint8, []byte) {
	e := c.e
	switch {
	case len(data) != 2:
		return e.cfg.codes.Length, nil
	case !e.onlyThisChannel(data[0]) || data[1]&0xc0 != 0:
		return e.cfg.codes.Field, nil
	}
	u, users, code := c.userOf(s, data[1])
	if code != 0 {
		return code, nil
	}
	const enabled, disabled = 0x40, 0x80
	status, fixed := byte(disabled), byte(1) // the null user's name is fixed too
	if u.Enabled {
		status = enabled
	}
	for _, e := range users.Users {
		if e.Enabled {
			status++
		}
		if e.Fixed {
			fixed++
		}
	}
	limit := byte(u.Limit)
	if limit == 0 {
		limit = noAccess
	}
	return 0, []byte{users.Max, status, fixed, u.Access | limit}
}

// setUserAccess is Set User Access. A limit of the sessions that a user may have is none that is kept here.
func (c *call) setUserAccess(s *session, data []byte) (uint8, []byte) {
	e := c.e
	if len(data) != 3 && len(data) != 4 {
		return e.cfg.codes.Length, nil
	}
	limit := ipmi.Privilege(data[2])
	if !e.thisChannel(data[0]) || data[1]&0xc0 != 0 || limit == 0 || limit > ipmi.PrivilegeOEM && limit != noAccess ||
		len(data) == 4 && data[3] != 0 {
		return e.cfg.codes.Field, nil
	}
	if limit == noAccess {
		limit = 0
	}
	var bits *uint8
	if data[0]&0x80 != 0 {
		bits = new(data[0] & ipmitable.AccessBits)
	}
	return c.ask(s, func(t Table) error { return t.SetAccess(data[1], bits, limit) }), nil
}

// userName is Get User Name. A name over its 16 bytes is cut, and an id that has no user has an empty name.
func (c *call) userName(s *session, data []byte) (uint8, []byte) {
	switch {
	case len(data) != 1:
		return c.e.cfg.codes.Length, nil
	case data[0]&0xc0 != 0:
		return c.e.cfg.codes.Field, nil
	}
	u, _, code := c.userOf(s, data[0])
	if code != 0 {
		return code, nil
	}
	name := make([]byte, nameSize)
	copy(name, u.Name)
	return 0, name
}

// setUserName is Set User Name.
func (c *call) setUserName(s *session, data []byte) (uint8, []byte) {
	if len(data) != 1+nameSize {
		return c.e.cfg.codes.Length, nil
	}
	name := string(bytes.TrimRight(data[1:], "\x00"))
	if data[0]&0xc0 != 0 || bytes.ContainsRune([]byte(name), 0) {
		return c.e.cfg.codes.Field, nil
	}
	return c.ask(s, func(t Table) error { return t.SetName(data[0], name) }), nil
}

// setUserPassword is Set User Password. Enabling or disabling a user needs no password, and takes no notice of one.
func (c *call) setUserPassword(s *session, data []byte) (uint8, []byte) {
	codes := &c.e.cfg.codes
	if len(data) < 2 {
		return codes.Length, nil
	}
	id, wide, operation, password := data[0]&0x3f, data[0]&0x80 != 0, data[1], data[2:]
	if data[0]&0x40 != 0 || operation > testPassword || len(password) > longPassword {
		return codes.Field, nil
	}
	if operation == disableUser || operation == enableUser {
		return c.ask(s, func(t Table) error { return t.Enable(id, operation == enableUser) }), nil
	}
	if wide && len(password) != longPassword || !wide && len(password) != shortPassword {
		return codes.Length, nil
	}
	text := string(bytes.TrimRight(password, "\x00"))
	return c.ask(s, func(t Table) error {
		if operation == testPassword {
			return t.TestPassword(id, text, wide)
		}
		return t.SetPassword(id, text, wide)
	}), nil
}
