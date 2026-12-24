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
