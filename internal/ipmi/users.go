// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// The limits of what a managed system may be configured with, which the view that serves it and the reader of its
// configuration both hold to.
const (
	// MaxChannel is the highest number a LAN channel may have. The lowest is 1.
	MaxChannel = 11
	// MaxSessions is the most sessions that Get Session Info can count.
	MaxSessions = 63
)

// The channel and its limit where the configuration states none.
const (
	DefaultChannel uint8 = 1
	DefaultLimit         = PrivilegeAdministrator
)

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

// Privilege is a privilege level. Zero asks an Open Session Request for the highest its algorithms are offered at.
type Privilege uint8

// The privilege levels.
const (
	PrivilegeCallback      Privilege = 0x01
	PrivilegeUser          Privilege = 0x02
	PrivilegeOperator      Privilege = 0x03
	PrivilegeAdministrator Privilege = 0x04
	PrivilegeOEM           Privilege = 0x05
)
