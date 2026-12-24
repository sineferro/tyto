// SPDX-License-Identifier: BSD-3-Clause

package ipmitable

import "github.com/sineferro/tyto/internal/ipmi"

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
	Limit   ipmi.Privilege // zero for no access
	NoSOL   bool           // it may not activate serial over LAN
}

// The bits of UserEntry.Access, as Get User Access shows them.
const (
	AccessCallback  uint8 = 1 << 6 // only a callback connection may have more than the callback level
	accessLink      uint8 = 1 << 5
	AccessMessaging uint8 = 1 << 4
	AccessBits            = AccessCallback | accessLink | AccessMessaging
)

// ChannelAccess is how a channel may be used.
type ChannelAccess struct {
	Mode  uint8 // an access mode and the bits beside it, as Get Channel Access shows them
	Limit ipmi.Privilege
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
		a.Limit >= ipmi.PrivilegeCallback && a.Limit <= ipmi.PrivilegeOEM
}
