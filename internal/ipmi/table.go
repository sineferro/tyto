// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import "errors"

// UserTable is the users of a managed system, as the user commands tell of them.
type UserTable struct {
	Max   uint8 // the highest user id there may be
	Users []UserEntry
}

// UserEntry is a user id that a user has.
type UserEntry struct {
	ID      uint8
	Name    string
	Enabled bool
	Fixed   bool // its name cannot be changed
	Access  uint8
	Limit   Privilege // zero for no access
	NoSOL   bool      // it may not activate serial over LAN
}

// The bits of UserEntry.Access, as Get User Access shows them.
const (
	AccessCallback  uint8 = 1 << 6 // only a callback connection may have more than the callback level
	AccessLink      uint8 = 1 << 5
	AccessMessaging uint8 = 1 << 4
	AccessBits            = AccessCallback | AccessLink | AccessMessaging
)

// ChannelAccess is how a channel may be used.
type ChannelAccess struct {
	Mode  uint8 // an access mode and the bits beside it, as Get Channel Access shows them
	Limit Privilege
}

// The bits of ChannelAccess.Mode, and the access modes that a LAN channel here has.
const (
	ModeNoAlerts        uint8 = 1 << 5
	ModeNoMessageAuth   uint8 = 1 << 4
	ModeNoUserAuth      uint8 = 1 << 3
	ModeMask            uint8 = 7
	ModeDisabled        uint8 = 0
	ModeAlwaysAvailable uint8 = 2
)

// Disabled says whether the channel takes no IPMI message.
func (a ChannelAccess) Disabled() bool { return a.Mode&ModeMask == ModeDisabled }

// Valid says whether a LAN channel may be used so.
func (a ChannelAccess) Valid() bool {
	mode := a.Mode & ModeMask
	return a.Mode < 1<<6 && (mode == ModeDisabled || mode == ModeAlwaysAvailable) &&
		a.Limit >= PrivilegeCallback && a.Limit <= PrivilegeOEM
}

// What is wrong with a request of the user, channel and chassis commands, beyond its form.
var (
	ErrEnded        = errors.New("ipmi: the session that asks has ended")
	ErrLevel        = errors.New("ipmi: the session that asks is below the level of the command")
	ErrBusy         = errors.New("ipmi: the controller takes no write now")
	ErrState        = errors.New("ipmi: refused in the present state")
	ErrGone         = errors.New("ipmi: what would hold the value is gone")
	ErrRange        = errors.New("ipmi: no such user id")
	ErrNoUser       = errors.New("ipmi: no user of that id")
	ErrLength       = errors.New("ipmi: a value of another size")
	ErrField        = errors.New("ipmi: a value that the controller does not take")
	ErrSamePassword = errors.New("ipmi: the password is the one the user has")
	ErrPassword     = errors.New("ipmi: not the password of the user")
	ErrPasswordSize = errors.New("ipmi: not the size that the password was set with")
	ErrInProgress   = errors.New("ipmi: parameters are being set already")
	ErrFull         = errors.New("ipmi: the event log is full")
)
